package agent

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/blackdragoon26/Myprod/internal/pool"
)

type computeResources struct {
	CPU        struct{ CpuShares int }
	Processors struct{ TotalCompute int }
	Memory     struct{ MemoryMB int }
}

// Charge the entire enrolled compute envelope plus registered backend requests
// and one extra backend allocation for rolling replacement, even when idle.
var errComputeIneligible = errors.New("worker draining or ineligible")
var errWorkerOffline = errors.New("worker offline or ineligible; workspace retained on its original disk")
var errComputeHeadroom = errors.New("waiting for backend and rollout headroom")
var errWorkerPressure = errors.New("waiting for worker memory or disk headroom")

func (s *server) checkComputeCapacity(ctx context.Context, slot computeSlot, running bool) error {
	req := s.compute.request
	var nodes []nomadNode
	if err := req(ctx, "GET", "/v1/nodes", nil, &nodes); err != nil {
		return err
	}
	var id string
	for _, n := range nodes {
		if n.Name == slot.Node && n.Status == "ready" {
			if n.Drain || n.SchedulingEligibility != "eligible" {
				return errComputeIneligible
			}
			id = n.ID
			break
		}
	}
	if id == "" {
		return errWorkerOffline
	}
	var n struct {
		Datacenter                       string
		Attributes                       map[string]string
		NodeResources, ReservedResources computeResources
		HostVolumes                      map[string]struct{ ReadOnly bool }
	}
	if err := req(ctx, "GET", "/v1/node/"+id, nil, &n); err != nil {
		return err
	}
	vol, ok := n.HostVolumes[slot.Volume]
	if !ok || vol.ReadOnly || n.Attributes["cpu.arch"] != computeArch(slot.Architecture) || n.Datacenter != slot.datacenter() || n.Attributes["kernel.name"] != "linux" {
		return errors.New("worker architecture or storage does not match enrollment")
	}
	cfg, state, err := s.store.Load()
	if err != nil {
		return err
	}
	if !poolAllowsCompute(cfg, state, slot) {
		return errComputeIneligible
	}
	var allocs []computeNodeAllocation
	if err = req(ctx, "GET", "/v1/node/"+id+"/allocations?namespace=*", nil, &allocs); err != nil {
		return err
	}
	cpu, mem, largestCPU, largestMem, err := protectedComputeBudget(cfg, state, slot, allocs)
	if err != nil {
		return err
	}
	reserveCPU, reserveMemory := 500, 512
	enrolledMemory := 0
	for _, other := range s.compute.config.Slots {
		if other.Node == slot.Node {
			reserveCPU = max(reserveCPU, other.HostCPUReserveMHz)
			reserveMemory = max(reserveMemory, other.HostMemoryReserveMB)
			cpu += other.CPU
			mem += other.MemoryMB
			enrolledMemory += other.MemoryMB
		}
	}
	totalCPU := max(n.NodeResources.CPU.CpuShares, n.NodeResources.Processors.TotalCompute)
	if cpu+largestCPU+max(reserveCPU, n.ReservedResources.CPU.CpuShares) > totalCPU || mem+largestMem+max(reserveMemory, n.ReservedResources.Memory.MemoryMB) > n.NodeResources.Memory.MemoryMB {
		return errComputeHeadroom
	}
	var stats nomadClientStats
	if err = req(ctx, "GET", "/v1/client/stats?node_id="+id, nil, &stats); err != nil {
		return err
	}
	disk := stats.AllocDirStats
	if disk.Size == 0 || stats.Memory.Available == 0 && stats.Memory.Total == 0 {
		return errors.New("worker telemetry unavailable")
	}
	needed := reserveMemory
	if !running {
		// Concurrent dispatches may see identical pre-dispatch telemetry.
		// Budget every enrolled slot before starting new work.
		needed += enrolledMemory
	}
	for _, d := range stats.DiskStats {
		if d.Mountpoint == "/" && (d.Size == 0 || d.Available < 1<<30 || d.UsedPercent >= 80) {
			return errWorkerPressure
		}
	}
	if stats.Memory.Available < uint64(needed)<<20 || disk.Available < 1<<30 || disk.UsedPercent >= 80 {
		return errWorkerPressure
	}
	return nil
}

type computeNodeAllocation struct {
	JobID, Namespace, ClientStatus string
	AllocatedResources             struct{ Tasks map[string]computeResources }
}

// Explicit slot enrollment plus the dedicated datacenter fingerprint permits
// compute-only guests without joining them to the production application pool.
// Any existing local reservation, drain or freeze remains authoritative.
func poolAllowsCompute(cfg pool.Config, state pool.State, slot computeSlot) bool {
	if slot.Node == "oracle-main" {
		return false
	}
	n, registered := cfg.FindNode(slot.Node)
	st, known := state.Nodes[slot.Node]
	if !registered && !known {
		return slot.datacenter() == workspaceNamespace
	}
	return registered && known && n.Role == "worker" && st.Joined && !st.Frozen && !st.Draining && st.ReservedFor == ""
}

func protectedComputeBudget(cfg pool.Config, state pool.State, slot computeSlot, allocs []computeNodeAllocation) (cpu, mem, largestCPU, largestMem int, err error) {
	type budget struct{ cpu, mem int }
	live := map[string]budget{}
	for _, alloc := range allocs {
		if terminalAllocation(alloc.ClientStatus) || alloc.Namespace == workspaceNamespace {
			continue
		}
		if len(alloc.AllocatedResources.Tasks) == 0 {
			return 0, 0, 0, 0, errors.New("allocation budget unavailable")
		}
		key := alloc.Namespace + "/" + alloc.JobID
		b := live[key]
		for _, task := range alloc.AllocatedResources.Tasks {
			if task.CPU.CpuShares <= 0 || task.Memory.MemoryMB <= 0 {
				return 0, 0, 0, 0, errors.New("allocation resource limits unavailable")
			}
			b.cpu += task.CPU.CpuShares
			b.mem += task.Memory.MemoryMB
		}
		live[key] = b
	}
	for _, app := range cfg.Apps {
		if slot.datacenter() != "pool" {
			break
		}
		key := "default/" + app.Name
		b := live[key]
		if app.PreferNode == "" || app.PreferNode == slot.Node || state.Apps[app.Name].Node == slot.Node || app.AllowWorkers || b.cpu > 0 {
			appCPU, appMemory := app.Reservation()
			cpu += max(appCPU, b.cpu)
			mem += max(appMemory, b.mem)
			largestCPU = max(largestCPU, appCPU)
			largestMem = max(largestMem, appMemory)
			delete(live, key)
		}
	}
	for _, b := range live {
		cpu += b.cpu
		mem += b.mem
	}
	return
}

type computeAllocation struct {
	ID, JobID, Namespace, ClientStatus string
	TaskStates                         map[string]struct {
		Events []struct {
			Type           string
			DisplayMessage string
			FailsTask      bool
			Signal         int
			Details        map[string]string
			ExitCode       int
		}
	}
}

var errTerminationUnknown = errors.New("worker lost; waiting for confirmation of command termination")

var errDeadUnconfirmed = fmt.Errorf("Nomad job is dead without worker confirmation: %w", errTerminationUnknown)

func (s *server) observeComputeRun(ctx context.Context, r *computeRun) error {
	req := s.compute.request
	path := jobPath(r.Job)
	var job struct {
		Status string
		Stop   bool
	}
	err := req(ctx, "GET", path+workspaceQuery, nil, &job)
	if errors.Is(err, errNomadMissing) {
		return fmt.Errorf("Nomad job unavailable; command outcome unknown: %w", err)
	}
	if err != nil {
		return err
	}
	if r.Phase == "stopping" && !job.Stop {
		if err = req(ctx, "DELETE", path+workspaceQuery, nil, nil); err != nil {
			return err
		}
		return nil
	}
	var allocs []computeAllocation
	if err = req(ctx, "GET", path+"/allocations"+workspaceQuery+"&all=true", nil, &allocs); err != nil {
		return err
	}
	var last *computeAllocation
	for i := range allocs {
		a := &allocs[i]
		if a.JobID != r.Job || a.Namespace != workspaceNamespace {
			return errors.New("unexpected allocation identity")
		}
		if !terminalAllocation(a.ClientStatus) {
			if a.ClientStatus == "lost" || a.ClientStatus == "unknown" {
				if job.Status == "dead" {
					return errDeadUnconfirmed
				}
				return errTerminationUnknown
			}
			if a.ClientStatus == "pending" && r.Phase != "stopping" {
				return errors.New("Worker allocation is pending; command start has not been confirmed")
			}
			if a.ClientStatus == "running" && r.Phase != "stopping" {
				r.Phase = "running"
				r.Allocation = a.ID
				s.captureComputeLogs(ctx, r, a.ID)
			}
			return nil
		}
		if last == nil {
			last = a
		}
	}
	if job.Status != "dead" {
		if len(allocs) == 0 {
			return s.computePlacementReason(ctx, path)
		}
		return nil
	}
	if last == nil {
		return errDeadUnconfirmed
	}
	stopping := r.Phase == "stopping"
	r.Phase = "failed"
	if last != nil {
		s.captureComputeLogs(ctx, r, last.ID)
		for _, e := range last.TaskStates["compute"].Events {
			if e.FailsTask || e.Type == "Failed Validation" || e.Type == "Driver Failure" || e.Type == "Setup Failure" {
				r.Reason = e.DisplayMessage[:min(len(e.DisplayMessage), 512)]
			}
			if e.Type == "Terminated" {
				code := e.ExitCode
				r.Exit = &code
				switch {
				case e.Details["oom_killed"] == "true":
					r.Reason = "Worker reported an out-of-memory kill"
				case e.Signal != 0:
					r.Reason = fmt.Sprintf("Command terminated by signal %d", e.Signal)
				case code != 0 && r.Reason == "":
					r.Reason = fmt.Sprintf("Command exited with code %d", code)
				}
			}
		}
		if last.ClientStatus == "complete" && r.Exit != nil && *r.Exit == 0 {
			r.Phase = "done"
		}
	}
	if r.Retried && r.Exit != nil && *r.Exit == 125 {
		r.Exit = nil
		r.Reason = "Retried dispatch returned reserved launcher status. Original command outcome unknown. Inspect saved files."
	}
	if stopping {
		r.Phase = "paused"
	}
	if r.Phase == "failed" && r.Reason == "" {
		r.Reason = "Nomad ended the job without a confirmed successful exit; inspect saved files"
	}
	return nil
}

// Nomad evaluations expose scheduler evidence even before a worker has logs.
func (s *server) computePlacementReason(ctx context.Context, path string) error {
	var evaluations []struct {
		CreateIndex    uint64
		FailedTGAllocs map[string]struct{ DimensionExhausted map[string]int }
	}
	if err := s.compute.request(ctx, "GET", path+"/evaluations"+workspaceQuery, nil, &evaluations); err == nil && len(evaluations) > 0 {
		newest := evaluations[0]
		for _, e := range evaluations[1:] {
			if e.CreateIndex > newest.CreateIndex {
				newest = e
			}
		}
		counts := newest.FailedTGAllocs["workspace"].DimensionExhausted
		for _, dimension := range []string{"cpu", "memory", "disk"} {
			if counts[dimension] > 0 {
				return fmt.Errorf("Nomad placement blocked: insufficient %s", dimension)
			}
		}
	}
	return errors.New("Nomad accepted the job; waiting for an allocation on the enrolled worker")
}

type computeLog string

func (s *server) captureComputeLogs(ctx context.Context, r *computeRun, alloc string) {
	output := ""
	incomplete := false
	for _, stream := range []string{"stdout", "stderr"} {
		var tail computeLog
		path := "/v1/client/fs/logs/" + alloc + workspaceQuery + "&task=compute&follow=false&plain=true&origin=end&offset=4096&type=" + stream
		if err := s.compute.request(ctx, "GET", path, nil, &tail); err != nil {
			incomplete = true
		} else if tail != "" {
			output += fmt.Sprintf("[%s]\n%s\n", stream, tail)
		}
	}
	r.LogsIncomplete = incomplete
	if (!incomplete || r.Output == "") && output != "" {
		r.Output = output
	}
}

type computeWorker struct {
	Node         string `json:"node"`
	Architecture string `json:"architecture"`
	Status       string `json:"status"`
	Slots        int    `json:"slots"`
}

func (s *server) computeWorkers(parent context.Context) []computeWorker {
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	var nodes []nomadNode
	err := s.compute.request(ctx, "GET", "/v1/nodes", nil, &nodes)
	cfg, state, storeErr := s.store.Load()
	var workers []computeWorker
	seen := map[string]int{}
	for _, slot := range s.compute.config.Slots {
		if i, ok := seen[slot.Node]; ok {
			workers[i].Slots++
			continue
		}
		status := "offline"
		if err != nil || storeErr != nil {
			status = "unknown"
		} else {
			for _, node := range nodes {
				if node.Name == slot.Node {
					status = node.Status
					if node.Status == "ready" && (node.Drain || node.SchedulingEligibility != "eligible" || !poolAllowsCompute(cfg, state, slot)) {
						status = "ineligible"
					}
					break
				}
			}
		}
		seen[slot.Node] = len(workers)
		workers = append(workers, computeWorker{slot.Node, computeArch(slot.Architecture), status, 1})
	}
	return workers
}
