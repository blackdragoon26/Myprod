package agent

import (
	"context"
	"errors"
	"fmt"
	"github.com/blackdragoon26/Myprod/internal/pool"
)

type computeResources struct {
	CPU        struct{ CpuShares int }
	Processors struct{ TotalCompute int }
	Memory     struct{ MemoryMB int }
}

// Charge the entire enrolled compute envelope plus registered backend requests
// and one extra backend allocation for rolling replacement, even when idle.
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
		if n.Name == slot.Node && n.Status == "ready" && !n.Drain && n.SchedulingEligibility == "eligible" {
			id = n.ID
			break
		}
	}
	if id == "" {
		return errors.New("waiting for a ready worker")
	}
	var n struct {
		Attributes                       map[string]string
		NodeResources, ReservedResources computeResources
		HostVolumes                      map[string]struct{ ReadOnly bool }
	}
	if err := req(ctx, "GET", "/v1/node/"+id, nil, &n); err != nil {
		return err
	}
	vol, ok := n.HostVolumes[slot.Volume]
	if !ok || vol.ReadOnly || n.Attributes["cpu.arch"] != "arm64" || n.Attributes["kernel.name"] != "linux" {
		return errors.New("worker architecture or storage does not match enrollment")
	}
	cfg, state, err := s.store.Load()
	if err != nil {
		return err
	}
	var allocs []computeNodeAllocation
	if err = req(ctx, "GET", "/v1/node/"+id+"/allocations?namespace=*", nil, &allocs); err != nil {
		return err
	}
	cpu, mem, largestCPU, largestMem, err := protectedComputeBudget(cfg, state, slot.Node, allocs)
	if err != nil {
		return err
	}
	for _, other := range s.compute.config.Slots {
		if other.Node == slot.Node {
			cpu += other.CPU
			mem += other.MemoryMB
		}
	}
	totalCPU := max(n.NodeResources.CPU.CpuShares, n.NodeResources.Processors.TotalCompute)
	if cpu+largestCPU+max(500, n.ReservedResources.CPU.CpuShares) > totalCPU || mem+largestMem+max(512, n.ReservedResources.Memory.MemoryMB) > n.NodeResources.Memory.MemoryMB {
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
	needed := 512
	if !running {
		needed += slot.MemoryMB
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

func protectedComputeBudget(cfg pool.Config, state pool.State, node string, allocs []computeNodeAllocation) (cpu, mem, largestCPU, largestMem int, err error) {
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
		key := "default/" + app.Name
		b := live[key]
		if app.PreferNode == "" || app.PreferNode == node || state.Apps[app.Name].Node == node || app.AllowWorkers || b.cpu > 0 {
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
			ExitCode       int
		}
	}
}

func (s *server) observeComputeRun(ctx context.Context, r *computeRun) error {
	req := s.compute.request
	path := jobPath(r.Job)
	var job struct {
		Status string
		Stop   bool
	}
	err := req(ctx, "GET", path+workspaceQuery, nil, &job)
	if errors.Is(err, errNomadMissing) {
		if r.Phase == "stopping" {
			r.Phase = "paused"
		} else {
			r.Phase = "failed"
			r.Output = "Nomad job is no longer available"
		}
		return nil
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
				return errors.New("waiting for worker to confirm termination")
			}
			if a.ClientStatus == "running" && r.Phase != "stopping" {
				r.Phase = "running"
				r.Allocation = a.ID
				r.Output = s.computeLogs(ctx, a.ID)
			}
			return nil
		}
		if last == nil {
			last = a
		}
	}
	if job.Status != "dead" {
		return nil
	}
	if r.Phase == "stopping" {
		r.Phase = "paused"
		return nil
	}
	r.Phase = "failed"
	if last != nil {
		r.Output = s.computeLogs(ctx, last.ID)
		for _, e := range last.TaskStates["compute"].Events {
			if e.FailsTask || e.Type == "Failed Validation" || e.Type == "Driver Failure" || e.Type == "Setup Failure" {
				r.Reason = e.DisplayMessage[:min(len(e.DisplayMessage), 512)]
			}
			if e.Type == "Terminated" {
				code := e.ExitCode
				r.Exit = &code
			}
		}
		if last.ClientStatus == "complete" && r.Exit != nil && *r.Exit == 0 {
			r.Phase = "done"
		}
	}
	return nil
}

type computeLog string

func (s *server) computeLogs(ctx context.Context, alloc string) string {
	output := ""
	for _, stream := range []string{"stdout", "stderr"} {
		var tail computeLog
		path := "/v1/client/fs/logs/" + alloc + workspaceQuery + "&task=compute&follow=false&plain=true&origin=end&offset=4096&type=" + stream
		if err := s.compute.request(ctx, "GET", path, nil, &tail); err != nil {
			output += fmt.Sprintf("[%s unavailable]\n", stream)
		} else if tail != "" {
			output += fmt.Sprintf("[%s]\n%s\n", stream, tail)
		}
	}
	return output
}
