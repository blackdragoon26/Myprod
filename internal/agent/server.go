package agent

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/blackdragoon26/Myprod/internal/pool"
)

const defaultAddr = "127.0.0.1:8790"

const (
	p4LensAppName      = "p4lens-api"
	p4LensImagePrefix  = "ghcr.io/openlabnetworks/p4lens-backend@sha256:"
	cutableAppName     = "cutable-api"
	cutableImagePrefix = "ghcr.io/blackdragoon26/cutable-api@sha256:"
)

type server struct {
	compute       *workspaceManager
	addr          string
	store         pool.Store
	token         string
	operatorAuth  bearerAuthenticator
	runNomad      func(context.Context, ...string) (string, error)
	dns           dnsManager
	deployMu      sync.Mutex
	secretRequest nomadRequest
}

type nomadNode struct {
	Version               string `json:"Version"`
	ID                    string `json:"ID"`
	Name                  string `json:"Name"`
	Status                string `json:"Status"`
	SchedulingEligibility string `json:"SchedulingEligibility"`
	Drain                 bool   `json:"Drain"`
}

type nomadJobStatus struct {
	Allocations []struct {
		ID               string `json:"ID"`
		EvalID           string `json:"EvalID"`
		DeploymentID     string `json:"DeploymentID"`
		JobID            string `json:"JobID"`
		JobVersion       uint64 `json:"JobVersion"`
		NodeName         string `json:"NodeName"`
		ClientStatus     string `json:"ClientStatus"`
		DesiredStatus    string `json:"DesiredStatus"`
		DeploymentStatus *struct {
			Healthy bool `json:"Healthy"`
		} `json:"DeploymentStatus"`
	} `json:"Allocations"`
	Evaluations []struct {
		ID                string                     `json:"ID"`
		Status            string                     `json:"Status"`
		BlockedEval       string                     `json:"BlockedEval"`
		FailedTGAllocs    map[string]json.RawMessage `json:"FailedTGAllocs"`
		QueuedAllocations map[string]int             `json:"QueuedAllocations"`
	} `json:"Evaluations"`
	LatestDeployment *struct {
		JobVersion uint64 `json:"JobVersion"`
		Status     string `json:"Status"`
	} `json:"LatestDeployment"`
}

type response struct {
	OK           bool                       `json:"ok"`
	Error        string                     `json:"error,omitempty"`
	Output       string                     `json:"output,omitempty"`
	Config       any                        `json:"config,omitempty"`
	State        any                        `json:"state,omitempty"`
	Checks       []check                    `json:"checks,omitempty"`
	System       systemState                `json:"system,omitempty"`
	Resources    []nodeResource             `json:"resources,omitempty"`
	DNS          dnsCapability              `json:"dns"`
	Capabilities agentCapabilities          `json:"capabilities,omitempty"`
	DeployTokens []pool.DeployTokenMetadata `json:"deployTokens,omitempty"`
	IssuedToken  *issuedDeployToken         `json:"issuedToken,omitempty"`
	Updated      string                     `json:"updated,omitempty"`
	Credentials  *credentialMetadata        `json:"credentials,omitempty"`
	Registries   []registryMetadata         `json:"registries,omitempty"`
}

type agentCapabilities struct {
	WorkspacesV1          bool `json:"workspacesV1"`
	AppSecretsV1          bool `json:"appSecretsV1"`
	RegistryConnectionsV1 bool `json:"registryConnectionsV1"`
	ManagedAppLifecycleV2 bool `json:"managedAppLifecycleV2"`
	AppDeployTokensV1     bool `json:"appDeployTokensV1"`
	ClerkOperatorAuthV1   bool `json:"clerkOperatorAuthV1"`
}

type issuedDeployToken struct {
	pool.DeployTokenMetadata
	Token string `json:"token"`
}

type check struct {
	Label     string `json:"label"`
	URL       string `json:"url"`
	OK        bool   `json:"ok"`
	Status    string `json:"status"`
	LatencyMS int64  `json:"latencyMs"`
}

type systemState struct {
	Nomad     string `json:"nomad"`
	Traefik   string `json:"traefik"`
	WireGuard string `json:"wireguard"`
}

type nodeResource struct {
	Name              string  `json:"name"`
	Status            string  `json:"status"`
	CPUUsedPercent    float64 `json:"cpuUsedPercent"`
	MemoryUsedBytes   uint64  `json:"memoryUsedBytes"`
	MemoryTotalBytes  uint64  `json:"memoryTotalBytes"`
	MemoryAvailable   uint64  `json:"memoryAvailableBytes"`
	MemoryUsedPercent float64 `json:"memoryUsedPercent"`
	DiskUsedBytes     uint64  `json:"diskUsedBytes"`
	DiskTotalBytes    uint64  `json:"diskTotalBytes"`
	DiskAvailable     uint64  `json:"diskAvailableBytes"`
	DiskUsedPercent   float64 `json:"diskUsedPercent"`
	UptimeSeconds     uint64  `json:"uptimeSeconds"`
	Error             string  `json:"error,omitempty"`
}

type nomadClientStats struct {
	AllocDirStats diskStat `json:"AllocDirStats"`
	CPU           []struct {
		Total float64 `json:"Total"`
	} `json:"CPU"`
	DiskStats []diskStat `json:"DiskStats"`
	Memory    struct {
		Available uint64 `json:"Available"`
		Total     uint64 `json:"Total"`
		Used      uint64 `json:"Used"`
	} `json:"Memory"`
	Uptime uint64 `json:"Uptime"`
}

type diskStat struct {
	Available   uint64  `json:"Available"`
	Mountpoint  string  `json:"Mountpoint"`
	Size        uint64  `json:"Size"`
	Used        uint64  `json:"Used"`
	UsedPercent float64 `json:"UsedPercent"`
}

func Serve(args []string) error {
	addr := defaultAddr
	storeDir := ".poolctl"
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--addr":
			i++
			if i >= len(args) {
				return errors.New("missing value for --addr")
			}
			addr = args[i]
		case "--store":
			i++
			if i >= len(args) {
				return errors.New("missing value for --store")
			}
			storeDir = args[i]
		default:
			return errors.New("usage: poolctl agent [--addr host:port] [--store dir]")
		}
	}
	token := strings.TrimSpace(os.Getenv("POOLCTL_AGENT_TOKEN"))
	if token == "" {
		return errors.New("POOLCTL_AGENT_TOKEN is required")
	}
	if !isLoopback(addr) && len(token) < 32 {
		return errors.New("POOLCTL_AGENT_TOKEN must be at least 32 characters when binding outside localhost")
	}
	deployToken := strings.TrimSpace(os.Getenv("POOLCTL_P4LENS_DEPLOY_TOKEN"))
	if deployToken != "" && len(deployToken) < 32 {
		return errors.New("POOLCTL_P4LENS_DEPLOY_TOKEN must be at least 32 characters")
	}
	cutableDeployToken := strings.TrimSpace(os.Getenv("POOLCTL_CUTABLE_DEPLOY_TOKEN"))
	if cutableDeployToken != "" && len(cutableDeployToken) < 32 {
		return errors.New("POOLCTL_CUTABLE_DEPLOY_TOKEN must be at least 32 characters")
	}
	appDeployTokens, err := parseAppDeployTokens(os.Getenv("POOLCTL_APP_DEPLOY_TOKENS_JSON"))
	if err != nil {
		return err
	}
	store := pool.NewStore(storeDir)
	legacyTokens := make([]pool.LegacyDeployToken, 0, len(appDeployTokens)+2)
	for appName, appToken := range appDeployTokens {
		legacyTokens = append(legacyTokens, pool.LegacyDeployToken{App: appName, Label: "Imported POOLCTL_APP_DEPLOY_TOKENS_JSON token", Token: appToken})
	}
	legacyTokens = append(legacyTokens,
		pool.LegacyDeployToken{App: p4LensAppName, Label: "Imported P4Lens compatibility token", Token: deployToken},
		pool.LegacyDeployToken{App: cutableAppName, Label: "Imported Cutable compatibility token", Token: cutableDeployToken},
	)
	if err := store.InitializeDeployTokens(legacyTokens); err != nil {
		return fmt.Errorf("initialize deploy token store: %w", err)
	}
	clerkAuth, err := newClerkSessionAuthenticatorFromEnv()
	if err != nil {
		return err
	}
	s := &server{
		addr: addr, store: store, token: token, operatorAuth: clerkAuth,
		runNomad: runNomad, dns: newNetlifyDNSFromEnv(),
	}

	mux := http.NewServeMux()
	if path := os.Getenv("POOLCTL_COMPUTE_CONFIG"); path != "" {
		s.compute, err = loadCompute(path, storeDir)
		if err != nil {
			return fmt.Errorf("cannot start configured workspace scheduler: %w", err)
		} else {
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() { defer close(done); s.scheduleWorkspaces(ctx) }()
			defer func() { cancel(); <-done; s.compute.writer.Close() }()
		}
	}
	mux.HandleFunc("/__poolctl/api/workspaces", s.handleWorkspace)
	mux.HandleFunc("/__poolctl/api/workspaces/", s.handleWorkspace)
	if os.Getenv("POOLCTL_MANAGED_CREDENTIALS") == "true" {
		s.secretRequest, err = newNomadSecretClient()
		if err != nil {
			return err
		}
	}
	mux.HandleFunc("/__poolctl/api/registries", s.handleRegistries)
	mux.HandleFunc("/__poolctl/api/registries/", s.handleRegistries)
	mux.HandleFunc("/__poolctl/api/health", s.handleHealth)
	mux.HandleFunc("/__poolctl/api/status", s.handleStatus)
	mux.HandleFunc("/__poolctl/api/action", s.handleAction)
	mux.HandleFunc("/__poolctl/api/apps", s.handleApps)
	mux.HandleFunc("/__poolctl/api/apps/", s.handleApp)
	mux.HandleFunc("/__poolctl/api/deploy/p4lens", s.handleP4LensDeploy)
	mux.HandleFunc("/__poolctl/api/deploy/cutable", s.handleCutableDeploy)
	mux.HandleFunc("/__poolctl/api/smoke", s.handleSmoke)

	fmt.Printf("poolctl agent listening on http://%s\n", addr)
	httpServer := &http.Server{Addr: addr, Handler: withHeaders(mux), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second, ReadTimeout: 2 * time.Minute}
	return httpServer.ListenAndServe()
}

func (s *server) handleP4LensDeploy(w http.ResponseWriter, r *http.Request) {
	s.handleScopedDeploy(w, r, p4LensAppName, p4LensImagePrefix)
}

func (s *server) handleCutableDeploy(w http.ResponseWriter, r *http.Request) {
	s.handleScopedDeploy(w, r, cutableAppName, cutableImagePrefix)
}

func (s *server) handleScopedDeploy(w http.ResponseWriter, r *http.Request, appName, imagePrefix string) {
	if !s.authorizedAppDeploy(w, r, appName) {
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, response{OK: false, Error: "method not allowed"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var req struct {
		Image string `json:"image"`
	}
	if err := decoder.Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, response{OK: false, Error: "invalid deployment: " + err.Error()})
		return
	}
	if !validScopedImage(req.Image, imagePrefix) {
		writeJSON(w, http.StatusBadRequest, response{OK: false, Error: fmt.Sprintf("image must be the immutable %s sha256 digest", strings.TrimSuffix(imagePrefix, "@sha256:"))})
		return
	}
	output, err := s.deployAppImage(r.Context(), appName, req.Image)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, response{OK: false, Error: err.Error(), Output: output})
		return
	}
	writeJSON(w, http.StatusOK, response{OK: true, Output: output, Updated: time.Now().UTC().Format(time.RFC3339)})
}

func (s *server) deployP4Lens(ctx context.Context, image string) (string, error) {
	return s.deployAppImage(ctx, p4LensAppName, image)
}

func (s *server) deployAppImage(ctx context.Context, appName, image string) (output string, deployErr error) {
	s.deployMu.Lock()
	defer s.deployMu.Unlock()

	cfg, state, err := s.store.Load()
	if err != nil {
		return "", err
	}
	app, ok := cfg.FindApp(appName)
	if !ok {
		return "", fmt.Errorf("unknown app %q", appName)
	}
	defer redactManagedDeployment(app.ManagedCredentials, &output, &deployErr)
	if !validImmutableImageUpdate(app.Image, image) {
		return "", fmt.Errorf("image must be an immutable sha256 digest in the app's existing repository %q", imageRepository(app.Image))
	}
	if app.ManageDNS && state.Apps[app.Name].DNSStatus != "ready" {
		return "", fmt.Errorf("managed DNS is %s", state.Apps[app.Name].DNSStatus)
	}
	placement := app.PreferNode
	if placement == "" {
		placement = "oracle-main"
	}
	if nodeState := state.Nodes[placement]; nodeState.Frozen || nodeState.Draining || nodeState.ReservedFor != "" {
		return "", fmt.Errorf("target node %s is unavailable: frozen=%t draining=%t reserved_for=%q", placement, nodeState.Frozen, nodeState.Draining, nodeState.ReservedFor)
	}
	for i := range cfg.Apps {
		if cfg.Apps[i].Name == app.Name {
			cfg.Apps[i].Image = image
			app = cfg.Apps[i]
			break
		}
	}
	file, err := s.renderAppJob(ctx, cfg, app.Name)
	if err != nil {
		return "", err
	}
	tmpDir, err := os.MkdirTemp("", "poolctl-agent-deploy-*")
	if err != nil {
		return "", fmt.Errorf("create deployment render directory: %w", err)
	}
	defer os.RemoveAll(tmpDir)
	if err := pool.WriteRendered(tmpDir, []pool.RenderedFile{file}); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	out, err := s.nomad(ctx, "job", "run", "-detach", tmpDir+"/"+file.Path)
	if err != nil {
		return out, err
	}
	evalID, err := submittedEvaluationID(out)
	if err != nil {
		return out, err
	}
	statusOut, err := s.verifyJobDeployment(ctx, app.Name, placement, evalID)
	if err != nil {
		return out + "\nDeployment was submitted, but verification failed:\n" + statusOut, err
	}
	if err := s.store.RecordAppDeployment(app.Name, placement, image); err != nil {
		return out, err
	}
	return out + "\nVerified Nomad job status:\n" + statusOut, nil
}

func imageRepository(image string) string {
	repository, _, _ := strings.Cut(image, "@")
	if colon := strings.LastIndex(repository, ":"); colon > strings.LastIndex(repository, "/") {
		repository = repository[:colon]
	}
	return repository
}

func validImmutableImageUpdate(current, next string) bool {
	prefix := imageRepository(current) + "@sha256:"
	digest := strings.TrimPrefix(next, prefix)
	if digest == next || len(digest) != 64 {
		return false
	}
	for _, char := range digest {
		if char < '0' || char > '9' {
			if char < 'a' || char > 'f' {
				return false
			}
		}
	}
	return true
}

func validP4LensImage(image string) bool {
	return validScopedImage(image, p4LensImagePrefix)
}

func validScopedImage(image, imagePrefix string) bool {
	digest := strings.TrimPrefix(image, imagePrefix)
	if digest == image || len(digest) != 64 {
		return false
	}
	for _, char := range digest {
		if char < '0' || char > '9' {
			if char < 'a' || char > 'f' {
				return false
			}
		}
	}
	return true
}

func (s *server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, response{OK: false, Error: "method not allowed"})
		return
	}
	writeJSON(w, http.StatusOK, response{OK: true, Updated: time.Now().UTC().Format(time.RFC3339)})
}

func (s *server) handleStatus(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(w, r) {
		return
	}
	cfg, state, err := s.store.Load()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, response{OK: false, Error: err.Error()})
		return
	}
	if reconciled, reconcileErr := s.reconcileNodeState(r.Context(), cfg, state); reconcileErr == nil {
		state = reconciled
	}
	writeJSON(w, http.StatusOK, response{
		OK:        true,
		Config:    cfg,
		State:     state,
		System:    readSystemState(r.Context()),
		Checks:    runSmokes(r.Context(), cfg),
		Resources: s.readNodeResources(r.Context()),
		DNS:       s.dnsCapability(),
		Capabilities: agentCapabilities{
			WorkspacesV1:          s.compute != nil,
			AppSecretsV1:          s.secretRequest != nil,
			RegistryConnectionsV1: s.secretRequest != nil,
			ManagedAppLifecycleV2: true,
			AppDeployTokensV1:     true,
			ClerkOperatorAuthV1:   s.operatorAuth != nil,
		},
		Updated: time.Now().UTC().Format(time.RFC3339),
	})
}

func (s *server) handleApps(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(w, r) {
		return
	}
	s.deployMu.Lock()
	defer s.deployMu.Unlock()
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, response{OK: false, Error: "method not allowed"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var app pool.App
	if err := decoder.Decode(&app); err != nil {
		writeJSON(w, http.StatusBadRequest, response{OK: false, Error: "invalid application: " + err.Error()})
		return
	}
	app.AllowWorkers = false
	app.ManagedCredentials = false
	if err := s.store.AddApp(app); err != nil {
		writeJSON(w, http.StatusBadRequest, response{OK: false, Error: err.Error()})
		return
	}
	output := fmt.Sprintf("Registered application %s for %s. No workload was deployed.\n", app.Name, app.PreferNode)
	if app.ManageDNS {
		result, dnsErr := s.syncAppDNS(r.Context(), app)
		output += fmt.Sprintf("Managed DNS: %s - %s\n", result.Status, result.Message)
		if dnsErr != nil {
			output += "Deployment remains blocked until managed DNS is ready.\n"
		}
	}
	writeJSON(w, http.StatusCreated, response{
		OK:      true,
		Output:  output,
		Updated: time.Now().UTC().Format(time.RFC3339),
	})
}

func (s *server) handleApp(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/__poolctl/api/apps/")
	parts := strings.Split(path, "/")
	if len(parts) == 0 || parts[0] == "" {
		writeJSON(w, http.StatusNotFound, response{OK: false, Error: "missing app name"})
		return
	}
	name := parts[0]
	if (len(parts) == 2 || len(parts) == 3) && parts[1] == "credentials" {
		operation := ""
		if len(parts) == 3 {
			operation = parts[2]
		}
		s.handleAppCredentials(w, r, name, operation)
		return
	}
	if len(parts) >= 2 && parts[1] == "deploy-tokens" {
		s.handleAppDeployTokens(w, r, name, parts[2:])
		return
	}
	if len(parts) == 2 && parts[1] == "image" {
		if !s.authorizedAppDeploy(w, r, name) {
			return
		}
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, response{OK: false, Error: "method not allowed"})
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		var req struct {
			Image string `json:"image"`
		}
		if err := decoder.Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, response{OK: false, Error: "invalid image update: " + err.Error()})
			return
		}
		cfg, _, err := s.store.Load()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, response{OK: false, Error: err.Error()})
			return
		}
		app, ok := cfg.FindApp(name)
		if !ok {
			writeJSON(w, http.StatusNotFound, response{OK: false, Error: fmt.Sprintf("unknown app %q", name)})
			return
		}
		if !validImmutableImageUpdate(app.Image, req.Image) {
			writeJSON(w, http.StatusBadRequest, response{OK: false, Error: fmt.Sprintf("image must be an immutable sha256 digest in the app's existing repository %q", imageRepository(app.Image))})
			return
		}
		output, err := s.deployAppImage(r.Context(), name, req.Image)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, response{OK: false, Error: err.Error(), Output: output})
			return
		}
		writeJSON(w, http.StatusOK, response{OK: true, Output: output, Updated: time.Now().UTC().Format(time.RFC3339)})
		return
	}
	if len(parts) != 1 {
		writeJSON(w, http.StatusNotFound, response{OK: false, Error: "unknown application endpoint"})
		return
	}
	if !s.authorized(w, r) {
		return
	}
	if r.Method != http.MethodPut {
		writeJSON(w, http.StatusMethodNotAllowed, response{OK: false, Error: "method not allowed"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var app pool.App
	if err := decoder.Decode(&app); err != nil {
		writeJSON(w, http.StatusBadRequest, response{OK: false, Error: "invalid application: " + err.Error()})
		return
	}
	app.AllowWorkers = false
	s.deployMu.Lock()
	defer s.deployMu.Unlock()
	if s.secretRequest != nil {
		d, _, err := s.credentialDocument(r.Context(), name)
		if err != nil {
			writeJSON(w, 503, response{Error: "Cannot verify applied credentials"})
			return
		}
		if d.Active != nil {
			app.Name = name
			if _, err := withCredentialVersion(pool.Config{Apps: []pool.App{app}}, name, d.Active); err != nil {
				writeJSON(w, 400, response{Error: err.Error()})
				return
			}
		}
	}
	if err := s.store.UpdateApp(name, app); err != nil {
		writeJSON(w, http.StatusBadRequest, response{OK: false, Error: err.Error()})
		return
	}
	output := fmt.Sprintf("Updated application %s. Deploy the configuration when ready.\n", name)
	if app.ManageDNS {
		app.Name = name
		result, dnsErr := s.syncAppDNS(r.Context(), app)
		output += fmt.Sprintf("Managed DNS: %s - %s\n", result.Status, result.Message)
		if dnsErr != nil {
			output += "Deployment remains blocked until managed DNS is ready.\n"
		}
	}
	writeJSON(w, http.StatusOK, response{OK: true, Output: output, Updated: time.Now().UTC().Format(time.RFC3339)})
}

func (s *server) handleAppDeployTokens(w http.ResponseWriter, r *http.Request, appName string, remainder []string) {
	if !s.authorized(w, r) {
		return
	}
	cfg, _, err := s.store.Load()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, response{OK: false, Error: err.Error()})
		return
	}
	if _, ok := cfg.FindApp(appName); !ok {
		writeJSON(w, http.StatusNotFound, response{OK: false, Error: fmt.Sprintf("unknown app %q", appName)})
		return
	}
	if len(remainder) == 0 {
		switch r.Method {
		case http.MethodGet:
			tokens, err := s.store.ListDeployTokens(appName)
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, response{OK: false, Error: err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, response{OK: true, DeployTokens: tokens, Updated: time.Now().UTC().Format(time.RFC3339)})
		case http.MethodPost:
			r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
			decoder := json.NewDecoder(r.Body)
			decoder.DisallowUnknownFields()
			var req struct {
				Label string `json:"label"`
			}
			if err := decoder.Decode(&req); err != nil {
				writeJSON(w, http.StatusBadRequest, response{OK: false, Error: "invalid deploy token request: " + err.Error()})
				return
			}
			plaintext, metadata, err := s.store.MintDeployToken(appName, req.Label)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, response{OK: false, Error: err.Error()})
				return
			}
			writeJSON(w, http.StatusCreated, response{OK: true, IssuedToken: &issuedDeployToken{DeployTokenMetadata: metadata, Token: plaintext}, Updated: time.Now().UTC().Format(time.RFC3339)})
		default:
			writeJSON(w, http.StatusMethodNotAllowed, response{OK: false, Error: "method not allowed"})
		}
		return
	}
	if len(remainder) == 1 && remainder[0] != "" && r.Method == http.MethodDelete {
		if err := s.store.RevokeDeployToken(appName, remainder[0]); err != nil {
			writeJSON(w, http.StatusNotFound, response{OK: false, Error: err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, response{OK: true, Output: fmt.Sprintf("Revoked deploy token for %s.", appName), Updated: time.Now().UTC().Format(time.RFC3339)})
		return
	}
	writeJSON(w, http.StatusMethodNotAllowed, response{OK: false, Error: "method not allowed"})
}

func (s *server) handleSmoke(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(w, r) {
		return
	}
	cfg, _, err := s.store.Load()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, response{OK: false, Error: err.Error()})
		return
	}
	checks := runSmokes(r.Context(), cfg)
	ok := true
	for _, check := range checks {
		ok = ok && check.OK
	}
	writeJSON(w, http.StatusOK, response{OK: ok, Checks: checks, Updated: time.Now().UTC().Format(time.RFC3339)})
}

func (s *server) handleAction(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, response{OK: false, Error: "method not allowed"})
		return
	}
	var req struct {
		Action string `json:"action"`
		Name   string `json:"name"`
		Value  string `json:"value"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, response{OK: false, Error: err.Error()})
		return
	}
	output, err := s.runAction(r.Context(), req.Action, req.Name, req.Value)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, response{OK: false, Error: err.Error(), Output: output})
		return
	}
	writeJSON(w, http.StatusOK, response{OK: true, Output: output, Updated: time.Now().UTC().Format(time.RFC3339)})
}

func (s *server) runAction(ctx context.Context, action, name, value string) (result string, actionErr error) {
	switch action {
	case "control-status":
		return run(ctx, "systemctl", "is-active", "nomad", "traefik", "wg-quick@wg0")
	case "app-dns-sync":
		if name == "" {
			return "", errors.New("missing app name")
		}
		cfg, _, err := s.store.Load()
		if err != nil {
			return "", err
		}
		app, ok := cfg.FindApp(name)
		if !ok {
			return "", fmt.Errorf("unknown app %q", name)
		}
		if !app.ManageDNS {
			return "", fmt.Errorf("app %s uses externally managed DNS", name)
		}
		result, err := s.syncAppDNS(ctx, app)
		output := fmt.Sprintf("Managed DNS %s: %s\n", result.Status, result.Message)
		return output, err
	case "app-deploy":
		if name == "" {
			return "", errors.New("missing app name")
		}
		s.deployMu.Lock()
		defer s.deployMu.Unlock()

		cfg, state, err := s.store.Load()
		if err != nil {
			return "", err
		}
		app, ok := cfg.FindApp(name)
		if !ok {
			return "", fmt.Errorf("unknown app %q", name)
		}
		defer redactManagedDeployment(app.ManagedCredentials, &result, &actionErr)
		if app.ManageDNS {
			result, dnsErr := s.syncAppDNS(ctx, app)
			if dnsErr != nil {
				return "", fmt.Errorf("managed DNS %s: %w", result.Status, dnsErr)
			}
			if result.Status != "ready" {
				return "", fmt.Errorf("managed DNS is %s: %s", result.Status, result.Message)
			}
			cfg, state, err = s.store.Load()
			if err != nil {
				return "", err
			}
		}
		placement := app.PreferNode
		if placement == "" {
			placement = "oracle-main"
		}
		if nodeState := state.Nodes[placement]; nodeState.Frozen || nodeState.Draining || nodeState.ReservedFor != "" {
			return "", fmt.Errorf("target node %s is unavailable: frozen=%t draining=%t reserved_for=%q", placement, nodeState.Frozen, nodeState.Draining, nodeState.ReservedFor)
		}
		file, err := s.renderAppJob(ctx, cfg, name)
		if err != nil {
			return "", err
		}
		tmpDir, err := os.MkdirTemp("", "poolctl-agent-deploy-*")
		if err != nil {
			return "", fmt.Errorf("create deployment render directory: %w", err)
		}
		defer os.RemoveAll(tmpDir)
		if err := pool.WriteRendered(tmpDir, []pool.RenderedFile{file}); err != nil {
			return "", err
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer cancel()
		out, err := s.nomad(ctx, "job", "run", "-detach", tmpDir+"/"+file.Path)
		if err != nil {
			return out, err
		}
		evalID, err := submittedEvaluationID(out)
		if err != nil {
			return out, err
		}
		statusOut, statusErr := s.verifyJobDeployment(ctx, name, placement, evalID)
		if statusErr != nil {
			return out + "\nDeployment was submitted, but verification failed:\n" + statusOut, statusErr
		}
		if err := s.store.RecordAppDeployment(app.Name, placement, ""); err != nil {
			return out, err
		}
		return out + "\nVerified Nomad job status:\n" + statusOut, nil
	case "app-delete":
		if name == "" {
			return "", errors.New("missing app name")
		}
		s.deployMu.Lock()
		defer s.deployMu.Unlock()
		cfg, _, err := s.store.Load()
		if err != nil {
			return "", err
		}
		app, ok := cfg.FindApp(name)
		if !ok {
			return "", fmt.Errorf("unknown app %q", name)
		}
		output := ""
		if app.ManagedCredentials && s.secretRequest == nil {
			return "", errors.New("Enable managed credentials before deleting this app")
		}
		if _, markerErr := os.Stat(s.store.CredentialDeploymentMarker(name)); !errors.Is(markerErr, os.ErrNotExist) {
			return "", errors.New("Reconcile the unfinished credential deployment before deleting this application")
		}
		if err := s.purgeExactAppJob(ctx, name); err != nil {
			return "", fmt.Errorf("stop application before deletion: %w", err)
		}
		if err := s.deleteAppCredentials(ctx, name); err != nil {
			return output, fmt.Errorf("workload stopped but credential cleanup failed: %w", err)
		}
		if err := s.store.DeleteApp(name); err != nil {
			return output, err
		}
		output += fmt.Sprintf("\nDeleted application %s from Myprod configuration.\n", name)
		if app.ManageDNS {
			output += fmt.Sprintf("Managed DNS record for %s was preserved and must be reviewed separately.\n", app.Domain)
		}
		return output, nil
	case "app-render":
		if name == "" {
			return "", errors.New("missing app name")
		}
		cfg, _, err := s.store.Load()
		if err != nil {
			return "", err
		}
		file, err := s.renderAppJob(ctx, cfg, name)
		if err != nil {
			return "", err
		}
		if err := pool.WriteRendered("/tmp/poolctl-agent-rendered", []pool.RenderedFile{file}); err != nil {
			return "", err
		}
		return "rendered /tmp/poolctl-agent-rendered/" + file.Path + "\n", nil
	case "node-freeze", "node-unfreeze", "node-drain", "node-cancel-drain", "node-reserve", "node-release":
		if name == "" {
			return "", errors.New("missing node name")
		}
		cfg, state, err := s.store.Load()
		if err != nil {
			return "", err
		}
		node, ok := cfg.FindNode(name)
		if !ok {
			return "", fmt.Errorf("unknown node %q", name)
		}
		liveNode, err := s.findNomadNode(ctx, name)
		if err != nil {
			return "", err
		}
		var output string
		switch action {
		case "node-freeze":
			output, err = s.nomad(ctx, "node", "eligibility", "-disable", liveNode.ID)
			if err != nil {
				return output, err
			}
			state.SetFrozen(name, true)
		case "node-unfreeze":
			current := state.Nodes[name]
			if current.ReservedFor != "" {
				return "", fmt.Errorf("node is reserved for %q; release the reservation before unfreezing", current.ReservedFor)
			}
			if current.Draining || liveNode.Drain {
				return "", errors.New("node is draining; cancel the drain before unfreezing")
			}
			output, err = s.nomad(ctx, "node", "eligibility", "-enable", liveNode.ID)
			if err != nil {
				return output, err
			}
			state.SetFrozen(name, false)
		case "node-drain":
			if current := state.Nodes[name]; current.ReservedFor != "" {
				return "", fmt.Errorf("node is reserved for %q; release the reservation before draining", current.ReservedFor)
			}
			output, err = s.nomad(ctx, "node", "drain", "-enable", "-detach", "-yes", "-m", "poolctl web drain", liveNode.ID)
			if err != nil {
				return output, err
			}
			state.SetDraining(name, true)
		case "node-cancel-drain":
			output, err = s.nomad(ctx, "node", "drain", "-disable", "-keep-ineligible", "-yes", "-m", "poolctl web drain cancelled", liveNode.ID)
			if err != nil {
				return output, err
			}
			state.SetDraining(name, false)
			state.SetFrozen(name, true)
		case "node-reserve":
			project := strings.TrimSpace(value)
			if !validProjectID(project) {
				return "", errors.New("project id must contain only letters, numbers, dash, or underscore")
			}
			if node.Role == "control-plane" {
				return "", errors.New("control-plane nodes cannot be reserved for projects")
			}
			current := state.Nodes[name]
			if current.ReservedFor != "" && current.ReservedFor != project {
				return "", fmt.Errorf("node is already reserved for %q", current.ReservedFor)
			}
			allocations, allocErr := s.activeAllocations(ctx, liveNode.ID)
			if allocErr != nil {
				return "", allocErr
			}
			if len(allocations) != 0 {
				return "", fmt.Errorf("node has active allocations (%s); drain it before reserving", strings.Join(allocations, ", "))
			}
			output, err = s.nomad(ctx, "node", "eligibility", "-disable", liveNode.ID)
			if err != nil {
				return output, err
			}
			state.SetReserved(name, project)
			output += fmt.Sprintf("\nReserved %s exclusively for project %s.\n", name, project)
		case "node-release":
			current := state.Nodes[name]
			if current.ReservedFor == "" {
				return "", errors.New("node has no project reservation")
			}
			project := current.ReservedFor
			state.SetReserved(name, "")
			state.SetFrozen(name, true)
			output = fmt.Sprintf("Released project %s from %s. The node remains ineligible until Unfreeze is explicitly confirmed.\n", project, name)
		}
		if err := s.store.SaveState(state); err != nil {
			return "", err
		}
		return output + fmt.Sprintf("%s applied to %s\n", action, name), nil
	default:
		return "", fmt.Errorf("unknown action %q", action)
	}
}

func (s *server) dnsCapability() dnsCapability {
	if s.dns == nil {
		return dnsCapability{Provider: "netlify"}
	}
	return s.dns.Capability()
}

func (s *server) syncAppDNS(ctx context.Context, app pool.App) (dnsResult, error) {
	if !app.ManageDNS {
		return dnsResult{Status: "manual", Message: "DNS is managed outside Myprod"}, nil
	}
	if s.dns == nil {
		result := dnsResult{Status: "unconfigured", Message: "DNS automation is not configured on Oracle"}
		_ = s.store.SetAppDNS(app.Name, result.Status, result.Message)
		return result, errors.New(result.Message)
	}
	result, err := s.dns.EnsureA(ctx, app.Domain)
	status := result.Status
	if status == "" {
		status = "error"
	}
	message := result.Message
	if message == "" && err != nil {
		message = err.Error()
	}
	if saveErr := s.store.SetAppDNS(app.Name, status, message); saveErr != nil {
		return dnsResult{Status: status, Message: message}, saveErr
	}
	return dnsResult{Status: status, Message: message}, err
}

func (s *server) nomad(ctx context.Context, args ...string) (string, error) {
	if s.runNomad == nil {
		return runNomad(ctx, args...)
	}
	return s.runNomad(ctx, args...)
}

func submittedEvaluationID(output string) (string, error) {
	for _, line := range strings.Split(output, "\n") {
		if value, found := strings.CutPrefix(strings.TrimSpace(line), "Evaluation ID:"); found {
			if evalID := strings.TrimSpace(value); evalID != "" {
				return evalID, nil
			}
		}
	}
	return "", errors.New("Nomad submission did not report an evaluation ID")
}

func (s *server) verifyJobDeployment(ctx context.Context, jobName, expectedNode, evalID string) (string, error) {
	var lastOutput string
	var lastReason string
	const attempts = 45
	for attempt := 0; attempt < attempts; attempt++ {
		out, err := s.nomad(ctx, "job", "status", "-json", jobName)
		lastOutput = out
		if err != nil {
			lastReason = fmt.Sprintf("read job status: %v", err)
		} else {
			verified, reason, parseErr := deploymentVerified([]byte(out), jobName, expectedNode, evalID)
			if parseErr != nil {
				return out, parseErr
			}
			if verified {
				return out, nil
			}
			lastReason = reason
		}
		if attempt < attempts-1 {
			select {
			case <-ctx.Done():
				return lastOutput, ctx.Err()
			case <-time.After(2 * time.Second):
			}
		}
	}
	diagnostics := s.deploymentDiagnostics(ctx, lastOutput, evalID)
	if diagnostics != "" {
		lastOutput += "\nNomad deployment diagnostics:\n" + diagnostics
	}
	return lastOutput, fmt.Errorf("job %s did not become healthy on %s within 90 seconds: %s", jobName, expectedNode, lastReason)
}

func (s *server) deploymentDiagnostics(ctx context.Context, jobStatus, evalID string) string {
	var sections []string
	if out, err := s.nomad(ctx, "eval", "status", evalID); err == nil || strings.TrimSpace(out) != "" {
		sections = append(sections, "$ nomad eval status "+evalID+"\n"+limitDiagnostic(out))
	}
	var statuses []nomadJobStatus
	if err := json.Unmarshal([]byte(jobStatus), &statuses); err != nil {
		var status nomadJobStatus
		if json.Unmarshal([]byte(jobStatus), &status) == nil {
			statuses = []nomadJobStatus{status}
		}
	}
	seen := map[string]bool{}
	for _, status := range statuses {
		for _, allocation := range status.Allocations {
			if allocation.ID == "" || seen[allocation.ID] {
				continue
			}
			seen[allocation.ID] = true
			out, err := s.nomad(ctx, "alloc", "status", allocation.ID)
			if err == nil || strings.TrimSpace(out) != "" {
				sections = append(sections, "$ nomad alloc status "+allocation.ID+"\n"+limitDiagnostic(out))
			}
		}
	}
	return strings.Join(sections, "\n\n")
}

func limitDiagnostic(raw string) string {
	raw = strings.TrimSpace(raw)
	const max = 12 << 10
	if len(raw) <= max {
		return raw
	}
	return raw[:max] + "\n... diagnostic output truncated ..."
}

func deploymentVerified(raw []byte, jobName, expectedNode, evalID string) (bool, string, error) {
	var statuses []nomadJobStatus
	if err := json.Unmarshal(raw, &statuses); err != nil {
		var status nomadJobStatus
		if objectErr := json.Unmarshal(raw, &status); objectErr != nil {
			return false, "", fmt.Errorf("parse Nomad job status: %w", err)
		}
		statuses = []nomadJobStatus{status}
	}
	// Nomad may schedule later batches under another evaluation in the same deployment.
	deployments := map[string]bool{}
	for _, status := range statuses {
		for _, a := range status.Allocations {
			if a.JobID == jobName && a.EvalID == evalID && a.DeploymentID != "" {
				deployments[a.DeploymentID] = true
			}
		}
	}
	seen := 0
	for _, status := range statuses {
		for _, allocation := range status.Allocations {
			if allocation.JobID != jobName || (evalID != "" && allocation.EvalID != evalID && !deployments[allocation.DeploymentID]) {
				continue
			}
			seen++
			if (expectedNode == "" || allocation.NodeName == expectedNode) && allocation.DesiredStatus == "run" && allocation.ClientStatus == "running" && allocation.DeploymentStatus != nil && allocation.DeploymentStatus.Healthy {
				return true, "", nil
			}
		}
	}
	if seen == 0 {
		for _, status := range statuses {
			if status.unchangedAndRunning(jobName, expectedNode, evalID) {
				return true, "", nil
			}
		}
		return false, fmt.Sprintf("no allocations were reported for evaluation %s", evalID), nil
	}
	return false, fmt.Sprintf("%d allocation(s) exist but none are healthy and running on %s", seen, expectedNode), nil
}

// unchangedAndRunning reports whether an evaluation finished without placing
// anything because the submitted job was already running as is. Nomad then
// creates no allocation for the evaluation, so the current one is checked.
func (status nomadJobStatus) unchangedAndRunning(jobName, expectedNode, evalID string) bool {
	finished := false
	for _, eval := range status.Evaluations {
		if eval.ID != evalID || eval.Status != "complete" || eval.BlockedEval != "" || len(eval.FailedTGAllocs) != 0 {
			continue
		}
		finished = true
		for _, queued := range eval.QueuedAllocations {
			finished = finished && queued == 0
		}
	}
	if !finished {
		return false
	}
	var version uint64
	deployed := false
	if status.LatestDeployment != nil {
		version = status.LatestDeployment.JobVersion
		deployed = status.LatestDeployment.Status == "successful"
	}
	for _, allocation := range status.Allocations {
		if allocation.JobID == jobName {
			version = max(version, allocation.JobVersion)
		}
	}
	for _, allocation := range status.Allocations {
		if allocation.JobID != jobName || allocation.JobVersion != version || (expectedNode != "" && allocation.NodeName != expectedNode) || allocation.DesiredStatus != "run" || allocation.ClientStatus != "running" {
			continue
		}
		// Nomad tracks health only during a deployment. An allocation that was
		// replaced after a successful one has no health to read.
		if allocation.DeploymentStatus == nil && deployed || allocation.DeploymentStatus != nil && allocation.DeploymentStatus.Healthy {
			return true
		}
	}
	return false
}

func (s *server) listNomadNodes(ctx context.Context) ([]nomadNode, error) {
	out, err := s.nomad(ctx, "node", "status", "-json")
	if err != nil {
		return nil, fmt.Errorf("list Nomad nodes: %w: %s", err, strings.TrimSpace(out))
	}
	var nodes []nomadNode
	if err := json.Unmarshal([]byte(out), &nodes); err != nil {
		return nil, fmt.Errorf("parse Nomad node list: %w", err)
	}
	return nodes, nil
}

func (s *server) findNomadNode(ctx context.Context, name string) (nomadNode, error) {
	nodes, err := s.listNomadNodes(ctx)
	if err != nil {
		return nomadNode{}, err
	}
	for _, node := range nodes {
		if node.Name == name {
			return node, nil
		}
	}
	return nomadNode{}, fmt.Errorf("Nomad node %q is not registered", name)
}

// activeAllocations lists what still runs on a node. "nomad node status -json"
// has no allocations in it, so this asks the API directly.
func (s *server) activeAllocations(ctx context.Context, nodeID string) ([]string, error) {
	out, err := s.nomad(ctx, "operator", "api", "/v1/node/"+nodeID+"/allocations")
	if err != nil {
		return nil, fmt.Errorf("read Nomad node allocations: %w: %s", err, strings.TrimSpace(out))
	}
	var allocations []struct {
		ID           string `json:"ID"`
		JobID        string `json:"JobID"`
		ClientStatus string `json:"ClientStatus"`
	}
	// An idle node answers []. Anything that is not a list must not pass as idle.
	if err := json.Unmarshal([]byte(out), &allocations); err != nil {
		return nil, fmt.Errorf("parse Nomad node allocations: %w", err)
	}
	if allocations == nil {
		return nil, errors.New("Nomad did not return an allocation list for the node")
	}
	var active []string
	for _, allocation := range allocations {
		switch allocation.ClientStatus {
		case "complete", "failed", "lost":
			continue
		}
		// An allocation told to stop still holds the node until its client status changes.
		active = append(active, allocation.JobID+"/"+allocation.ID[:min(8, len(allocation.ID))])
	}
	return active, nil
}

func (s *server) readNodeResources(ctx context.Context) []nodeResource {
	nodes, err := s.listNomadNodes(ctx)
	if err != nil {
		return []nodeResource{{Status: "unavailable", Error: err.Error()}}
	}
	resources := make([]nodeResource, 0, len(nodes))
	for _, node := range nodes {
		item := nodeResource{Name: node.Name, Status: node.Status}
		if node.Status == "down" || node.Status == "disconnected" {
			resources = append(resources, item)
			continue
		}
		statsCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		out, statsErr := s.nomad(statsCtx, "operator", "api", "/v1/client/stats?node_id="+node.ID)
		cancel()
		if statsErr != nil {
			item.Error = strings.TrimSpace(out)
			if item.Error == "" {
				item.Error = statsErr.Error()
			}
			resources = append(resources, item)
			continue
		}
		var stats nomadClientStats
		if err := json.Unmarshal([]byte(out), &stats); err != nil {
			item.Error = "parse Nomad client stats: " + err.Error()
			resources = append(resources, item)
			continue
		}
		for _, cpu := range stats.CPU {
			item.CPUUsedPercent += cpu.Total
		}
		if len(stats.CPU) > 0 {
			item.CPUUsedPercent /= float64(len(stats.CPU))
		}
		item.MemoryUsedBytes = stats.Memory.Used
		item.MemoryTotalBytes = stats.Memory.Total
		item.MemoryAvailable = stats.Memory.Available
		if stats.Memory.Total > 0 {
			item.MemoryUsedPercent = float64(stats.Memory.Used) / float64(stats.Memory.Total) * 100
		}
		disk := stats.AllocDirStats
		for _, candidate := range stats.DiskStats {
			if candidate.Mountpoint == "/" {
				disk = candidate
				break
			}
		}
		item.DiskUsedBytes = disk.Used
		item.DiskTotalBytes = disk.Size
		item.DiskAvailable = disk.Available
		item.DiskUsedPercent = disk.UsedPercent
		item.UptimeSeconds = stats.Uptime
		resources = append(resources, item)
	}
	return resources
}

func (s *server) reconcileNodeState(ctx context.Context, cfg pool.Config, state pool.State) (pool.State, error) {
	nodes, err := s.listNomadNodes(ctx)
	if err != nil {
		return state, err
	}
	byName := make(map[string]nomadNode, len(nodes))
	for _, node := range nodes {
		byName[node.Name] = node
	}
	changed := false
	for _, configured := range cfg.Nodes {
		live, ok := byName[configured.Name]
		if !ok {
			continue
		}
		current := state.Nodes[configured.Name]
		frozen := live.SchedulingEligibility != "eligible"
		if current.Frozen != frozen || current.Draining != live.Drain {
			current.Frozen = frozen
			current.Draining = live.Drain
			state.Nodes[configured.Name] = current
			changed = true
		}
	}
	if changed {
		if err := s.store.SaveState(state); err != nil {
			return state, err
		}
	}
	return state, nil
}

func validProjectID(raw string) bool {
	if raw == "" {
		return false
	}
	for _, r := range raw {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			continue
		}
		return false
	}
	return true
}

func (s *server) authorized(w http.ResponseWriter, r *http.Request) bool {
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return false
	}
	got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || got == "" {
		writeJSON(w, http.StatusUnauthorized, response{Error: "unauthorized"})
		return false
	}
	if s.token != "" && subtle.ConstantTimeCompare([]byte(got), []byte(s.token)) == 1 {
		return true
	}
	if s.operatorAuth != nil && s.operatorAuth.Authorize(r.Context(), got) {
		return true
	}
	writeJSON(w, http.StatusUnauthorized, response{OK: false, Error: "unauthorized"})
	return false
}

func (s *server) authorizedAppDeploy(w http.ResponseWriter, r *http.Request, appName string) bool {
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return false
	}
	got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || got == "" {
		writeJSON(w, http.StatusUnauthorized, response{Error: "unauthorized"})
		return false
	}
	if s.token != "" && subtle.ConstantTimeCompare([]byte(got), []byte(s.token)) == 1 {
		return true
	}
	if s.operatorAuth != nil && s.operatorAuth.Authorize(r.Context(), got) {
		return true
	}
	authorized, err := s.store.AuthorizeDeployToken(appName, got)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, response{OK: false, Error: "deploy token authorization failed"})
		return false
	}
	if authorized {
		return true
	}
	writeJSON(w, http.StatusUnauthorized, response{OK: false, Error: "unauthorized"})
	return false
}

func parseAppDeployTokens(raw string) (map[string]string, error) {
	tokens := map[string]string{}
	if strings.TrimSpace(raw) == "" {
		return tokens, nil
	}
	if err := json.Unmarshal([]byte(raw), &tokens); err != nil {
		return nil, fmt.Errorf("POOLCTL_APP_DEPLOY_TOKENS_JSON must be a JSON object of app names to tokens: %w", err)
	}
	if len(tokens) > 64 {
		return nil, errors.New("POOLCTL_APP_DEPLOY_TOKENS_JSON may configure at most 64 apps")
	}
	for name, token := range tokens {
		if !validProjectID(name) {
			return nil, fmt.Errorf("POOLCTL_APP_DEPLOY_TOKENS_JSON contains invalid app name %q", name)
		}
		if len(strings.TrimSpace(token)) < 32 {
			return nil, fmt.Errorf("deploy token for app %q must be at least 32 characters", name)
		}
		tokens[name] = strings.TrimSpace(token)
	}
	return tokens, nil
}

func readSystemState(ctx context.Context) systemState {
	return systemState{
		Nomad:     firstLine(mustRun(ctx, "systemctl", "is-active", "nomad")),
		Traefik:   firstLine(mustRun(ctx, "systemctl", "is-active", "traefik")),
		WireGuard: firstLine(mustRun(ctx, "systemctl", "is-active", "wg-quick@wg0")),
	}
}

func runSmokes(ctx context.Context, cfg pool.Config) []check {
	var checks []check
	for _, app := range cfg.Apps {
		if app.Domain == "" {
			continue
		}
		path := app.HealthPath
		if path == "" {
			path = "/"
		}
		checks = append(checks, smoke(ctx, "HTTP", "http://"+app.Domain+path))
		checks = append(checks, smoke(ctx, "HTTPS", "https://"+app.Domain+path))
	}
	return checks
}

func smoke(ctx context.Context, label, url string) check {
	started := time.Now()
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return check{Label: label, URL: url, Status: err.Error(), LatencyMS: time.Since(started).Milliseconds()}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return check{Label: label, URL: url, Status: err.Error(), LatencyMS: time.Since(started).Milliseconds()}
	}
	defer resp.Body.Close()
	return check{Label: label, URL: url, OK: resp.StatusCode >= 200 && resp.StatusCode < 400, Status: resp.Status, LatencyMS: time.Since(started).Milliseconds()}
}

func runNomad(ctx context.Context, args ...string) (string, error) {
	token := firstExistingToken()
	if token == "" {
		return "", errors.New("Nomad ACL token is missing")
	}
	return runWithEnv(ctx, []string{
		"NOMAD_ADDR=https://10.44.0.1:4646",
		"NOMAD_CACERT=/etc/nomad.d/tls/nomad-agent-ca.pem",
		"NOMAD_TOKEN=" + token,
	}, "nomad", args...)
}

func firstExistingToken() string {
	for _, path := range []string{"/var/lib/poolctl/nomad-acl/bootstrap.token", "/etc/nomad.d/acl/bootstrap.token", "/etc/nomad.d/bootstrap.token"} {
		data, err := os.ReadFile(path)
		if err == nil && strings.TrimSpace(string(data)) != "" {
			return strings.Fields(string(data))[0]
		}
	}
	return ""
}

func mustRun(ctx context.Context, name string, args ...string) string {
	out, _ := run(ctx, name, args...)
	return out
}

func run(ctx context.Context, name string, args ...string) (string, error) {
	return runWithEnv(ctx, nil, name, args...)
}

func runWithEnv(ctx context.Context, env []string, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), env...)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return out.String(), errors.New("command timed out")
	}
	return out.String(), err
}

func firstLine(s string) string {
	fields := strings.Split(strings.TrimSpace(s), "\n")
	if len(fields) == 0 || fields[0] == "" {
		return "unknown"
	}
	return fields[0]
}

func writeJSON(w http.ResponseWriter, status int, body response) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func withHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin == "https://control.sankalpjha.dev" || origin == "https://myprod-control.vercel.app" || (os.Getenv("POOLCTL_LOCAL_DASHBOARD") == "true" && (origin == "http://localhost:3000" || origin == "http://127.0.0.1:3000")) {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
		}
		w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		next.ServeHTTP(w, r)
	})
}

func isLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return host == "localhost" || (ip != nil && ip.IsLoopback())
}
