package pool

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDeployTokenLifecycleStoresOnlyDigests(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".poolctl")
	store := NewStore(dir)
	if _, err := store.Init(); err != nil {
		t.Fatal(err)
	}
	if err := store.InitializeDeployTokens(nil); err != nil {
		t.Fatal(err)
	}
	plaintext, metadata, err := store.MintDeployToken("sample-api", "GitHub Actions")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(plaintext, "poolctl_v1.") || metadata.Label != "GitHub Actions" {
		t.Fatalf("plaintext=%q metadata=%#v", plaintext, metadata)
	}
	raw, err := os.ReadFile(filepath.Join(dir, deployTokensFilename))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), plaintext) {
		t.Fatal("deploy token store persisted plaintext")
	}
	info, err := os.Stat(filepath.Join(dir, deployTokensFilename))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("deploy token store mode = %o", info.Mode().Perm())
	}
	authorized, err := store.AuthorizeDeployToken("sample-api", plaintext)
	if err != nil || !authorized {
		t.Fatalf("authorized=%t err=%v", authorized, err)
	}
	tokens, err := store.ListDeployTokens("sample-api")
	if err != nil {
		t.Fatal(err)
	}
	if len(tokens) != 1 || tokens[0].LastUsedAt == nil {
		t.Fatalf("tokens = %#v", tokens)
	}
	if err := store.RevokeDeployToken("sample-api", metadata.ID); err != nil {
		t.Fatal(err)
	}
	authorized, err = store.AuthorizeDeployToken("sample-api", plaintext)
	if err != nil || authorized {
		t.Fatalf("revoked token authorized=%t err=%v", authorized, err)
	}
}

func TestLegacyDeployTokensImportOnlyOnce(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".poolctl")
	store := NewStore(dir)
	if _, err := store.Init(); err != nil {
		t.Fatal(err)
	}
	first := strings.Repeat("a", 32)
	second := strings.Repeat("b", 32)
	if err := store.InitializeDeployTokens([]LegacyDeployToken{{App: "sample-api", Label: "legacy", Token: first}}); err != nil {
		t.Fatal(err)
	}
	if err := store.InitializeDeployTokens([]LegacyDeployToken{{App: "sample-api", Label: "must not reimport", Token: second}}); err != nil {
		t.Fatal(err)
	}
	if ok, err := store.AuthorizeDeployToken("sample-api", first); err != nil || !ok {
		t.Fatalf("first legacy token authorized=%t err=%v", ok, err)
	}
	if ok, err := store.AuthorizeDeployToken("sample-api", second); err != nil || ok {
		t.Fatalf("second legacy token authorized=%t err=%v", ok, err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, deployTokensFilename))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), first) || strings.Contains(string(raw), second) {
		t.Fatal("legacy plaintext persisted in deploy token store")
	}
}

func TestDeleteAppRemovesTokensWithoutSkippingFutureLegacyImport(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".poolctl")
	store := NewStore(dir)
	if _, err := store.Init(); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteApp("sample-api"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, deployTokensFilename)); !os.IsNotExist(err) {
		t.Fatalf("delete without token store created migration marker: %v", err)
	}

	store = NewStore(filepath.Join(t.TempDir(), ".poolctl"))
	if _, err := store.Init(); err != nil {
		t.Fatal(err)
	}
	if err := store.InitializeDeployTokens(nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.MintDeployToken("sample-api", "CI"); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteApp("sample-api"); err != nil {
		t.Fatal(err)
	}
	tokens, err := store.ListDeployTokens("sample-api")
	if err != nil {
		t.Fatal(err)
	}
	if len(tokens) != 0 {
		t.Fatalf("deleted app tokens = %#v", tokens)
	}
}

func TestStoreInitAndLoad(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), ".poolctl"))
	created, err := store.Init()
	if err != nil {
		t.Fatal(err)
	}
	if !created {
		t.Fatal("expected store to be created")
	}

	cfg, state, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Name != "personal-compute-pool" {
		t.Fatalf("unexpected pool name %q", cfg.Name)
	}
	if !cfg.HasNode("oracle-main") {
		t.Fatal("expected oracle-main node")
	}
	if state.Nodes["oracle-main"].Frozen {
		t.Fatal("oracle-main should start unfrozen")
	}
}

func TestStoreAddNodePersistsConfigAndState(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), ".poolctl"))
	if _, err := store.Init(); err != nil {
		t.Fatal(err)
	}

	err := store.AddNode(Node{
		Name:      "do-worker-1",
		Role:      "worker",
		Provider:  "digitalocean",
		CostMode:  "credit_temporary",
		Placement: "burst",
		PublicIP:  "203.0.113.10",
		SSHUser:   "ubuntu",
		SSHKey:    "~/.ssh/keys/digitalocean-worker.key",
		OverlayIP: "10.44.0.2",
		Guard: Guard{
			Enabled:          true,
			MaxDiskPercent:   80,
			MaxMemoryPercent: 85,
			MaxLoad1:         3.5,
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	cfg, state, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.HasNode("do-worker-1") {
		t.Fatal("expected persisted DigitalOcean node")
	}
	if state.Nodes["do-worker-1"].Frozen || state.Nodes["do-worker-1"].Draining {
		t.Fatal("new node should start ready in state")
	}
	if state.Nodes["do-worker-1"].Joined {
		t.Fatal("new node should not be marked joined before bootstrap")
	}
	if len(cfg.Apps) != 1 || cfg.Apps[0].Name != "sample-api" {
		t.Fatal("adding a node should preserve app config")
	}
}

func TestStoreSetNodeJoined(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), ".poolctl"))
	if _, err := store.Init(); err != nil {
		t.Fatal(err)
	}
	if err := store.SetNodeJoined("oracle-main", true); err != nil {
		t.Fatal(err)
	}
	_, state, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if !state.Nodes["oracle-main"].Joined {
		t.Fatal("expected joined marker to persist")
	}
}

func TestStoreAddNodeRejectsDuplicateOverlay(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), ".poolctl"))
	if _, err := store.Init(); err != nil {
		t.Fatal(err)
	}
	err := store.AddNode(Node{
		Name:      "bad-worker",
		PublicIP:  "203.0.113.10",
		SSHUser:   "ubuntu",
		SSHKey:    "~/.ssh/keys/digitalocean-worker.key",
		OverlayIP: "10.44.0.1",
	})
	if err == nil {
		t.Fatal("expected duplicate overlay IP to fail")
	}
}

func TestStateTransitions(t *testing.T) {
	state := State{}
	state.SetFrozen("oracle-main", true)
	if !state.Nodes["oracle-main"].Frozen {
		t.Fatal("expected frozen node")
	}
	state.SetDraining("oracle-main", true)
	if !state.Nodes["oracle-main"].Draining || !state.Nodes["oracle-main"].Frozen {
		t.Fatal("draining node should also be frozen")
	}
	state.SetFrozen("oracle-main", false)
	if state.Nodes["oracle-main"].Frozen {
		t.Fatal("expected unfrozen node")
	}
	state.SetApp("sample-api", "oracle-main", "deployed")
	state.SetAppDNS("sample-api", "ready", "A record resolves")
	state.SetApp("sample-api", "do-worker-1", "deployed")
	if app := state.Apps["sample-api"]; app.Node != "do-worker-1" || app.Status != "deployed" || app.DNSStatus != "ready" {
		t.Fatalf("deployment update must preserve DNS state: %#v", app)
	}
	state.SetJoined("oracle-main", true)
	if !state.Nodes["oracle-main"].Joined {
		t.Fatal("expected joined node")
	}
	state.SetReserved("oracle-main", "project-alpha")
	if state.Nodes["oracle-main"].ReservedFor != "project-alpha" || !state.Nodes["oracle-main"].Frozen {
		t.Fatal("expected reservation to persist ownership and freeze the node")
	}
	state.SetReserved("oracle-main", "")
	if state.Nodes["oracle-main"].ReservedFor != "" || !state.Nodes["oracle-main"].Frozen {
		t.Fatal("releasing ownership should leave the node frozen")
	}
}

func TestReservationRoundTrip(t *testing.T) {
	state := State{Nodes: map[string]NodeState{
		"worker-1": {Frozen: true, Joined: true, ReservedFor: "project-alpha"},
	}}
	roundTrip := parseState(formatState(state))
	got := roundTrip.Nodes["worker-1"]
	if !got.Frozen || !got.Joined || got.ReservedFor != "project-alpha" {
		t.Fatalf("reservation round trip = %#v", got)
	}
}

func TestAppDNSStateRoundTrip(t *testing.T) {
	state := State{Apps: map[string]AppState{
		"example-api": {Node: "worker-1", Status: "configured", DNSStatus: "pending", DNSMessage: "public propagation pending"},
	}}
	got := parseState(formatState(state)).Apps["example-api"]
	if got.DNSStatus != "pending" || got.DNSMessage != "public propagation pending" {
		t.Fatalf("DNS state round trip = %#v", got)
	}
}

func TestNormalizeRemoteHome(t *testing.T) {
	cases := map[string]string{
		"~":                  ".",
		"~/poolctl-jobs":     "poolctl-jobs",
		"$HOME":              ".",
		"$HOME/poolctl-jobs": "poolctl-jobs",
		"/opt/poolctl-jobs":  "/opt/poolctl-jobs",
	}

	for input, want := range cases {
		if got := normalizeRemoteHome(input); got != want {
			t.Fatalf("normalizeRemoteHome(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestRenderControlPlaneRequiresConnectionFields(t *testing.T) {
	_, err := RenderControlPlane(Config{
		Nodes: []Node{{
			Name:      "oracle-main",
			Role:      "control-plane",
			OverlayIP: "10.44.0.1",
		}},
	})
	if err == nil {
		t.Fatal("expected missing connection fields to fail")
	}
}

func TestRenderControlPlane(t *testing.T) {
	files, err := RenderControlPlane(Config{
		Nodes: []Node{{
			Name:      "oracle-main",
			Role:      "control-plane",
			PublicIP:  "140.245.5.201",
			SSHUser:   "ubuntu",
			SSHKey:    "~/.ssh/keys/openclaw-oracle.key",
			OverlayIP: "10.44.0.1",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 8 {
		t.Fatalf("expected 8 files, got %d", len(files))
	}

	var bootstrap, nomadService, traefikConfig, traefikService string
	for _, file := range files {
		switch file.Path {
		case "bootstrap-control-plane.sh":
			bootstrap = file.Content
		case "systemd/nomad.service":
			nomadService = file.Content
		case "traefik/traefik.yml":
			traefikConfig = file.Content
		case "systemd/traefik.service":
			traefikService = file.Content
		}
	}
	if strings.Contains(nomadService, "User=nomad") || strings.Contains(nomadService, "Group=nomad") {
		t.Fatal("nomad service should run with client privileges for Docker/cgroups")
	}
	if !strings.Contains(bootstrap, `POOLCTL_READY_MARKER="$POOLCTL_STATE_DIR/control-plane.ready"`) {
		t.Fatal("bootstrap should mark completed control planes")
	}
	if !strings.Contains(bootstrap, `NOMAD_ACL_DIR="$POOLCTL_STATE_DIR/nomad-acl"`) {
		t.Fatal("bootstrap should keep ACL tokens outside Nomad's config file scan path")
	}
	if !strings.Contains(bootstrap, "migrate_nomad_acl_files") {
		t.Fatal("bootstrap should migrate older ACL token files")
	}
	if !strings.Contains(bootstrap, `"$NOMAD_ADDR/v1/status/leader" 2>/dev/null || true`) {
		t.Fatal("nomad readiness HTTP fallback should tolerate connection-refused during startup")
	}
	if !strings.Contains(bootstrap, "run_nomad_acl_bootstrap") || !strings.Contains(bootstrap, "/opt/nomad/acl-bootstrap-reset") {
		t.Fatal("bootstrap should recover when Nomad ACL is already bootstrapped but the local token is missing")
	}
	if !strings.Contains(bootstrap, "archive_nomad_server_state_for_bootstrap") || !strings.Contains(bootstrap, "server.bootstrap-recovery") {
		t.Fatal("bootstrap should archive interrupted pre-ready Nomad server state as a last resort")
	}
	if !strings.Contains(bootstrap, "read_nomad_token()") || strings.Contains(bootstrap, "return 1\n}\n\nparse_nomad_secret_id") {
		t.Fatal("optional token reader should not fail when no token exists")
	}
	if !strings.Contains(bootstrap, `if $SUDO test -s "$file"; then`) ||
		!strings.Contains(bootstrap, `if $SUDO test -f "$POOLCTL_READY_MARKER"; then`) {
		t.Fatal("bootstrap must check protected token files and the ready marker with elevated privileges")
	}
	if !strings.Contains(bootstrap, "empty-token.") || !strings.Contains(bootstrap, "invalid-token.") {
		t.Fatal("bootstrap should archive empty or invalid Nomad token files")
	}
	if !strings.Contains(bootstrap, "nomad_token_can_read_services") {
		t.Fatal("bootstrap should verify existing Nomad tokens before reusing them")
	}
	if !strings.Contains(bootstrap, `acl token create -type=client`) || !strings.Contains(bootstrap, `capabilities = ["read-job"]`) || strings.Contains(bootstrap, `NOMAD_TRAEFIK_TOKEN="$existing_token"`) {
		t.Fatal("bootstrap should pass the verified Nomad token directly into Traefik rendering")
	}
	if !strings.Contains(bootstrap, `sed -n 's/.*"SecretID"`) {
		t.Fatal("bootstrap should parse SecretID from one-line Nomad JSON")
	}
	if !strings.Contains(bootstrap, "systemctl stop traefik") {
		t.Fatal("bootstrap should stop stale Traefik before rotating Nomad TLS or tokens")
	}
	if !strings.Contains(bootstrap, "bootstrap failed near line") {
		t.Fatal("bootstrap should report failing shell line for remote diagnostics")
	}
	if !strings.Contains(bootstrap, "ensure_host_ingress_firewall") || !strings.Contains(bootstrap, "poolctl-ingress-http") || !strings.Contains(bootstrap, "poolctl-ingress-https") {
		t.Fatal("bootstrap should open Oracle host iptables ingress before provider traffic reaches UFW")
	}
	if !strings.Contains(bootstrap, "validate_nomad_token") || !strings.Contains(bootstrap, `"$NOMAD_ADDR/v1/services"`) {
		t.Fatal("bootstrap should validate the Nomad token before starting Traefik")
	}
	if !strings.Contains(bootstrap, "render_traefik_config") || !strings.Contains(bootstrap, "/etc/traefik/traefik.yml.template") {
		t.Fatal("bootstrap should render Traefik config with the verified Nomad token")
	}
	if !strings.Contains(bootstrap, "/var/lib/traefik/acme.json") || !strings.Contains(bootstrap, "certificatesResolvers:") {
		t.Fatal("bootstrap should configure Traefik ACME storage and resolver")
	}
	if !strings.Contains(traefikConfig, "token: \"__NOMAD_TOKEN__\"") {
		t.Fatal("traefik config should use a systemd-safe token placeholder")
	}
	if !strings.Contains(traefikConfig, "letsencrypt:") || !strings.Contains(traefikConfig, "httpChallenge:") {
		t.Fatal("traefik config should include the Let's Encrypt HTTP challenge resolver")
	}
	if strings.Contains(traefikService, "EnvironmentFile=") || strings.Contains(traefikService, "ExecStartPre=") {
		t.Fatal("traefik service should read the rendered config directly")
	}
	if !strings.Contains(traefikService, "--configFile=/etc/traefik/traefik.yml") {
		t.Fatal("traefik service should use the rendered config file")
	}
}

func TestRenderAppJob(t *testing.T) {
	file, err := RenderAppJob(Config{
		Nodes: []Node{{Name: "oracle-main", OverlayIP: "10.44.0.1"}},
		Apps: []App{{
			Name:       "sample-api",
			Image:      "ghcr.io/example/sample-api:latest",
			Domain:     "api.example.com",
			Port:       3000,
			CPU:        900,
			MemoryMB:   1024,
			HealthPath: "/healthz",
			PreferNode: "oracle-main",
			SecretEnv:  true,
		}},
	}, "sample-api")
	if err != nil {
		t.Fatal(err)
	}
	if file.Path != "nomad/jobs/sample-api.nomad.hcl" {
		t.Fatalf("unexpected path %q", file.Path)
	}
	if !strings.Contains(file.Content, "provider = \"nomad\"") {
		t.Fatal("expected nomad service provider")
	}
	if !strings.Contains(file.Content, `host_network = "wireguard"`) {
		t.Fatal("expected app port to bind on the WireGuard host network")
	}
	if !strings.Contains(file.Content, "tls.certresolver=letsencrypt") {
		t.Fatal("expected HTTPS router to use the Let's Encrypt resolver")
	}
	if !strings.Contains(file.Content, `path     = "/healthz"`) {
		t.Fatal("expected configured health path")
	}
	if !strings.Contains(file.Content, "cpu    = 900") || !strings.Contains(file.Content, "memory = 1024") {
		t.Fatal("expected configured resource reservations")
	}
	if !strings.Contains(file.Content, `"/etc/poolctl/apps/sample-api.env:/run/secrets/cutable.env:ro"`) {
		t.Fatal("expected app-specific runtime environment mount")
	}
}

func TestAddAppPersistsValidatedConfiguration(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), ".poolctl"))
	if _, err := store.Init(); err != nil {
		t.Fatal(err)
	}
	app := App{
		Name: "example-api", Image: "ghcr.io/example/api:abc123", Domain: "example-api.example.com",
		Port: 8080, PreferNode: "oracle-main", CPU: 750, MemoryMB: 768, HealthPath: "/healthz", ManageDNS: true, SecretEnv: true,
		Env: map[string]string{"RESUMEKIT_REPO_BRANCH": "staging", "PUBLIC_URL": "https://example.com/api"},
	}
	if err := store.AddApp(app); err != nil {
		t.Fatal(err)
	}
	cfg, state, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	got, ok := cfg.FindApp("example-api")
	if !ok {
		t.Fatal("registered app was not persisted")
	}
	if got.CPU != 750 || got.MemoryMB != 768 || got.HealthPath != "/healthz" || !got.ManageDNS || !got.SecretEnv {
		t.Fatalf("persisted app = %#v", got)
	}
	if got.Env["RESUMEKIT_REPO_BRANCH"] != "staging" || got.Env["PUBLIC_URL"] != "https://example.com/api" {
		t.Fatalf("persisted environment = %#v", got.Env)
	}
	file, err := RenderAppJob(cfg, app.Name)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(file.Content, `RESUMEKIT_REPO_BRANCH = "staging"`) || !strings.Contains(file.Content, `PUBLIC_URL = "https://example.com/api"`) {
		t.Fatalf("rendered job is missing environment:\n%s", file.Content)
	}
	if live := state.Apps["example-api"]; live.Status != "configured" || live.Node != "oracle-main" || live.DNSStatus != "pending" {
		t.Fatalf("app state = %#v", live)
	}
}

func TestUpdateAppAllowsCorrectionsAndRejectsSecretShapedEnvironment(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), ".poolctl"))
	if _, err := store.Init(); err != nil {
		t.Fatal(err)
	}
	app := App{Name: "example-api", Image: "ghcr.io/example/api:one", Domain: "wrong.example.com", Port: 8080, PreferNode: "oracle-main", HealthPath: "/health"}
	if err := store.AddApp(app); err != nil {
		t.Fatal(err)
	}
	app.Domain = "correct.example.com"
	app.Env = map[string]string{"REPO_BRANCH": "feature/test"}
	if err := store.UpdateApp(app.Name, app); err != nil {
		t.Fatal(err)
	}
	cfg, state, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	got, _ := cfg.FindApp(app.Name)
	if got.Domain != app.Domain || got.Env["REPO_BRANCH"] != "feature/test" || state.Apps[app.Name].Status != "configured" {
		t.Fatalf("updated app = %#v state = %#v", got, state.Apps[app.Name])
	}
	app.Env = map[string]string{"GITHUB_TOKEN": "not-allowed"}
	if err := store.UpdateApp(app.Name, app); err == nil || !strings.Contains(err.Error(), "secret-bearing") {
		t.Fatalf("secret-shaped environment error = %v", err)
	}
}

func TestAddAppRejectsUnsafeAndDuplicateConfiguration(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), ".poolctl"))
	if _, err := store.Init(); err != nil {
		t.Fatal(err)
	}
	base := App{Name: "bad-api", Image: "image;touch/tmp/x", Domain: "bad.example.com", Port: 8080, PreferNode: "oracle-main"}
	if err := store.AddApp(base); err == nil || !strings.Contains(err.Error(), "image") {
		t.Fatalf("unsafe image error = %v", err)
	}
	base.Image = "ghcr.io/example/api:1"
	base.Domain = "https://bad.example.com/path"
	if err := store.AddApp(base); err == nil || !strings.Contains(err.Error(), "domain") {
		t.Fatalf("unsafe domain error = %v", err)
	}
	base.Domain = "bad.example.com"
	base.HealthPath = `/${danger}`
	if err := store.AddApp(base); err == nil || !strings.Contains(err.Error(), "health path") {
		t.Fatalf("unsafe health path error = %v", err)
	}
	base.HealthPath = "/healthz"
	if err := store.AddApp(base); err != nil {
		t.Fatal(err)
	}
	base.Name = "second-api"
	if err := store.AddApp(base); err == nil || !strings.Contains(err.Error(), "already used") {
		t.Fatalf("duplicate domain error = %v", err)
	}
}

func TestRenderWorkerJoin(t *testing.T) {
	files, err := RenderWorkerJoin(
		Node{Name: "oracle-main", PublicIP: "140.245.5.201", OverlayIP: "10.44.0.1"},
		Node{Name: "do-worker-1", PublicIP: "188.166.182.174", OverlayIP: "10.44.0.2"},
		"control-public-key",
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 3 {
		t.Fatalf("expected 3 files, got %d", len(files))
	}
	var bootstrap, client string
	for _, file := range files {
		switch file.Path {
		case "bootstrap-worker.sh":
			bootstrap = file.Content
		case "nomad/client.hcl":
			client = file.Content
		}
	}
	if !strings.Contains(bootstrap, `CONTROL_PUBLIC_IP="140.245.5.201"`) {
		t.Fatal("worker bootstrap should point WireGuard at the control-plane public IP")
	}
	if !strings.Contains(bootstrap, "ListenPort = 51820") {
		t.Fatal("worker WireGuard config should listen on the port Oracle uses for its peer endpoint")
	}
	if strings.Contains(bootstrap, "__NOMAD_AGENT_TOKEN__") || strings.Contains(bootstrap, "nomad/agent.token") {
		t.Fatal("worker bootstrap should not render unsupported Nomad agent token stanzas")
	}
	if !strings.Contains(bootstrap, "wait_for_wireguard") || !strings.Contains(bootstrap, "systemctl restart nomad") {
		t.Fatal("worker bootstrap should verify WireGuard before starting Nomad")
	}
	if !strings.Contains(bootstrap, "port 20000:32000 proto tcp") {
		t.Fatal("worker bootstrap should allow Nomad HTTP ports only on the overlay")
	}
	if !strings.Contains(client, `name       = "do-worker-1"`) {
		t.Fatal("Nomad client should use worker node name")
	}
	if !strings.Contains(client, `servers = ["10.44.0.1:4647"]`) {
		t.Fatal("Nomad client should connect to the control plane over WireGuard")
	}
	if !strings.Contains(client, `host_network "wireguard"`) || !strings.Contains(client, `interface = "wg0"`) {
		t.Fatal("Nomad client should register the WireGuard host network")
	}
	if strings.Contains(client, "tokens") || strings.Contains(client, "__NOMAD_AGENT_TOKEN__") {
		t.Fatal("Nomad client should avoid unsupported ACL token config")
	}
	if !strings.Contains(client, `cert_file              = "/etc/nomad.d/tls/global-client-nomad.pem"`) {
		t.Fatal("Nomad client should use client TLS material")
	}
}

func TestRenderNomadServerIncludesDockerRegistryAuth(t *testing.T) {
	server := renderNomadServer(Node{Name: "oracle-main", OverlayIP: "10.44.0.1"})
	if !strings.Contains(server, `config = "/etc/nomad-docker/config.json"`) {
		t.Fatalf("Nomad server missing Docker registry auth config:\n%s", server)
	}
	if !strings.Contains(server, "volumes {\n      enabled = true\n    }") {
		t.Fatalf("Nomad server must enable the scoped managed-app secret mount:\n%s", server)
	}
}

func TestExtractWireGuardKeyIgnoresCommandOutput(t *testing.T) {
	raw := `Hit:1 http://mirrors.digitalocean.com/ubuntu noble InRelease
Reading package lists...
reBAzXk6qSuwYy8Mtle4htQEHDN0kDoRydTcCg0jU0A=
`
	got := extractWireGuardKey(raw)
	if got != "reBAzXk6qSuwYy8Mtle4htQEHDN0kDoRydTcCg0jU0A=" {
		t.Fatalf("extractWireGuardKey = %q", got)
	}
}

func TestStoreStaleWritesPreserveReservations(t *testing.T) {
	dir := t.TempDir()
	operator, agent := NewStore(dir), NewStore(dir)
	if _, err := operator.Init(); err != nil {
		t.Fatal(err)
	}
	_, observed, err := agent.Load()
	if err != nil {
		t.Fatal(err)
	}
	_, edit, err := operator.Load()
	if err != nil {
		t.Fatal(err)
	}
	edit.SetReserved("oracle-main", "canary")
	if err := operator.SaveState(edit); err != nil {
		t.Fatal(err)
	}
	observed.SetApp("sample-api", "oracle-main", "deployed")
	if err := agent.SaveState(observed); err != nil {
		t.Fatal(err)
	}
	observed.SetJoined("oracle-main", true)
	if err := agent.SaveState(observed); err == nil {
		t.Fatal("stale edit to reserved node succeeded")
	}
	_, latest, err := operator.Load()
	if err != nil || latest.Nodes["oracle-main"].ReservedFor != "canary" || latest.Apps["sample-api"].Status != "deployed" {
		t.Fatalf("unexpected state %#v: %v", latest, err)
	}
}

func TestConcurrentStoreMutations(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir)
	if _, err := s.Init(); err != nil {
		t.Fatal(err)
	}
	const count = 12
	ready := make(chan struct{})
	results := make(chan error, count)
	for i := range count {
		go func() {
			other := NewStore(dir)
			<-ready
			name := fmt.Sprintf("example-%d", i)
			results <- other.AddApp(App{Name: name, Image: "ghcr.io/example/app:v1", Domain: name + ".example.com", Port: 8080, PreferNode: "oracle-main"})
		}()
	}
	close(ready)
	for range count {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	cfg, state, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	for i := range count {
		name := fmt.Sprintf("example-%d", i)
		if _, ok := cfg.FindApp(name); !ok || state.Apps[name].Status != "configured" {
			t.Fatalf("lost app %s", name)
		}
	}
}

func TestRecoverInterruptedPoolTransaction(t *testing.T) {
	s := NewStore(t.TempDir())
	if _, err := s.Init(); err != nil {
		t.Fatal(err)
	}
	cfg, state, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Name = "recovered"
	state.SetReserved("oracle-main", "recovery")
	txn := storeTransaction{formatConfig(cfg), formatState(state)}
	raw, err := json.Marshal(txn)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.replaceFile(transactionFile, raw); err != nil {
		t.Fatal(err)
	}
	if err := s.replaceFile("config.yaml", []byte(txn.Config)); err != nil {
		t.Fatal(err)
	}
	cfg, state, err = s.Load()
	if err != nil || cfg.Name != "recovered" || state.Nodes["oracle-main"].ReservedFor != "recovery" {
		t.Fatal("pair not recovered", err)
	}
	if _, err := os.Stat(filepath.Join(s.dir, transactionFile)); !os.IsNotExist(err) {
		t.Fatal("pending transaction not cleared", err)
	}
}

func TestEditingDeployedAppPreservesPlacement(t *testing.T) {
	s := NewStore(t.TempDir())
	if _, err := s.Init(); err != nil {
		t.Fatal(err)
	}
	cfg, state, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	app, _ := cfg.FindApp("sample-api")
	state.SetApp(app.Name, "actual-worker", "deployed")
	if err := s.SaveState(state); err != nil {
		t.Fatal(err)
	}
	app.HealthPath = "/new:"
	if err := s.UpdateApp(app.Name, app); err != nil {
		t.Fatal(err)
	}
	cfg, state, err = s.Load()
	if err != nil {
		t.Fatal(err)
	}
	edited, _ := cfg.FindApp(app.Name)
	if state.Apps[app.Name].Node != "actual-worker" || state.Apps[app.Name].Status != "deployed" || edited.HealthPath != "/new:" {
		t.Fatal("editing changed deployment status or lost health path")
	}
}

func TestOrdinaryEnvironmentIsValidatedAgainBeforeRendering(t *testing.T) {
	store := NewStore(t.TempDir())
	if _, err := store.Init(); err != nil {
		t.Fatal(err)
	}
	cfg, _, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"build-${name}", "build-$${name}", "%{raw}"} {
		cfg.Apps[0].Env = map[string]string{"ORDINARY": value}
		if _, err := RenderAppJob(cfg, cfg.Apps[0].Name); err == nil {
			t.Errorf("accepted template-shaped value %q", value)
		}
	}
	cfg.Apps[0].Env = map[string]string{"ORDINARY": "price $5 and 10%"}
	if _, err := RenderAppJob(cfg, cfg.Apps[0].Name); err != nil {
		t.Fatal(err)
	}
}
