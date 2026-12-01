package agent

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// Model only the endpoints the workspace scheduler is allowed to touch.
type computeFixture struct {
	t               *testing.T
	jobs            map[string]string
	cpu             int
	failSubmitReply bool
}

func (f *computeFixture) request(_ context.Context, method, path string, body, out any) error {
	var result any
	switch {
	case path == "/v1/nodes":
		result = []fields{{"Name": "do-worker-1", "ID": "worker", "Status": "ready", "SchedulingEligibility": "eligible"}}
	case path == "/v1/node/worker/allocations?namespace=*":
		result = []fields{}
	case path == "/v1/node/worker":
		result = fields{"Datacenter": "pool", "Attributes": fields{"cpu.arch": "arm64", "kernel.name": "linux"}, "HostVolumes": fields{"compute-a": fields{}}, "NodeResources": fields{"Cpu": fields{"CpuShares": f.cpu}, "Memory": fields{"MemoryMB": 4096}}}
	case path == "/v1/client/stats?node_id=worker":
		result = fields{"Memory": fields{"Available": 2 << 30}, "AllocDirStats": fields{"Size": 10 << 30, "Available": 4 << 30}}
	case path == "/v1/jobs"+workspaceQuery && method == "POST":
		job := body.(fields)["Job"].(fields)
		id := job["ID"].(string)
		if job["Namespace"] != workspaceNamespace || job["Priority"] != 1 || job["Type"] != "batch" {
			f.t.Fatal(job)
		}
		if _, ok := f.jobs[id]; ok {
			f.t.Fatal("duplicate job submission")
		}
		f.jobs[id] = "running"
		if f.failSubmitReply {
			f.failSubmitReply = false
			return errors.New("lost reply")
		}
		return nil
	case strings.HasPrefix(path, "/v1/job/") && strings.Contains(path, workspaceQuery):
		id := strings.Split(strings.TrimPrefix(path, "/v1/job/"), "?")[0]
		if strings.HasSuffix(id, "/allocations") {
			id = strings.TrimSuffix(id, "/allocations")
			state := f.jobs[id]
			result = []fields{{"ID": "alloc", "JobID": id, "Namespace": workspaceNamespace, "ClientStatus": state, "TaskStates": fields{"compute": fields{"Events": []fields{{"Type": "Terminated", "ExitCode": 0}}}}}}
		} else {
			state, ok := f.jobs[id]
			if !ok {
				return errNomadMissing
			}
			if method == "DELETE" {
				f.jobs[id] = "complete"
				return nil
			}
			status := "running"
			if state == "complete" || state == "failed" {
				status = "dead"
			}
			result = fields{"ID": id, "Status": status, "Stop": state == "complete"}
		}
	case strings.HasPrefix(path, "/v1/client/fs/logs/alloc"+workspaceQuery):
		*(out.(*computeLog)) = "output"
		return nil
	default:
		f.t.Fatalf("unexpected Nomad operation: %s %s", method, path)
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}
func computeTestServer(t *testing.T) (*server, *computeFixture) {
	store := testStore(t)
	if err := store.SetNodeJoined("do-worker-1", true); err != nil {
		t.Fatal(err)
	}
	f := &computeFixture{t: t, jobs: map[string]string{}, cpu: 4000}
	return &server{store: store, token: "operator", compute: &workspaceManager{dir: t.TempDir(), request: f.request, config: computeConfig{Image: "test@sha256:" + strings.Repeat("a", 64), Slots: []computeSlot{{Node: "do-worker-1", Volume: "compute-a", CPU: 250, MemoryMB: 256}}}}}, f
}
func computeCall(t *testing.T, s *server, method, path, token, body string, status int) struct {
	Workspace workspace
	Token     string
} {
	t.Helper()
	req := httptest.NewRequest(method, "/__poolctl/api/workspaces"+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	s.handleWorkspace(rec, req)
	if rec.Code != status {
		t.Fatalf("%s %s: %d %s", method, path, rec.Code, rec.Body.String())
	}
	var data struct {
		Workspace workspace
		Token     string
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &data); err != nil {
		t.Fatal(err)
	}
	if data.Workspace.Digest != "" {
		t.Fatal("token digest disclosed")
	}
	for _, run := range data.Workspace.Runs {
		if run.Script != "" {
			t.Fatal("command disclosed")
		}
	}
	return data
}
func computeTicks(t *testing.T, s *server, n int) {
	t.Helper()
	for range n {
		if err := s.computeTick(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
}
func TestComputeReservationLifecycle(t *testing.T) {
	s, f := computeTestServer(t)
	cfg, state, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	before, _ := json.Marshal([]any{cfg, state})
	one := computeCall(t, s, "POST", "", "operator", `{"name":"first"}`, 201)
	two := computeCall(t, s, "POST", "", "operator", `{"name":"second"}`, 201)
	path := "/" + one.Workspace.ID
	computeCall(t, s, "GET", "", one.Token, "", 401)
	computeCall(t, s, "DELETE", "/"+two.Workspace.ID, one.Token, "", 401)
	computeCall(t, s, "POST", "", "operator", `{"name":"x86","architecture":"amd64"}`, 409)
	body := `{"id":"build","command":"make"}`
	computeCall(t, s, "POST", path+"/runs", one.Token, body, 202)
	computeCall(t, s, "POST", path+"/runs", one.Token, body, 200)
	computeCall(t, s, "POST", path+"/runs", one.Token, `{"id":"build","command":"different"}`, 409)
	f.cpu = 1300 // one registered backend plus replacement and OS already exceed this
	computeTicks(t, s, 4)
	if len(f.jobs) != 0 {
		t.Fatal("compute displaced backend reservations")
	}
	f.cpu = 4000
	f.failSubmitReply = true
	computeTicks(t, s, 4)
	if len(f.jobs) != 1 {
		t.Fatal("lost reply caused replay or lost run")
	}
	get := computeCall(t, s, "GET", path, one.Token, "", 200)
	if get.Workspace.Runs[0].Phase != "running" {
		t.Fatal(get)
	}
	for id := range f.jobs {
		f.jobs[id] = "complete"
	}
	computeTicks(t, s, 1)
	get = computeCall(t, s, "GET", path, one.Token, "", 200)
	if r := get.Workspace.Runs[0]; r.Phase != "done" || r.Exit == nil || *r.Exit != 0 || !strings.Contains(r.Output, "output") {
		t.Fatal(r)
	}
	computeCall(t, s, "POST", path+"/runs", one.Token, `{"id":"next","command":"sleep 10"}`, 202)
	computeTicks(t, s, 3)
	computeCall(t, s, "POST", path+"/pause", one.Token, "", 202)
	computeTicks(t, s, 3)
	get = computeCall(t, s, "GET", path, one.Token, "", 200)
	if get.Workspace.Runs[1].Phase != "paused" || get.Workspace.Slot == nil {
		t.Fatal(get)
	}
	computeCall(t, s, "DELETE", path, one.Token, "", 202)
	computeCall(t, s, "GET", path, one.Token, "", 401)
	computeTicks(t, s, 5)
	if w := computeCall(t, s, "GET", "/"+two.Workspace.ID, two.Token, "", 200).Workspace; w.Slot != nil {
		t.Fatal("dirty slot reassigned")
	}
	for id := range f.jobs {
		if strings.HasPrefix(id, "scrub-") {
			f.jobs[id] = "failed"
		}
	}
	computeTicks(t, s, 3)
	if w := computeCall(t, s, "GET", path, "operator", "", 200).Workspace; w.Cleanup.Phase != "failed" {
		t.Fatal(w)
	}
	computeCall(t, s, "DELETE", path, "operator", "", 202)
	computeTicks(t, s, 4)
	for id := range f.jobs {
		if strings.HasPrefix(id, "scrub-") {
			f.jobs[id] = "complete"
		}
	}
	computeTicks(t, s, 4)
	computeCall(t, s, "GET", path, "operator", "", 404)
	if w := computeCall(t, s, "GET", "/"+two.Workspace.ID, two.Token, "", 200).Workspace; w.Slot == nil {
		t.Fatal("clean slot was not reassigned")
	}
	cfg, state, err = s.store.Load()
	after, _ := json.Marshal([]any{cfg, state})
	if err != nil || string(before) != string(after) {
		t.Fatal("backend configuration or node state changed")
	}
}
func TestComputeFailsClosed(t *testing.T) {
	s, f := computeTestServer(t)
	one := computeCall(t, s, "POST", "", "operator", `{"name":"sample"}`, 201)
	files, _ := os.ReadDir(s.compute.dir)
	raw, _ := os.ReadFile(s.compute.dir + "/" + files[0].Name())
	if strings.Contains(string(raw), one.Token) {
		t.Fatal("plaintext credential stored")
	}
	_, state, _ := s.store.Load()
	state.SetReserved("do-worker-1", "other")
	if err := s.store.SaveState(state); err != nil {
		t.Fatal(err)
	}
	computeTicks(t, s, 1)
	if w := computeCall(t, s, "GET", "/"+one.Workspace.ID, one.Token, "", 200).Workspace; w.Slot != nil {
		t.Fatal("reserved node admitted")
	}
	cfg, state, _ := s.store.Load()
	if poolAllowsCompute(cfg, state, computeSlot{Node: "oracle-main"}) || len(f.jobs) != 0 {
		t.Fatal("unexpected placement")
	}
}

func TestWorkspaceProtectsLiveAllocationsAndPausesForBackend(t *testing.T) {
	s, f := computeTestServer(t)
	ws := computeCall(t, s, "POST", "", "operator", `{"name":"build"}`, 201)
	path := "/" + ws.Workspace.ID
	computeCall(t, s, "POST", path+"/runs", ws.Token, `{"id":"a","command":"make"}`, 202)
	computeTicks(t, s, 4)
	f.cpu = 1100
	computeTicks(t, s, 3)
	got := computeCall(t, s, "GET", path, ws.Token, "", 200).Workspace
	if got.Runs[0].Phase != "paused" || got.Runs[0].Reason == "" || got.Slot == nil {
		t.Fatal(got)
	}
	rotated := computeCall(t, s, "POST", path+"/token", "operator", "", 200)
	computeCall(t, s, "GET", path, ws.Token, "", 401)
	computeCall(t, s, "GET", path+"/files?path=result", ws.Token, "", 401)
	computeCall(t, s, "GET", path+"/files?path=../other", rotated.Token, "", 400)
	computeCall(t, s, "GET", path+"/files?path=result", rotated.Token, "", 409)
	computeCall(t, s, "POST", path+"/token", rotated.Token, "", 405)
	cfg, st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	// Include legacy app defaults, allocations in another namespace, and a
	// currently running app version larger than its registered replacement.
	cfg.Apps[0].CPU = 0
	cfg.Apps[0].MemoryMB = 0
	var allocs []computeNodeAllocation
	raw := `[
 {"JobID":"sample-api","Namespace":"default","ClientStatus":"running","AllocatedResources":{"Tasks":{"a":{"Cpu":{"CpuShares":800},"Memory":{"MemoryMB":900}}}}},
 {"JobID":"sample-api","Namespace":"other","ClientStatus":"running","AllocatedResources":{"Tasks":{"b":{"Cpu":{"CpuShares":200},"Memory":{"MemoryMB":100}}}}}
 ]`
	if err = json.Unmarshal([]byte(raw), &allocs); err != nil {
		t.Fatal(err)
	}
	cpu, mem, rollCPU, rollMem, err := protectedComputeBudget(cfg, st, s.compute.config.Slots[0], allocs)
	if err != nil || cpu != 1000 || mem != 1000 || rollCPU != 500 || rollMem != 512 {
		t.Fatal(cpu, mem, rollCPU, rollMem, err)
	}
}

func TestWorkspaceFileOutputIsBounded(t *testing.T) {
	var out boundedFileOutput
	_, err := out.Write(make([]byte, computeFileLimit+1))
	if err == nil || out.buf.Len() != 0 {
		t.Fatal("oversized transfer accepted")
	}
}

func TestSelfServiceAcquireAndReleaseHistory(t *testing.T) {
	s, _ := computeTestServer(t)
	key := "wc1_" + strings.Repeat("a", 64)
	s.compute.config.AgentKeys = map[string]string{"build-agent": computeDigest(key)}
	const req = `{"name":"build","architecture":"arm64"}`
	a := computeCall(t, s, "POST", "", key, req, 201)
	retry := computeCall(t, s, "POST", "", key, req, 200)
	if a.Token != retry.Token || a.Workspace.ID != retry.Workspace.ID {
		t.Fatal("acquisition replay changed credentials")
	}
	computeCall(t, s, "GET", "", key, "", 403)
	computeCall(t, s, "DELETE", "/"+a.Workspace.ID, key, "", 403)
	computeCall(t, s, "POST", "", key, `{"name":"second"}`, 409)
	computeCall(t, s, "DELETE", "/"+a.Workspace.ID, a.Token, "", 202)
	computeTicks(t, s, 1)
	history, err := s.compute.history()
	if err != nil || len(history) != 1 {
		t.Fatal(history, err)
	}
	last := history[0]
	if last.Requester != "build-agent" || last.Digest != "" || last.Events[len(last.Events)-1].Text != "Released" {
		t.Fatal(last)
	}
	computeCall(t, s, "POST", "", key, `{"name":"second"}`, 201)
}
func TestLaptopPlacementAndDisconnect(t *testing.T) {
	s, f := computeTestServer(t)
	slot := s.compute.config.Slots[0]
	slot.Architecture = "amd64"
	slot.Volume = "compute-laptop"
	s.compute.config.Slots = append(s.compute.config.Slots, slot)
	a := computeCall(t, s, "POST", "", "operator", `{"name":"x86","architecture":"amd64"}`, 201)
	computeTicks(t, s, 1)
	w, err := s.compute.read(a.Workspace.ID)
	if err != nil || w.Slot != nil {
		t.Fatal("matched ARM worker", err)
	}
	job := workspaceJob("job", "id", slot, "image", "true", false)["Job"].(fields)
	if job["Datacenters"].([]string)[0] != "myprod-compute" || job["TaskGroups"].([]fields)[0]["Disconnect"].(fields)["Replace"] != false {
		t.Fatal(job)
	}
	s.compute.request = func(ctx context.Context, method, path string, body, out any) error {
		if path == "/v1/nodes" {
			return json.Unmarshal([]byte("[]"), out)
		}
		return f.request(ctx, method, path, body, out)
	}
	w.Slot = &slot
	w.Phase = "ready"
	w.Runs = []computeRun{{ID: "original", Job: "original", Phase: "running"}}
	if err = s.compute.save(w); err != nil {
		t.Fatal(err)
	}
	computeTicks(t, s, 2)
	w, err = s.compute.read(w.ID)
	if err != nil || w.Slot.Volume != "compute-laptop" || w.Runs[0].Phase != "running" || !strings.Contains(w.Message, errWorkerOffline.Error()) || len(f.jobs) != 0 {
		t.Fatal(w, err)
	}
}

func TestAgentCanRecoverBlockedRunByID(t *testing.T) {
	s, f := computeTestServer(t)
	a := computeCall(t, s, "POST", "", "operator", `{"name":"recover"}`, 201)
	path := "/" + a.Workspace.ID
	computeCall(t, s, "POST", path+"/runs", a.Token, `{"id":"compile","command":"private-command"}`, 202)
	f.cpu = 100
	computeTicks(t, s, 2)
	req := httptest.NewRequest("GET", "/__poolctl/api/workspaces"+path+"/runs/compile", nil)
	req.Header.Set("Authorization", "Bearer "+a.Token)
	rec := httptest.NewRecorder()
	s.handleWorkspace(rec, req)
	var got struct {
		Run    computeRun
		Report runReport
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if rec.Code != 200 || got.Report.Action != "wait" || got.Run.BlockedSince == nil || !strings.Contains(got.Run.Blocker, "headroom") || strings.Contains(rec.Body.String(), "private-command") {
		t.Fatal(rec.Body.String())
	}
	now := got.Run.BlockedSince.Add(3 * time.Minute)
	if got.Run.report(now).Action != "report_blocker" {
		t.Fatal("stale observation should be reported")
	}
	got.Run.CheckedAt = &now
	if got.Run.report(now).Action != "report_blocker" {
		t.Fatal("persistent capacity block should be reported")
	}
	computeCall(t, s, "GET", path+"/runs/compile", "ws1_invalid", "", 401)
	if len(f.jobs) != 0 {
		t.Fatal("observation submitted work")
	}
}
func TestFailureRetainsOutputAndExitEvidence(t *testing.T) {
	s, _ := computeTestServer(t)
	r := computeRun{ID: "run", Job: "compute-fixture", Phase: "running", Output: "previous compiler output"}
	s.compute.request = func(_ context.Context, _ string, path string, _ any, out any) error {
		switch {
		case strings.Contains(path, "/allocations?"):
			return json.Unmarshal([]byte(`[{"ID":"alloc","JobID":"compute-fixture","Namespace":"myprod-compute","ClientStatus":"failed","TaskStates":{"compute":{"Events":[{"Type":"Terminated","ExitCode":137,"Details":{"oom_killed":"true"}}]}}}]`), out)
		case strings.Contains(path, "/logs/"):
			return errors.New("worker logs unavailable")
		default:
			return json.Unmarshal([]byte(`{"Status":"dead"}`), out)
		}
	}
	if err := s.observeComputeRun(context.Background(), &r); err != nil {
		t.Fatal(err)
	}
	if r.Phase != "failed" || r.Exit == nil || *r.Exit != 137 || r.Output != "previous compiler output" || !r.LogsIncomplete || !strings.Contains(r.Reason, "out-of-memory") || r.report(time.Now()).Action != "inspect_results" {
		t.Fatal(r)
	}
}

func TestPauseDuringUnconfirmedDispatch(t *testing.T) {
	s, f := computeTestServer(t)
	ws := computeCall(t, s, "POST", "", "operator", `{"name":"build"}`, 201)
	path := "/" + ws.Workspace.ID
	computeCall(t, s, "POST", path+"/runs", ws.Token, `{"id":"test","command":"make"}`, 202)
	computeTicks(t, s, 1)
	entered, resume := make(chan struct{}), make(chan struct{})
	s.compute.request = func(ctx context.Context, method, path string, body, out any) error {
		if method == "POST" {
			if strings.HasPrefix(body.(fields)["Job"].(fields)["ID"].(string), "fence-") {
				return f.request(ctx, method, path, body, out)
			}
			close(entered)
			select {
			case <-resume:
			case <-ctx.Done():
				return ctx.Err()
			}
			return errors.New("lost submission reply")
		}
		return f.request(ctx, method, path, body, out)
	}
	done := make(chan error, 1)
	go func() { done <- s.computeTick(context.Background()) }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("scheduler did not submit")
	}
	paused := computeCall(t, s, "POST", path+"/pause", ws.Token, "", 202)
	close(resume)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if paused.Workspace.Runs[0].Phase != "dispatching" {
		t.Fatal(paused)
	}
	computeTicks(t, s, 1)
	record := computeCall(t, s, "GET", path, ws.Token, "", 200).Workspace
	if !record.Runs[0].StopRequested || record.Runs[0].Phase != "dispatching" {
		t.Fatal(record)
	}
	f.jobs[record.Runs[0].Job] = "running"
	s.compute.config.Slots = nil
	computeTicks(t, s, 3)
	final := computeCall(t, s, "GET", path, ws.Token, "", 200).Workspace.Runs[0]
	if final.Phase != "paused" || final.Exit == nil || !strings.Contains(final.Output, "output") {
		t.Fatal(final)
	}
}

func TestArchiveFailureDoesNotBlockOtherWorkspaces(t *testing.T) {
	s, _ := computeTestServer(t)
	first := computeCall(t, s, "POST", "", "operator", `{"name":"first"}`, 201)
	computeCall(t, s, "DELETE", "/"+first.Workspace.ID, first.Token, "", 202)
	second := computeCall(t, s, "POST", "", "operator", `{"name":"second"}`, 201)
	if err := os.WriteFile(s.compute.dir+"/.released", []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.computeTick(context.Background()); err == nil {
		t.Fatal("expected archive error")
	}
	w, err := s.compute.read(second.Workspace.ID)
	if err != nil || w.Slot == nil {
		t.Fatal("later reservation was not processed", err)
	}
}

func TestSchedulerRecoversClaimBeforeSubmission(t *testing.T) {
	s, f := computeTestServer(t)
	ws := computeCall(t, s, "POST", "", "operator", `{"name":"recovery"}`, 201)
	path := "/" + ws.Workspace.ID
	computeCall(t, s, "POST", path+"/runs", ws.Token, `{"id":"build","command":"make"}`, 202)
	computeTicks(t, s, 1)
	failed := false
	s.compute.request = func(ctx context.Context, method, path string, body, out any) error {
		if method == "POST" {
			if body.(fields)["EnforceIndex"] != true {
				t.Fatal("submission can overwrite existing job")
			}
			if !failed {
				failed = true
				return errors.New("connection failed before submission")
			}
		}
		return f.request(ctx, method, path, body, out)
	}
	computeTicks(t, s, 3)
	r := computeCall(t, s, "GET", path, ws.Token, "", 200).Workspace.Runs[0]
	if r.Phase != "running" || len(f.jobs) != 1 {
		t.Fatalf("recovery failed: %+v", r)
	}
}

func TestTransferFairnessAndRelease(t *testing.T) {
	m := workspaceManager{transfers: make(chan struct{}, 2)}
	if !m.beginTransfer("one") || m.beginTransfer("one") || !m.beginTransfer("two") || m.beginTransfer("three") {
		t.Fatal("transfer limits not applied")
	}
	m.endTransfer("one")
	if !m.beginTransfer("three") {
		t.Fatal("transfer permit not released")
	}
}

func TestDedicatedGuestExcludesApplicationBudgets(t *testing.T) {
	s, _ := computeTestServer(t)
	cfg, state, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	slot := computeSlot{Node: "vivobook", Architecture: "amd64"}
	if !poolAllowsCompute(cfg, state, slot) {
		t.Fatal("dedicated guest cannot enroll")
	}
	cpu, mem, rollCPU, rollMem, err := protectedComputeBudget(cfg, state, slot, nil)
	if err != nil || cpu+mem+rollCPU+rollMem != 0 {
		t.Fatal("unplaceable backends charged to guest", cpu, mem, rollCPU, rollMem, err)
	}
}

func TestCancelUnsentJobWaitsForWorkerFence(t *testing.T) {
	s, f := computeTestServer(t)
	ws := computeCall(t, s, "POST", "", "operator", `{"name":"cancel"}`, 201)
	path := "/" + ws.Workspace.ID
	computeCall(t, s, "POST", path+"/runs", ws.Token, `{"id":"build","command":"make"}`, 202)
	computeTicks(t, s, 1)
	s.compute.request = func(ctx context.Context, method, path string, body, out any) error {
		if method == "POST" {
			return errors.New("unsent")
		}
		return f.request(ctx, method, path, body, out)
	}
	computeTicks(t, s, 1)
	computeCall(t, s, "POST", path+"/pause", ws.Token, "", 202)
	s.compute.request = f.request
	computeTicks(t, s, 2)
	w, err := s.compute.read(ws.Workspace.ID)
	if err != nil {
		t.Fatal(err)
	}
	r := w.Runs[0]
	if r.Phase != "dispatching" || r.FenceJob == "" || f.jobs[r.FenceJob] != "running" || len(f.jobs) != 1 {
		t.Fatalf("invalid cancellation before worker proof: %+v", r)
	}
	f.jobs[r.FenceJob] = "complete"
	computeTicks(t, s, 1)
	r = computeCall(t, s, "GET", path, ws.Token, "", 200).Workspace.Runs[0]
	if r.Phase != "paused" || r.Exit != nil {
		t.Fatalf("expected fenced command with unknown outcome: %+v", r)
	}
}

func TestLostCleanupRetainsSlotUntilOperatorRetries(t *testing.T) {
	s, f := computeTestServer(t)
	ws := computeCall(t, s, "POST", "", "operator", `{"name":"cleanup"}`, 201)
	path := "/" + ws.Workspace.ID
	computeTicks(t, s, 1)
	computeCall(t, s, "DELETE", path, ws.Token, "", 202)
	computeTicks(t, s, 3)
	w, err := s.compute.read(ws.Workspace.ID)
	if err != nil || w.Cleanup == nil || w.Cleanup.Phase != "submitted" {
		t.Fatal(w, err)
	}
	scrub := w.Cleanup.Job
	s.compute.request = func(ctx context.Context, method, path string, body, out any) error {
		switch path {
		case jobPath(scrub) + workspaceQuery:
			return json.Unmarshal([]byte(`{"Status":"dead"}`), out)
		case jobPath(scrub) + "/allocations" + workspaceQuery + "&all=true":
			return json.Unmarshal([]byte(`[{"JobID":"`+scrub+`","Namespace":"myprod-compute","ClientStatus":"lost"}]`), out)
		default:
			return f.request(ctx, method, path, body, out)
		}
	}
	computeTicks(t, s, 1)
	w, err = s.compute.read(ws.Workspace.ID)
	if err != nil || w.Slot == nil || w.Cleanup == nil || w.Cleanup.Phase != "failed" {
		t.Fatal(w, err)
	}
	computeCall(t, s, "DELETE", path, "operator", "", 202)
	computeTicks(t, s, 3)
	w, err = s.compute.read(ws.Workspace.ID)
	if err != nil || w.Cleanup == nil || w.Cleanup.Job == scrub || w.Cleanup.Phase != "submitted" {
		t.Fatal(w, err)
	}
}

func TestDeadJobWithoutAllocationsNeedsWorkerProof(t *testing.T) {
	s, _ := computeTestServer(t)
	r := computeRun{ID: "run", Job: "compute-fixture", Phase: "stopping"}
	s.compute.request = func(_ context.Context, _ string, path string, _ any, out any) error {
		if strings.Contains(path, "/allocations?") {
			return json.Unmarshal([]byte(`[]`), out)
		}
		return json.Unmarshal([]byte(`{"Status":"dead","Stop":true}`), out)
	}
	if err := s.observeComputeRun(context.Background(), &r); !errors.Is(err, errTerminationUnknown) || r.Phase != "stopping" {
		t.Fatal(r, err)
	}
}

func TestPausedDispatchSkipsRetryAfterCapacityCheck(t *testing.T) {
	s, f := computeTestServer(t)
	ws := computeCall(t, s, "POST", "", "operator", `{"name":"retry"}`, 201)
	path := "/" + ws.Workspace.ID
	computeCall(t, s, "POST", path+"/runs", ws.Token, `{"id":"test","command":"true"}`, 202)
	computeTicks(t, s, 1)
	s.compute.request = func(ctx context.Context, method, path string, body, out any) error {
		if method == "POST" {
			return errors.New("submission unavailable")
		}
		return f.request(ctx, method, path, body, out)
	}
	computeTicks(t, s, 1)
	s.compute.request = func(ctx context.Context, method, url string, body, out any) error {
		if url == "/v1/nodes" {
			computeCall(t, s, "POST", path+"/pause", ws.Token, "", 202)
		}
		return f.request(ctx, method, url, body, out)
	}
	computeTicks(t, s, 1)
	record := computeCall(t, s, "GET", path, ws.Token, "", 200).Workspace
	if !record.Runs[0].StopRequested || len(f.jobs) != 0 {
		t.Fatal(record, f.jobs)
	}
}

func TestRetriedDispatchDoesNotReportLauncherRejectionAsUserExit(t *testing.T) {
	s, _ := computeTestServer(t)
	s.compute.request = func(_ context.Context, _ string, path string, _ any, out any) error {
		switch {
		case strings.Contains(path, "/allocations?"):
			return json.Unmarshal([]byte(`[{"ID":"alloc","JobID":"compute-fixture","Namespace":"myprod-compute","ClientStatus":"failed","TaskStates":{"compute":{"Events":[{"Type":"Terminated","ExitCode":125}]}}}]`), out)
		case strings.Contains(path, "/logs/"):
			return errors.New("worker logs unavailable")
		default:
			return json.Unmarshal([]byte(`{"Status":"dead"}`), out)
		}
	}
	run := computeRun{Job: "compute-fixture", Phase: "submitted", Retried: true}
	if err := s.observeComputeRun(context.Background(), &run); err != nil {
		t.Fatal(err)
	}
	if run.Exit != nil || run.report(time.Now()).Action != "inspect_results" || !strings.Contains(run.Reason, "outcome unknown") {
		t.Fatal(run)
	}
}
