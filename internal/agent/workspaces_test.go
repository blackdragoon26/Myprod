package agent

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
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
		result = fields{"Attributes": fields{"cpu.arch": "arm64", "kernel.name": "linux"}, "HostVolumes": fields{"compute-a": fields{}}, "NodeResources": fields{"Cpu": fields{"CpuShares": f.cpu}, "Memory": fields{"MemoryMB": 4096}}}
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
	computeCall(t, s, "POST", "", "operator", `{"name":"x86","architecture":"amd64"}`, 400)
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
	if s.computeEligible("oracle-main") || len(f.jobs) != 0 {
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
	cpu, mem, rollCPU, rollMem, err := protectedComputeBudget(cfg, st, "do-worker-1", allocs)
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
