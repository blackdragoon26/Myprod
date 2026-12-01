package agent

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"syscall"

	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

type computeSlot struct {
	HostCPUReserveMHz   int    `json:"hostCPUReserveMHz,omitempty"`
	HostMemoryReserveMB int    `json:"hostMemoryReserveMB,omitempty"`
	Architecture        string `json:"architecture,omitempty"`
	Node                string `json:"node"`
	Volume              string `json:"volume"`
	CPU                 int    `json:"cpuMHz"`
	MemoryMB            int    `json:"memoryMB"`
}
type computeConfig struct {
	AgentKeys map[string]string `json:"agentKeys,omitempty"`
	Image     string            `json:"image"`
	Slots     []computeSlot     `json:"slots"`
}
type computeRun struct {
	CheckedAt      *time.Time `json:"checkedAt,omitempty"`
	BlockedSince   *time.Time `json:"blockedSince,omitempty"`
	Blocker        string     `json:"blocker,omitempty"`
	FenceJob       string     `json:"fenceJob,omitempty"`
	Retried        bool       `json:"retried,omitempty"`
	StopRequested  bool       `json:"stopRequested,omitempty"`
	LogsIncomplete bool       `json:"logsIncomplete,omitempty"`

	ID         string `json:"id"`
	Phase      string `json:"phase"`
	Reason     string `json:"reason,omitempty"`
	Allocation string `json:"allocation,omitempty"`
	Job        string `json:"job"`
	Script     string `json:"script,omitempty"`
	Exit       *int   `json:"exitCode,omitempty"`
	Output     string `json:"output,omitempty"`
}
type workspace struct {
	Architecture string            `json:"architecture,omitempty"`
	Requester    string            `json:"requester,omitempty"`
	Events       []computeEvent    `json:"events,omitempty"`
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	Digest       string            `json:"digest,omitempty"`
	Created      time.Time         `json:"created"`
	Slot         *computeSlot      `json:"slot,omitempty"`
	Phase        string            `json:"phase"`
	Receipts     map[string]string `json:"receipts,omitempty"`
	Runs         []computeRun      `json:"runs,omitempty"`
	Cleanup      *computeRun       `json:"cleanup,omitempty"`
	Message      string            `json:"message,omitempty"`
}
type workspaceManager struct {
	retryGates      [256]sync.Mutex // workspace IDs start with a random hexadecimal digit
	writer          *os.File
	activeTransfers map[string]bool
	transfers       chan struct{}
	mu              sync.Mutex
	dir             string
	config          computeConfig
	request         nomadRequest
}

var computeName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
var computeImage = regexp.MustCompile(`^[a-z0-9][a-z0-9._:/-]*@sha256:[a-f0-9]{64}$`)

func loadCompute(path, storeDir string) (*workspaceManager, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c computeConfig
	if err = decodeCompute(strings.NewReader(string(raw)), &c); err != nil {
		return nil, err
	}
	if !computeImage.MatchString(c.Image) || len(c.Slots) == 0 || len(c.Slots) > 16 {
		return nil, errors.New("configure a pinned compute image and 1 to 16 slots")
	}
	for name, digest := range c.AgentKeys {
		raw, err := hex.DecodeString(digest)
		if !computeName.MatchString(name) || err != nil || len(raw) != 32 || digest != strings.ToLower(digest) {
			return nil, errors.New("invalid compute requester digest")
		}
		for other, otherDigest := range c.AgentKeys {
			if other != name && otherDigest == digest {
				return nil, errors.New("duplicate compute requester digest")
			}
		}
	}
	seen := map[string]bool{}
	for _, slot := range c.Slots {
		if slot.HostCPUReserveMHz < 0 || slot.HostCPUReserveMHz > 1_000_000 || slot.HostMemoryReserveMB < 0 || slot.HostMemoryReserveMB > 1_000_000 || (computeArch(slot.Architecture) != "arm64" && slot.Architecture != "amd64") || !computeName.MatchString(slot.Node) || slot.Node == "oracle-main" || !computeName.MatchString(slot.Volume) || !strings.HasPrefix(slot.Volume, "compute-") || seen[slot.Volume] || slot.CPU < 100 || slot.CPU > 4000 || slot.MemoryMB < 128 || slot.MemoryMB > 4096 {
			return nil, errors.New("invalid or duplicate compute slot")
		}
		seen[slot.Volume] = true
	}
	req, err := newNomadSecretClient()
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(storeDir, "workspaces")
	if err = os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	canonical, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	writer, err := os.OpenFile(filepath.Join(canonical, ".scheduler.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(writer.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		writer.Close()
		return nil, errors.New("another scheduler owns this compute store or locking is unavailable")
	}
	return &workspaceManager{writer: writer, dir: canonical, config: c, request: req, transfers: make(chan struct{}, 2)}, nil
}

func decodeCompute(r io.Reader, v any) error {
	d := json.NewDecoder(r)
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return err
	}
	if d.Decode(new(any)) != io.EOF {
		return errors.New("expected one JSON value")
	}
	return nil
}
func computeID() string { var b [16]byte; rand.Read(b[:]); return hex.EncodeToString(b[:]) }
func computeDigest(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
func (m *workspaceManager) load() ([]workspace, error) {
	entries, err := os.ReadDir(m.dir)
	if err != nil {
		return nil, err
	}
	var all []workspace
	for _, f := range entries {
		if filepath.Ext(f.Name()) != ".json" {
			continue
		}
		w, err := m.read(strings.TrimSuffix(f.Name(), ".json"))
		if err != nil {
			return nil, err
		}
		all = append(all, w)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Created.Before(all[j].Created) })
	return all, nil
}
func (m *workspaceManager) read(id string) (workspace, error) {
	var w workspace
	if !computeName.MatchString(id) {
		return w, os.ErrNotExist
	}
	raw, err := os.ReadFile(filepath.Join(m.dir, id+".json"))
	if err != nil {
		return w, err
	}
	if err = json.Unmarshal(raw, &w); err != nil {
		return w, err
	}
	if w.ID != id {
		return w, errors.New("invalid workspace ledger")
	}
	return w, nil
}
func (m *workspaceManager) save(w workspace) error {
	old, err := m.read(w.ID)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	w.changes(old)
	return m.writeRecord(w.ID+".json", w)
}
func (m *workspaceManager) writeRecord(name string, value any) error {
	f, err := os.CreateTemp(m.dir, ".state-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(value)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err = os.Rename(f.Name(), filepath.Join(m.dir, name)); err != nil {
		return err
	}
	return m.syncDir()
}
func (m *workspaceManager) syncDir() error {
	dir, err := os.Open(m.dir)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
func publicWorkspace(w workspace) workspace {
	w.Digest = ""
	w.Receipts = nil
	w.Runs = append([]computeRun(nil), w.Runs...)
	for i := range w.Runs {
		w.Runs[i].Script = ""
	}
	return w
}
func computeReply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
func computeError(w http.ResponseWriter, status int, e string) {
	computeReply(w, status, fields{"ok": false, "error": e})
}
func (s *server) handleWorkspace(w http.ResponseWriter, r *http.Request) {
	m := s.compute
	if m == nil {
		computeError(w, 404, "workspaces disabled")
		return
	}
	if r.Method == http.MethodOptions {
		w.WriteHeader(204)
		return
	}
	parts := strings.Split(strings.Trim(strings.TrimPrefix(r.URL.Path, "/__poolctl/api/workspaces"), "/"), "/")
	token, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !bearer {
		computeError(w, 401, "unauthorized")
		return
	}
	scoped := isWorkspaceToken(token)
	requester := m.config.requester(token)
	if requester != "" && (r.Method != "POST" || len(parts) != 1 || parts[0] != "") {
		computeError(w, 403, "request credential only permits workspace acquisition")
		return
	}
	if !scoped && requester == "" && !s.authorized(w, r) {
		return
	}
	runLookup := len(parts) == 3 && parts[1] == "runs" && computeName.MatchString(parts[2]) && r.Method == "GET"
	if scoped && ((!runLookup && len(parts) > 2) || !computeName.MatchString(parts[0])) {
		computeError(w, 401, "unauthorized")
		return
	}
	if len(parts) == 2 && parts[1] == "files" {
		s.workspaceFile(w, r, parts[0], token, scoped)
		return
	}
	// Read bounded request bytes before acquiring the scheduler lock.
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 20<<10))
	if err != nil {
		computeError(w, 413, "request exceeds 20 KiB")
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	var workers []computeWorker
	if len(parts) == 1 && parts[0] == "" && r.Method == "GET" {
		workers = s.computeWorkers(r.Context())
	}
	if parts[0] != "" && (r.Method == "DELETE" || (r.Method == "POST" && len(parts) == 2 && parts[1] == "pause")) {
		gate := &m.retryGates[parts[0][0]]
		gate.Lock()
		defer gate.Unlock()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if parts[0] == "" && len(parts) == 1 {
		all, err := m.load()
		if err != nil {
			computeError(w, 503, "workspace store unavailable")
			return
		}
		switch r.Method {
		case "GET":
			list := make([]workspace, 0, len(all))
			for _, item := range all {
				view := publicWorkspace(item)
				if len(view.Runs) > 0 {
					last := view.Runs[len(view.Runs)-1]
					last.Output = ""
					view.Runs = []computeRun{last}
				}
				list = append(list, view)
			}
			history, err := m.history()
			if err != nil {
				computeError(w, 503, "workspace history unavailable")
				return
			}
			computeReply(w, 200, fields{"ok": true, "workspaces": list, "released": history, "slots": m.config.Slots, "workers": workers})
		case "POST":
			var req struct {
				Name         string
				Architecture string
			}
			if decodeCompute(r.Body, &req) != nil || !computeName.MatchString(req.Name) || (computeArch(req.Architecture) != "arm64" && req.Architecture != "amd64") {
				computeError(w, 400, "use a short lowercase workspace name and arm64 or amd64")
				return
			}
			supported := false
			for _, slot := range m.config.Slots {
				if computeArch(slot.Architecture) == computeArch(req.Architecture) {
					supported = true
					break
				}
			}
			if !supported {
				computeError(w, 409, "no worker enrolled for requested architecture")
				return
			}
			for _, item := range all {
				if requester != "" && item.Requester == requester {
					key := issuedWorkspaceKey(token, item.ID)
					if item.Name == req.Name && computeArch(item.Architecture) == computeArch(req.Architecture) && item.Digest == computeDigest(key) && item.Phase != "releasing" {
						computeReply(w, 200, fields{"ok": true, "workspace": publicWorkspace(item), "token": key})
						return
					}
					computeError(w, 409, "requester already holds a workspace or cleanup is pending")
					return
				}
				if item.Name == req.Name {
					computeError(w, 409, "workspace name already exists")
					return
				}
			}
			if len(all) >= 64 {
				computeError(w, 409, "workspace queue is full")
				return
			}
			id := computeID()
			key := "ws1_" + computeID() + computeID()
			if requester != "" {
				key = issuedWorkspaceKey(token, id)
			}
			item := workspace{ID: id, Architecture: computeArch(req.Architecture), Requester: requester, Name: req.Name, Created: time.Now().UTC(), Digest: computeDigest(key), Phase: "waiting"}
			if err = m.save(item); err != nil {
				computeError(w, 503, "could not persist workspace")
				return
			}
			computeReply(w, 201, fields{"ok": true, "workspace": publicWorkspace(item), "token": key})
		default:
			computeError(w, 405, "method not allowed")
		}
		return
	}
	stored, err := m.read(parts[0])
	var item *workspace
	if err == nil {
		item = &stored
	} else if !errors.Is(err, os.ErrNotExist) {
		computeError(w, 503, "workspace store unavailable")
		return
	}
	if scoped && (item == nil || item.Phase == "releasing" || subtle.ConstantTimeCompare([]byte(item.Digest), []byte(computeDigest(token))) != 1) {
		computeError(w, 401, "unauthorized")
		return
	}
	if runLookup && item != nil {
		for _, run := range item.Runs {
			if run.ID == parts[2] {
				run.Script = ""
				computeReply(w, 200, fields{"ok": true, "workspaceId": item.ID, "run": run, "report": run.report(time.Now())})
				return
			}
		}
		if _, known := item.Receipts[parts[2]]; known {
			computeError(w, 410, "run detail expired; command receipt retained, inspect workspace files")
			return
		}
		computeError(w, 404, "unknown run id")
		return
	}
	if item == nil || len(parts) > 2 {
		computeError(w, 404, "unknown workspace")
		return
	}
	action := ""
	if len(parts) == 2 {
		action = parts[1]
	}
	if action == "" && r.Method == "GET" {
		computeReply(w, 200, fields{"ok": true, "workspace": publicWorkspace(*item), "report": item.report(time.Now())})
		return
	}
	if action == "" && r.Method == "DELETE" {
		if !scoped && item.Cleanup != nil && item.Cleanup.Phase == "failed" {
			item.Cleanup = nil
		}
		item.Phase = "releasing"
		item.Digest = ""
	} else if item.Phase == "releasing" {
		computeError(w, 409, "release in progress")
		return
	} else if r.Method == "POST" && action == "token" && !scoped {
		fresh := "ws1_" + computeID() + computeID()
		item.Digest = computeDigest(fresh)
		if err = m.save(*item); err != nil {
			computeError(w, 503, "could not rotate credential")
			return
		}
		computeReply(w, 200, fields{"ok": true, "workspace": publicWorkspace(*item), "token": fresh})
		return
	} else if r.Method == "POST" && action == "runs" {
		var req struct{ ID, Command string }
		if decodeCompute(r.Body, &req) != nil || !computeName.MatchString(req.ID) || strings.TrimSpace(req.Command) == "" || len(req.Command) > 8192 || strings.ContainsRune(req.Command, 0) {
			computeError(w, 400, "supply a unique run id and a command of up to 8192 bytes")
			return
		}
		digest := computeDigest(req.Command)
		if prev, ok := item.Receipts[req.ID]; ok {
			if prev != digest {
				computeError(w, 409, "run id already used")
				return
			}
			computeReply(w, 200, fields{"ok": true, "workspace": publicWorkspace(*item)})
			return
		}
		if len(item.Receipts) >= 4096 {
			computeError(w, 409, "workspace run limit reached")
			return
		}
		if run := currentRun(item); run != nil {
			computeError(w, 409, "a run is already active")
			return
		}
		if item.Receipts == nil {
			item.Receipts = make(map[string]string)
		}
		item.Receipts[req.ID] = digest
		if len(item.Runs) >= 16 {
			item.Runs = item.Runs[1:]
		}
		now := time.Now().UTC()
		item.Runs = append(item.Runs, computeRun{CheckedAt: &now, ID: req.ID, Job: "compute-" + computeID(), Phase: "queued", Script: req.Command})
	} else if r.Method == "POST" && action == "pause" {
		if run := currentRun(item); run != nil {
			run.StopRequested = true
			run.Reason = "Pause requested"
			if run.Phase == "queued" || run.Phase == "submitting" {
				run.Phase = "paused"
			} else if run.Phase != "dispatching" {
				run.Phase = "stopping"
			}
		}
	} else {
		computeError(w, 405, "unsupported workspace operation")
		return
	}
	if err = m.save(*item); err != nil {
		computeError(w, 503, "could not persist workspace change")
		return
	}
	computeReply(w, 202, fields{"ok": true, "workspace": publicWorkspace(*item)})
}
func currentRun(w *workspace) *computeRun {
	if len(w.Runs) == 0 {
		return nil
	}
	r := &w.Runs[len(w.Runs)-1]
	switch r.Phase {
	case "queued", "submitting", "dispatching", "submitted", "running", "stopping":
		return r
	}
	return nil
}

func (s *server) scheduleWorkspaces(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		if err := s.computeTick(ctx); err != nil {
			log.Printf("compute scheduler: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
func (s *server) computeTick(ctx context.Context) error {
	m := s.compute
	m.mu.Lock()
	all, err := m.load()
	m.mu.Unlock()
	if err != nil {
		return err
	}
	used := map[string]bool{}
	for _, w := range all {
		if w.Slot != nil {
			used[w.Slot.Volume] = true
		}
	}
	// Existing reservations have distinct bound volumes. Observe each independently
	// while a single FIFO admission loop arbitrates unassigned volumes.
	var wg sync.WaitGroup
	results := make(chan error, len(all))
	var waiting []workspace
	for _, item := range all {
		if item.Slot == nil {
			waiting = append(waiting, item)
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.tickWorkspace(ctx, item.ID, nil, nil); err != nil {
				results <- fmt.Errorf("workspace %s: %w", item.ID, err)
			}
		}()
	}
	admissions := map[string]error{}
	for _, item := range waiting {
		if err := s.tickWorkspace(ctx, item.ID, used, admissions); err != nil {
			results <- fmt.Errorf("workspace %s: %w", item.ID, err)
		}
	}
	wg.Wait()
	close(results)
	var failures []error
	for err := range results {
		failures = append(failures, err)
	}
	return errors.Join(failures...)
}
func (s *server) tickWorkspace(parent context.Context, id string, used map[string]bool, admissions map[string]error) error {
	m := s.compute
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	m.mu.Lock()
	item, err := m.read(id)
	m.mu.Unlock()
	if err != nil {
		return err
	}
	w := &item
	before, _ := json.Marshal(w)
	waiting := ""
	if w.Slot == nil && w.Phase != "releasing" {
		waiting = "waiting for a free enrolled " + computeArch(w.Architecture) + " slot"
		for _, slot := range m.config.Slots {
			if computeArch(slot.Architecture) != computeArch(w.Architecture) || used[slot.Volume] {
				continue
			}
			admission, checked := admissions[slot.Volume]
			if !checked {
				admission = s.checkComputeCapacity(ctx, slot, false)
				admissions[slot.Volume] = admission
			}
			if admission != nil {
				waiting = admission.Error()
				continue
			}
			w.Slot = &slot
			used[slot.Volume] = true
			w.Phase = "ready"
			waiting = ""
			break
		}
	}
	observed := currentRun(w)
	// Claim the exact ledger snapshot before the first external submission.
	claimFailed := false
	claim := func() error {
		m.mu.Lock()
		defer m.mu.Unlock()
		if err := m.checkSnapshot(id, before); err != nil {
			return err
		}
		claimFailed = true
		if err := m.save(*w); err != nil {
			return err
		}
		saved, err := m.read(id)
		if err != nil {
			return err
		}
		before, err = json.Marshal(saved)
		claimFailed = err != nil
		return err
	}
	finished, advanceErr := s.advanceWorkspace(ctx, w, claim)
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkSnapshot(id, before); err != nil {
		if errors.Is(err, errWorkspaceChanged) {
			return nil
		}
		return err
	}
	if advanceErr != nil && claimFailed {
		return advanceErr
	}
	if advanceErr != nil {
		w.Message = advanceErr.Error()
	} else {
		w.Message = waiting
	}
	if observed != nil {
		observed.checked(time.Now().UTC(), w.Message)
	}
	if finished {
		if err = m.archive(*w); err != nil {
			return err
		}
		if err = os.Remove(filepath.Join(m.dir, w.ID+".json")); err == nil {
			err = m.syncDir()
		}
		if err != nil {
			return err
		}
		return nil
	}
	after, _ := json.Marshal(w)
	if string(before) != string(after) {
		if err = m.save(*w); err != nil {
			return err
		}
	}
	return nil
}

var errWorkspaceChanged = errors.New("workspace changed during observation")

func (m *workspaceManager) checkSnapshot(id string, expected []byte) error {
	current, err := m.read(id)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(current)
	if err != nil {
		return err
	}
	if !bytes.Equal(expected, raw) {
		return errWorkspaceChanged
	}
	return nil
}

func (s *server) advanceWorkspace(ctx context.Context, w *workspace, claim func() error) (bool, error) {
	if w.Slot == nil {
		return w.Phase == "releasing", nil
	}
	run := currentRun(w)
	if w.Phase == "releasing" {
		if run != nil {
			if run.Phase == "queued" || run.Phase == "submitting" {
				run.Phase = "paused"
				return false, nil
			}
			run.StopRequested = true
			if run.Phase != "dispatching" {
				run.Phase = "stopping"
			}
		} else {
			if w.Cleanup == nil {
				w.Cleanup = &computeRun{ID: "release", Job: "scrub-" + computeID(), Phase: "queued"}
				return false, nil
			}
			run = w.Cleanup
			if run.Phase == "done" {
				return true, nil
			}
			if run.Phase == "failed" {
				return false, errors.New("storage scrub failed; slot quarantined until operator recovery")
			}
		}
	}
	if run == nil {
		return false, nil
	}
	if (run.Phase == "queued" || run.Phase == "submitting") && !slices.Contains(s.compute.config.Slots, *w.Slot) {
		return false, errors.New("slot enrollment changed; restore the recorded slot before scheduling")
	}
	switch run.Phase {
	case "queued":
		if err := s.checkComputeCapacity(ctx, *w.Slot, false); err != nil {
			return false, err
		}
		run.Phase = "submitting" // commit intent before first external effect
	case "submitting":
		if err := s.checkComputeCapacity(ctx, *w.Slot, false); err != nil {
			return false, err
		}
		run.Phase = "dispatching"
		if err := claim(); err != nil {
			return false, err
		}
		if err := s.compute.request(ctx, "POST", "/v1/jobs"+workspaceQuery, workspaceJob(run.Job, w.ID, *w.Slot, s.compute.config.Image, run.Script, run == w.Cleanup), nil); err != nil {
			return false, err
		}
		run.Phase = "submitted"
		run.Script = ""
	case "dispatching":
		var existing struct{ ID string }
		err := s.compute.request(ctx, "GET", jobPath(run.Job)+workspaceQuery, nil, &existing)
		if errors.Is(err, errNomadMissing) {
			if run.StopRequested {
				return false, s.fenceRun(ctx, w, run, claim)
			}
			// Nomad uses create-only registration, and the launcher claims this
			// same job ID on disk before ever invoking a user command.
			if !slices.Contains(s.compute.config.Slots, *w.Slot) {
				return false, errors.New("restore recorded slot enrollment before retrying dispatch")
			}
			if err := s.checkComputeCapacity(ctx, *w.Slot, false); err != nil {
				return false, err
			}
			gate := &s.compute.retryGates[w.ID[0]]
			gate.Lock()
			defer gate.Unlock()
			// Recheck and journal the exact intent after admission, serialized with stop requests.
			run.Retried = true
			if err := claim(); err != nil {
				return false, err
			}
			err = s.compute.request(ctx, "POST", "/v1/jobs"+workspaceQuery, workspaceJob(run.Job, w.ID, *w.Slot, s.compute.config.Image, run.Script, run == w.Cleanup), nil)
		}
		if err != nil {
			return false, err
		}
		run.Phase = "submitted"
		run.Script = ""
	case "submitted", "running", "stopping":
		if run.StopRequested {
			run.Phase = "stopping"
		}
		var capacityErr error
		if run != w.Cleanup && run.Phase != "stopping" {
			probe, cancel := context.WithTimeout(ctx, 4*time.Second)
			err := s.checkComputeCapacity(probe, *w.Slot, true)
			cancel()
			if errors.Is(err, errComputeIneligible) || errors.Is(err, errComputeHeadroom) || errors.Is(err, errWorkerPressure) {
				run.Phase = "stopping"
				run.Reason = "paused to protect worker capacity or placement"
			} else {
				capacityErr = err
			}
		}
		err := s.observeComputeRun(ctx, run)
		if run == w.Cleanup && errors.Is(err, errDeadUnconfirmed) {
			run.Phase = "failed"
			run.Reason = "Scrub termination unconfirmed. Inspect storage and retry release."
			return false, err
		}
		if run == w.Cleanup && errors.Is(err, errNomadMissing) {
			run.Phase = "dispatching" // scrub is idempotent and guarded by the workspace lease
			return false, err
		}
		if run != w.Cleanup && run.Phase == "stopping" && (errors.Is(err, errNomadMissing) || errors.Is(err, errTerminationUnknown)) {
			return false, s.fenceRun(ctx, w, run, claim)
		}
		if run.Phase == "done" || run.Phase == "failed" {
			return false, err
		}
		return false, errors.Join(capacityErr, err)
	}
	return false, nil
}

// Only the original worker can prove a lost command no longer owns its disk.
// The trusted fence job takes the same slot lock and permanently consumes the
// original execution ID. Failed or disconnected probes never release a slot.
func (s *server) fenceRun(ctx context.Context, w *workspace, run *computeRun, claim func() error) error {
	if run.FenceJob == "" {
		run.FenceJob = "fence-" + computeID()
		if err := claim(); err != nil {
			return err
		}
	}
	fence := computeRun{Job: run.FenceJob, Phase: "submitted"}
	err := s.observeComputeRun(ctx, &fence)
	if errors.Is(err, errNomadMissing) {
		if !slices.Contains(s.compute.config.Slots, *w.Slot) {
			return errors.New("restore recorded slot enrollment before fencing the original command")
		}
		if err := s.checkComputeCapacity(ctx, *w.Slot, false); err != nil {
			return err
		}
		err = s.compute.request(ctx, "POST", "/v1/jobs"+workspaceQuery, workspaceOperationJob(fence.Job, w.ID, *w.Slot, s.compute.config.Image, run.Job, "fence"), nil)
	}
	if errors.Is(err, errDeadUnconfirmed) {
		// A second probe is harmless: both consume the same original ID under the volume lock.
		run.FenceJob = ""
		return err
	}
	if err != nil {
		return err
	}
	if fence.Phase == "done" {
		run.Phase = "paused"
		run.Reason = "Worker fenced the original execution ID; inspect saved files, command outcome unknown"
		run.Script = ""
		return nil
	}
	if fence.Phase == "failed" {
		run.FenceJob = ""
	}
	return errors.New("waiting for the original worker to confirm the command has stopped")
}
