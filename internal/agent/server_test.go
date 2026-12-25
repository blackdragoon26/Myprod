package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/blackdragoon26/Myprod/internal/pool"
)

func TestRegisterAppEndpointPersistsWithoutDeploying(t *testing.T) {
	store := testStore(t)
	calledNomad := false
	s := &server{store: store, token: "test-token", runNomad: func(context.Context, ...string) (string, error) {
		calledNomad = true
		return "", nil
	}}
	body := `{"Name":"example-api","Image":"ghcr.io/example/api:abc123","Domain":"example.example.com","Port":8080,"PreferNode":"do-worker-1","CPU":700,"MemoryMB":768,"HealthPath":"/healthz"}`
	req := httptest.NewRequest(http.MethodPost, "/__poolctl/api/apps", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer test-token")
	recorder := httptest.NewRecorder()
	s.handleApps(recorder, req)
	if recorder.Code != http.StatusCreated {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if calledNomad {
		t.Fatal("registration must not submit a Nomad job")
	}
	cfg, state, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	app, ok := cfg.FindApp("example-api")
	if !ok || app.PreferNode != "do-worker-1" || app.AllowWorkers {
		t.Fatalf("registered app = %#v", app)
	}
	if state.Apps["example-api"].Status != "configured" {
		t.Fatalf("app state = %#v", state.Apps["example-api"])
	}
	if state.Apps["example-api"].DNSStatus != "manual" {
		t.Fatalf("manual DNS state = %#v", state.Apps["example-api"])
	}
}

func TestStatusResponseAdvertisesManagedAppLifecycleCapability(t *testing.T) {
	raw, err := json.Marshal(response{OK: true, Capabilities: agentCapabilities{ManagedAppLifecycleV2: true, AppDeployTokensV1: true, ClerkOperatorAuthV1: true}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"managedAppLifecycleV2":true`) || !strings.Contains(string(raw), `"appDeployTokensV1":true`) || !strings.Contains(string(raw), `"clerkOperatorAuthV1":true`) {
		t.Fatalf("status response = %s", raw)
	}
}

func TestP4LensDeployEndpointIsScopedAndPersistsVerifiedDigest(t *testing.T) {
	store := testStore(t)
	app := pool.App{
		Name: p4LensAppName, Image: p4LensImagePrefix + strings.Repeat("a", 64),
		Domain: "p4lens-api.sankalpjha.dev", Port: 8000, PreferNode: "oracle-main",
		CPU: 500, MemoryMB: 512, HealthPath: "/health", ManageDNS: true,
	}
	if err := store.AddApp(app); err != nil {
		t.Fatal(err)
	}
	if err := store.SetAppDNS(app.Name, "ready", "A record resolves"); err != nil {
		t.Fatal(err)
	}
	var calls [][]string
	runner := func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, append([]string(nil), args...))
		if strings.Join(args, " ") == "job status -json p4lens-api" {
			return `[{"Allocations":[{"EvalID":"eval-new","JobID":"p4lens-api","NodeName":"oracle-main","ClientStatus":"running","DesiredStatus":"run","DeploymentStatus":{"Healthy":true}}]}]`, nil
		}
		return "Job registration successful\nEvaluation ID: eval-new\n", nil
	}
	deployToken := strings.Repeat("p", 32)
	if err := store.InitializeDeployTokens([]pool.LegacyDeployToken{{App: p4LensAppName, Token: deployToken}}); err != nil {
		t.Fatal(err)
	}
	s := &server{store: store, runNomad: runner}
	image := p4LensImagePrefix + strings.Repeat("b", 64)
	req := httptest.NewRequest(http.MethodPost, "/__poolctl/api/deploy/p4lens", strings.NewReader(`{"image":"`+image+`"}`))
	req.Header.Set("Authorization", "Bearer "+deployToken)
	recorder := httptest.NewRecorder()
	s.handleP4LensDeploy(recorder, req)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", recorder.Code, recorder.Body.String())
	}
	if !hasCallPrefix(calls, "job run -detach ", "/nomad/jobs/p4lens-api.nomad.hcl") {
		t.Fatalf("deploy calls = %#v", calls)
	}
	cfg, state, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	got, _ := cfg.FindApp(p4LensAppName)
	if got.Image != image || state.Apps[p4LensAppName].Status != "deployed" {
		t.Fatalf("app = %#v state = %#v", got, state.Apps[p4LensAppName])
	}
}

func TestCutableDeployEndpointIsScopedAndPersistsVerifiedDigest(t *testing.T) {
	store := testStore(t)
	app := pool.App{
		Name: cutableAppName, Image: cutableImagePrefix + strings.Repeat("a", 64),
		Domain: "cutable-api.sankalpjha.dev", Port: 8080, PreferNode: "oracle-main",
		CPU: 1000, MemoryMB: 1536, HealthPath: "/health",
	}
	if err := store.AddApp(app); err != nil {
		t.Fatal(err)
	}
	var calls [][]string
	runner := func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, append([]string(nil), args...))
		if strings.Join(args, " ") == "job status -json cutable-api" {
			return `[{"Allocations":[{"EvalID":"eval-cutable","JobID":"cutable-api","NodeName":"oracle-main","ClientStatus":"running","DesiredStatus":"run","DeploymentStatus":{"Healthy":true}}]}]`, nil
		}
		return "Job registration successful\nEvaluation ID: eval-cutable\n", nil
	}
	deployToken := strings.Repeat("c", 32)
	if err := store.InitializeDeployTokens([]pool.LegacyDeployToken{{App: cutableAppName, Token: deployToken}}); err != nil {
		t.Fatal(err)
	}
	s := &server{store: store, runNomad: runner}
	image := cutableImagePrefix + strings.Repeat("b", 64)
	req := httptest.NewRequest(http.MethodPost, "/__poolctl/api/deploy/cutable", strings.NewReader(`{"image":"`+image+`"}`))
	req.Header.Set("Authorization", "Bearer "+deployToken)
	recorder := httptest.NewRecorder()
	s.handleCutableDeploy(recorder, req)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", recorder.Code, recorder.Body.String())
	}
	if !hasCallPrefix(calls, "job run -detach ", "/nomad/jobs/cutable-api.nomad.hcl") {
		t.Fatalf("deploy calls = %#v", calls)
	}
	cfg, state, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	got, _ := cfg.FindApp(cutableAppName)
	if got.Image != image || state.Apps[cutableAppName].Status != "deployed" {
		t.Fatalf("app = %#v state = %#v", got, state.Apps[cutableAppName])
	}
}

func TestGenericImageEndpointUpdatesAnyRegisteredAppAfterHealthyDeploy(t *testing.T) {
	store := testStore(t)
	current := "traefik/whoami@sha256:" + strings.Repeat("a", 64)
	if err := store.SetAppImage("sample-api", current); err != nil {
		t.Fatal(err)
	}
	next := "traefik/whoami@sha256:" + strings.Repeat("b", 64)
	runner := func(_ context.Context, args ...string) (string, error) {
		if strings.Join(args, " ") == "job status -json sample-api" {
			if err := store.SetAppDNS("sample-api", "ready", "verified during deploy"); err != nil {
				return "", err
			}
			return `[{"Allocations":[{"ID":"alloc-new","EvalID":"eval-new","JobID":"sample-api","NodeName":"oracle-main","ClientStatus":"running","DesiredStatus":"run","DeploymentStatus":{"Healthy":true}}]}]`, nil
		}
		return "Job registration successful\nEvaluation ID: eval-new\n", nil
	}
	s := &server{store: store, token: "operator-token", runNomad: runner}
	req := httptest.NewRequest(http.MethodPost, "/__poolctl/api/apps/sample-api/image", strings.NewReader(`{"image":"`+next+`"}`))
	req.Header.Set("Authorization", "Bearer operator-token")
	recorder := httptest.NewRecorder()
	s.handleApp(recorder, req)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", recorder.Code, recorder.Body.String())
	}
	cfg, state, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	app, _ := cfg.FindApp("sample-api")
	if app.Image != next || state.Apps[app.Name].Status != "deployed" || state.Apps[app.Name].DNSMessage != "verified during deploy" {
		t.Fatalf("app = %#v state = %#v", app, state.Apps[app.Name])
	}
	if validImmutableImageUpdate(next, "ghcr.io/other/repo@sha256:"+strings.Repeat("c", 64)) {
		t.Fatal("image updates must not cross repository boundaries")
	}
}

func TestGenericImageEndpointAcceptsOnlyMatchingScopedDeployToken(t *testing.T) {
	token := strings.Repeat("t", 32)
	store := testStore(t)
	if err := store.InitializeDeployTokens([]pool.LegacyDeployToken{{App: "sample-api", Token: token}}); err != nil {
		t.Fatal(err)
	}
	s := &server{store: store, token: "operator-token"}
	for _, test := range []struct {
		path string
		want int
	}{
		{"/__poolctl/api/apps/sample-api/image", http.StatusBadRequest},
		{"/__poolctl/api/apps/other-api/image", http.StatusUnauthorized},
	} {
		req := httptest.NewRequest(http.MethodPost, test.path, strings.NewReader(`not-json`))
		req.Header.Set("Authorization", "Bearer "+token)
		recorder := httptest.NewRecorder()
		s.handleApp(recorder, req)
		if recorder.Code != test.want {
			t.Fatalf("path=%s status=%d body=%s", test.path, recorder.Code, recorder.Body.String())
		}
	}
	if _, err := parseAppDeployTokens(`{"sample-api":"short"}`); err == nil {
		t.Fatal("short scoped deploy token was accepted")
	}
}

func TestDeployTokenLifecycleEndpointMintsOnceListsMetadataAndRevokes(t *testing.T) {
	store := testStore(t)
	if err := store.InitializeDeployTokens(nil); err != nil {
		t.Fatal(err)
	}
	s := &server{store: store, token: "operator-token"}

	mint := httptest.NewRequest(http.MethodPost, "/__poolctl/api/apps/sample-api/deploy-tokens", strings.NewReader(`{"label":"GitHub Actions"}`))
	mint.Header.Set("Authorization", "Bearer operator-token")
	mintRecorder := httptest.NewRecorder()
	s.handleApp(mintRecorder, mint)
	if mintRecorder.Code != http.StatusCreated {
		t.Fatalf("mint status=%d body=%s", mintRecorder.Code, mintRecorder.Body.String())
	}
	var minted response
	if err := json.Unmarshal(mintRecorder.Body.Bytes(), &minted); err != nil {
		t.Fatal(err)
	}
	if minted.IssuedToken == nil || !strings.HasPrefix(minted.IssuedToken.Token, "poolctl_v1.") {
		t.Fatalf("minted response = %#v", minted.IssuedToken)
	}
	plaintext := minted.IssuedToken.Token
	id := minted.IssuedToken.ID

	list := httptest.NewRequest(http.MethodGet, "/__poolctl/api/apps/sample-api/deploy-tokens", nil)
	list.Header.Set("Authorization", "Bearer operator-token")
	listRecorder := httptest.NewRecorder()
	s.handleApp(listRecorder, list)
	if listRecorder.Code != http.StatusOK || strings.Contains(listRecorder.Body.String(), plaintext) || strings.Contains(listRecorder.Body.String(), "digest") {
		t.Fatalf("list status=%d body=%s", listRecorder.Code, listRecorder.Body.String())
	}

	revoke := httptest.NewRequest(http.MethodDelete, "/__poolctl/api/apps/sample-api/deploy-tokens/"+id, nil)
	revoke.Header.Set("Authorization", "Bearer operator-token")
	revokeRecorder := httptest.NewRecorder()
	s.handleApp(revokeRecorder, revoke)
	if revokeRecorder.Code != http.StatusOK {
		t.Fatalf("revoke status=%d body=%s", revokeRecorder.Code, revokeRecorder.Body.String())
	}
	if ok, err := store.AuthorizeDeployToken("sample-api", plaintext); err != nil || ok {
		t.Fatalf("revoked token authorized=%t err=%v", ok, err)
	}
}

func TestScopedDeployTokenCannotManageTokens(t *testing.T) {
	store := testStore(t)
	if err := store.InitializeDeployTokens(nil); err != nil {
		t.Fatal(err)
	}
	plaintext, _, err := store.MintDeployToken("sample-api", "CI")
	if err != nil {
		t.Fatal(err)
	}
	s := &server{store: store, token: "operator-token"}
	req := httptest.NewRequest(http.MethodGet, "/__poolctl/api/apps/sample-api/deploy-tokens", nil)
	req.Header.Set("Authorization", "Bearer "+plaintext)
	recorder := httptest.NewRecorder()
	s.handleApp(recorder, req)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}

func TestDeploymentDiagnosticsIncludeEvaluationAndAllocationStatus(t *testing.T) {
	runner := func(_ context.Context, args ...string) (string, error) {
		switch strings.Join(args, " ") {
		case "eval status eval-bad":
			return "Placement Failures\nResources exhausted", nil
		case "alloc status alloc-bad":
			return "Task Events\nDriver Failure: container exited with code 1", nil
		default:
			return "", fmt.Errorf("unexpected Nomad call: %v", args)
		}
	}
	s := &server{runNomad: runner}
	job := `[{"Allocations":[{"ID":"alloc-bad","EvalID":"eval-bad","JobID":"example-api"}]}]`
	got := s.deploymentDiagnostics(context.Background(), job, "eval-bad")
	if !strings.Contains(got, "Resources exhausted") || !strings.Contains(got, "container exited with code 1") {
		t.Fatalf("diagnostics = %q", got)
	}
}

func TestDeleteAppPurgesDeployedJobBeforeRemovingConfiguration(t *testing.T) {
	store := testStore(t)
	_, state, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	state.SetApp("sample-api", "oracle-main", "deployed")
	if err := store.SaveState(state); err != nil {
		t.Fatal(err)
	}
	var calls []string
	s := &server{store: store, secretRequest: func(_ context.Context, method, path string, body, result any) error {
		calls = append(calls, method+" "+path)
		if method == "GET" && strings.HasPrefix(path, "/v1/vars?") {
			return nil
		}
		if method == "DELETE" {
			return nil
		}
		return errors.New("unexpected request")
	}}
	output, err := s.runAction(context.Background(), "app-delete", "sample-api", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) == 0 || calls[0] != "DELETE /v1/job/sample-api?purge=true" || !strings.Contains(output, "Deleted application") {
		t.Fatalf("calls = %#v output = %q", calls, output)
	}
	cfg, state, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cfg.FindApp("sample-api"); ok {
		t.Fatal("deleted app remains in configuration")
	}
	if _, ok := state.Apps["sample-api"]; ok {
		t.Fatal("deleted app remains in state")
	}
}

func TestP4LensDeploysAreSerializedWithUniqueRenderedImages(t *testing.T) {
	store := testStore(t)
	app := pool.App{
		Name: p4LensAppName, Image: p4LensImagePrefix + strings.Repeat("a", 64),
		Domain: "p4lens-api.sankalpjha.dev", Port: 8000, PreferNode: "oracle-main",
		CPU: 500, MemoryMB: 512, HealthPath: "/health", ManageDNS: true,
	}
	if err := store.AddApp(app); err != nil {
		t.Fatal(err)
	}
	if err := store.SetAppDNS(app.Name, "ready", "A record resolves"); err != nil {
		t.Fatal(err)
	}

	type submission struct {
		path    string
		content string
	}
	submitted := make(chan submission, 2)
	releaseFirst := make(chan struct{})
	activeEval := ""
	submissionCount := 0
	runner := func(_ context.Context, args ...string) (string, error) {
		if len(args) == 4 && strings.Join(args[:3], " ") == "job run -detach" {
			content, err := os.ReadFile(args[3])
			if err != nil {
				return "", err
			}
			submissionCount++
			activeEval = fmt.Sprintf("eval-%d", submissionCount)
			submitted <- submission{path: args[3], content: string(content)}
			if submissionCount == 1 {
				<-releaseFirst
			}
			return "Job registration successful\nEvaluation ID: " + activeEval + "\n", nil
		}
		return `[{"Allocations":[{"EvalID":"` + activeEval + `","JobID":"p4lens-api","NodeName":"oracle-main","ClientStatus":"running","DesiredStatus":"run","DeploymentStatus":{"Healthy":true}}]}]`, nil
	}
	s := &server{store: store, runNomad: runner}
	imageOne := p4LensImagePrefix + strings.Repeat("b", 64)
	imageTwo := p4LensImagePrefix + strings.Repeat("c", 64)
	results := make(chan error, 2)
	go func() {
		_, err := s.deployP4Lens(context.Background(), imageOne)
		results <- err
	}()
	first := <-submitted
	go func() {
		_, err := s.deployP4Lens(context.Background(), imageTwo)
		results <- err
	}()
	select {
	case second := <-submitted:
		t.Fatalf("second deployment submitted before first completed: %s", second.path)
	case <-time.After(100 * time.Millisecond):
	}
	close(releaseFirst)
	if err := <-results; err != nil {
		t.Fatal(err)
	}
	second := <-submitted
	if err := <-results; err != nil {
		t.Fatal(err)
	}
	if first.path == second.path {
		t.Fatalf("deployments reused render path %q", first.path)
	}
	if !strings.Contains(first.content, imageOne) || strings.Contains(first.content, imageTwo) {
		t.Fatalf("first rendered job does not contain only its image")
	}
	if !strings.Contains(second.content, imageTwo) || strings.Contains(second.content, imageOne) {
		t.Fatalf("second rendered job does not contain only its image")
	}
	cfg, _, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	got, _ := cfg.FindApp(p4LensAppName)
	if got.Image != imageTwo {
		t.Fatalf("persisted image = %q, want %q", got.Image, imageTwo)
	}
}

func TestP4LensDeployEndpointRejectsOtherImagesAndTokens(t *testing.T) {
	s := &server{store: testStore(t), token: "deploy-token"}
	for _, test := range []struct {
		token string
		image string
		want  int
	}{
		{"wrong", p4LensImagePrefix + strings.Repeat("a", 64), http.StatusUnauthorized},
		{"deploy-token", "ghcr.io/example/other@sha256:" + strings.Repeat("a", 64), http.StatusBadRequest},
		{"deploy-token", p4LensImagePrefix + strings.Repeat("g", 64), http.StatusBadRequest},
	} {
		req := httptest.NewRequest(http.MethodPost, "/__poolctl/api/deploy/p4lens", strings.NewReader(`{"image":"`+test.image+`"}`))
		req.Header.Set("Authorization", "Bearer "+test.token)
		recorder := httptest.NewRecorder()
		s.handleP4LensDeploy(recorder, req)
		if recorder.Code != test.want {
			t.Fatalf("token=%q image=%q status=%d body=%s", test.token, test.image, recorder.Code, recorder.Body.String())
		}
	}
}

func TestCutableDeployEndpointRejectsOtherImagesAndTokens(t *testing.T) {
	s := &server{store: testStore(t), token: "cutable-deploy-token"}
	for _, test := range []struct {
		token string
		image string
		want  int
	}{
		{"wrong", cutableImagePrefix + strings.Repeat("a", 64), http.StatusUnauthorized},
		{"cutable-deploy-token", "ghcr.io/blackdragoon26/other@sha256:" + strings.Repeat("a", 64), http.StatusBadRequest},
		{"cutable-deploy-token", cutableImagePrefix + strings.Repeat("g", 64), http.StatusBadRequest},
	} {
		req := httptest.NewRequest(http.MethodPost, "/__poolctl/api/deploy/cutable", strings.NewReader(`{"image":"`+test.image+`"}`))
		req.Header.Set("Authorization", "Bearer "+test.token)
		recorder := httptest.NewRecorder()
		s.handleCutableDeploy(recorder, req)
		if recorder.Code != test.want {
			t.Fatalf("token=%q image=%q status=%d body=%s", test.token, test.image, recorder.Code, recorder.Body.String())
		}
	}
}

type fakeDNS struct {
	result dnsResult
	err    error
	calls  []string
}

func (d *fakeDNS) Capability() dnsCapability {
	return dnsCapability{Provider: "netlify", Zone: "sankalpjha.dev", TargetIPv4: "140.245.5.201", Configured: true}
}

func (d *fakeDNS) EnsureA(_ context.Context, hostname string) (dnsResult, error) {
	d.calls = append(d.calls, hostname)
	return d.result, d.err
}

func TestRegisterAppAutomaticallyEnsuresManagedDNS(t *testing.T) {
	store := testStore(t)
	dns := &fakeDNS{result: dnsResult{Status: "ready", Message: "A record resolves to 140.245.5.201"}}
	s := &server{store: store, token: "test-token", dns: dns, runNomad: func(context.Context, ...string) (string, error) {
		t.Fatal("registration must not call Nomad")
		return "", nil
	}}
	body := `{"Name":"splidt-showcase","Image":"ghcr.io/blackdragoon26/splidt-showcase@sha256:8837ec0ef23f9147af600d5652f2ef866fcdf8a7ae10c984af5d0dfc15e53009","Domain":"splidt-api.sankalpjha.dev","Port":8765,"PreferNode":"do-worker-1","CPU":1000,"MemoryMB":2048,"HealthPath":"/api/system/capabilities","ManageDNS":true}`
	req := httptest.NewRequest(http.MethodPost, "/__poolctl/api/apps", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer test-token")
	recorder := httptest.NewRecorder()
	s.handleApps(recorder, req)
	if recorder.Code != http.StatusCreated {
		t.Fatalf("status = %d body = %s", recorder.Code, recorder.Body.String())
	}
	if len(dns.calls) != 1 || dns.calls[0] != "splidt-api.sankalpjha.dev" {
		t.Fatalf("DNS calls = %#v", dns.calls)
	}
	cfg, state, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	app, ok := cfg.FindApp("splidt-showcase")
	if !ok || !app.ManageDNS {
		t.Fatalf("app = %#v", app)
	}
	if got := state.Apps["splidt-showcase"]; got.DNSStatus != "ready" || !strings.Contains(got.DNSMessage, "resolves") {
		t.Fatalf("DNS state = %#v", got)
	}
}

func TestDeployBlocksUntilManagedDNSIsReady(t *testing.T) {
	store := testStore(t)
	app := pool.App{Name: "dns-api", Image: "ghcr.io/example/dns-api:abc", Domain: "dns-api.sankalpjha.dev", Port: 8080, PreferNode: "do-worker-1", CPU: 500, MemoryMB: 512, HealthPath: "/health", ManageDNS: true}
	if err := store.AddApp(app); err != nil {
		t.Fatal(err)
	}
	dns := &fakeDNS{result: dnsResult{Status: "pending", Message: "public DNS propagation is pending"}}
	s := &server{store: store, dns: dns, runNomad: func(context.Context, ...string) (string, error) {
		t.Fatal("Nomad must not run before DNS is ready")
		return "", nil
	}}
	_, err := s.runAction(context.Background(), "app-deploy", "dns-api", "")
	if err == nil || !strings.Contains(err.Error(), "managed DNS is pending") {
		t.Fatalf("deploy error = %v", err)
	}
	_, state, _ := store.Load()
	if state.Apps["dns-api"].DNSStatus != "pending" {
		t.Fatalf("DNS state = %#v", state.Apps["dns-api"])
	}
}

func TestDeployWithReadyManagedDNSPreservesDNSState(t *testing.T) {
	store := testStore(t)
	app := pool.App{Name: "dns-api", Image: "ghcr.io/example/dns-api:abc", Domain: "dns-api.sankalpjha.dev", Port: 8080, PreferNode: "do-worker-1", CPU: 500, MemoryMB: 512, HealthPath: "/health", ManageDNS: true}
	if err := store.AddApp(app); err != nil {
		t.Fatal(err)
	}
	dns := &fakeDNS{result: dnsResult{Status: "ready", Message: "A record resolves to 140.245.5.201"}}
	runner := func(_ context.Context, args ...string) (string, error) {
		if strings.Join(args, " ") == "job status -json dns-api" {
			return `[{"Allocations":[{"ID":"alloc-1","EvalID":"eval-new","JobID":"dns-api","NodeName":"do-worker-1","ClientStatus":"running","DesiredStatus":"run","DeploymentStatus":{"Healthy":true}}]}]`, nil
		}
		return "Job registration successful\nEvaluation ID: eval-new\n", nil
	}
	s := &server{store: store, dns: dns, runNomad: runner}
	if _, err := s.runAction(context.Background(), "app-deploy", "dns-api", ""); err != nil {
		t.Fatal(err)
	}
	_, state, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	got := state.Apps["dns-api"]
	if got.Status != "deployed" || got.Node != "do-worker-1" || got.DNSStatus != "ready" || !strings.Contains(got.DNSMessage, "resolves") {
		t.Fatalf("deployment state = %#v", got)
	}
}

func TestReadNodeResourcesUsesLiveClientStats(t *testing.T) {
	stats := `{
		"CPU":[{"Total":20},{"Total":40}],
		"Memory":{"Available":400,"Total":1000,"Used":600},
		"DiskStats":[{"Mountpoint":"/","Available":700,"Size":1000,"Used":300,"UsedPercent":30}],
		"Uptime":3600
	}`
	runner := func(_ context.Context, args ...string) (string, error) {
		switch strings.Join(args, " ") {
		case "node status -json":
			return nodeListJSON(t), nil
		case "operator api /v1/client/stats?node_id=control-id", "operator api /v1/client/stats?node_id=worker-id":
			return stats, nil
		default:
			return "", nil
		}
	}
	s := &server{runNomad: runner}
	resources := s.readNodeResources(context.Background())
	if len(resources) != 2 {
		t.Fatalf("resources = %#v", resources)
	}
	if got := resources[0]; got.CPUUsedPercent != 30 || got.MemoryUsedPercent != 60 || got.DiskUsedPercent != 30 || got.UptimeSeconds != 3600 {
		t.Fatalf("resource sample = %#v", got)
	}
}

func TestLoopback(t *testing.T) {
	if !isLoopback("127.0.0.1:8790") {
		t.Fatal("expected localhost agent bind to be loopback")
	}
	if isLoopback("0.0.0.0:8790") {
		t.Fatal("public agent bind must not be treated as loopback")
	}
}

func TestFirstLine(t *testing.T) {
	if got := firstLine("active\ninactive\n"); got != "active" {
		t.Fatalf("firstLine = %q, want active", got)
	}
	if got := firstLine(""); got != "unknown" {
		t.Fatalf("empty firstLine = %q, want unknown", got)
	}
}

func TestReserveReleaseAndUnfreezeNode(t *testing.T) {
	store := testStore(t)
	var calls [][]string
	runner := func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, append([]string(nil), args...))
		if strings.Join(args, " ") == "node status -json" {
			return nodeListJSON(t), nil
		}
		if strings.Join(args, " ") == "operator api /v1/node/worker-id/allocations" {
			return `[]`, nil
		}
		return "Nomad accepted command.\n", nil
	}
	s := &server{store: store, runNomad: runner}

	out, err := s.runAction(context.Background(), "node-reserve", "do-worker-1", "project-alpha")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Reserved do-worker-1 exclusively for project project-alpha") {
		t.Fatalf("unexpected reserve output %q", out)
	}
	_, state, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if got := state.Nodes["do-worker-1"]; got.ReservedFor != "project-alpha" || !got.Frozen {
		t.Fatalf("reservation state = %#v", got)
	}
	if !hasCall(calls, "node eligibility -disable worker-id") {
		t.Fatalf("reserve did not disable Nomad eligibility: %#v", calls)
	}
	if _, err := s.runAction(context.Background(), "node-drain", "do-worker-1", ""); err == nil || !strings.Contains(err.Error(), "release the reservation") {
		t.Fatalf("reserved node drain error = %v", err)
	}

	if _, err := s.runAction(context.Background(), "node-unfreeze", "do-worker-1", ""); err == nil || !strings.Contains(err.Error(), "release the reservation") {
		t.Fatalf("reserved node unfreeze error = %v", err)
	}
	if _, err := s.runAction(context.Background(), "node-release", "do-worker-1", ""); err != nil {
		t.Fatal(err)
	}
	_, state, _ = store.Load()
	if got := state.Nodes["do-worker-1"]; got.ReservedFor != "" || !got.Frozen {
		t.Fatalf("released node should remain frozen: %#v", got)
	}
	if _, err := s.runAction(context.Background(), "node-unfreeze", "do-worker-1", ""); err != nil {
		t.Fatal(err)
	}
	if !hasCall(calls, "node eligibility -enable worker-id") {
		t.Fatalf("unfreeze did not enable Nomad eligibility: %#v", calls)
	}
}

func TestReserveRejectsActiveAllocations(t *testing.T) {
	store := testStore(t)
	var eligibilityChanged bool
	runner := func(_ context.Context, args ...string) (string, error) {
		switch strings.Join(args, " ") {
		case "node status -json":
			return nodeListJSON(t), nil
		case "node status -json worker-id":
			// Real Nomad has no Allocations field here.
			return `{"ID":"worker-id","Name":"do-worker-1"}`, nil
		case "operator api /v1/node/worker-id/allocations":
			return `[{"ID":"alloc-12345678","JobID":"busy-api","ClientStatus":"running","DesiredStatus":"run"}]`, nil
		default:
			eligibilityChanged = true
			return "", nil
		}
	}
	s := &server{store: store, runNomad: runner}
	_, err := s.runAction(context.Background(), "node-reserve", "do-worker-1", "project-alpha")
	if err == nil || !strings.Contains(err.Error(), "active allocations") {
		t.Fatalf("reserve error = %v", err)
	}
	if eligibilityChanged {
		t.Fatal("reservation must not change eligibility while allocations are active")
	}
}

func TestFreezeAndDrainUseNomad(t *testing.T) {
	store := testStore(t)
	var calls [][]string
	runner := func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, append([]string(nil), args...))
		if strings.Join(args, " ") == "node status -json" {
			return nodeListJSON(t), nil
		}
		return "ok\n", nil
	}
	s := &server{store: store, runNomad: runner}
	if _, err := s.runAction(context.Background(), "node-freeze", "do-worker-1", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.runAction(context.Background(), "node-drain", "do-worker-1", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.runAction(context.Background(), "node-cancel-drain", "do-worker-1", ""); err != nil {
		t.Fatal(err)
	}
	if !hasCall(calls, "node eligibility -disable worker-id") {
		t.Fatal("freeze did not call Nomad eligibility")
	}
	if !hasCall(calls, "node drain -enable -detach -yes -m poolctl web drain worker-id") {
		t.Fatal("drain did not call Nomad drain")
	}
	if !hasCall(calls, "node drain -disable -keep-ineligible -yes -m poolctl web drain cancelled worker-id") {
		t.Fatal("cancel drain did not call Nomad drain")
	}
}

func TestDeployRefusesFrozenTarget(t *testing.T) {
	store := testStore(t)
	_, state, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	state.SetFrozen("oracle-main", true)
	if err := store.SaveState(state); err != nil {
		t.Fatal(err)
	}
	s := &server{store: store, runNomad: func(context.Context, ...string) (string, error) {
		t.Fatal("Nomad must not be called for a frozen target")
		return "", nil
	}}
	_, err = s.runAction(context.Background(), "app-deploy", "sample-api", "")
	if err == nil || !strings.Contains(err.Error(), "target node oracle-main is unavailable") {
		t.Fatalf("deploy error = %v", err)
	}
}

func TestDeployVerifiesHealthyAllocationBeforeSavingState(t *testing.T) {
	store := testStore(t)
	var calls [][]string
	runner := func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, append([]string(nil), args...))
		if strings.Join(args, " ") == "job status -json sample-api" {
			return `[{"Allocations":[{
				"ID":"alloc-1","EvalID":"eval-new","JobID":"sample-api","NodeName":"oracle-main",
				"ClientStatus":"running","DesiredStatus":"run",
				"DeploymentStatus":{"Healthy":true}
			}]}]`, nil
		}
		return "Job registration successful\nEvaluation ID: eval-new\n", nil
	}
	s := &server{store: store, runNomad: runner}
	out, err := s.runAction(context.Background(), "app-deploy", "sample-api", "")
	if err != nil {
		t.Fatal(err)
	}
	if !hasCall(calls, "job status -json sample-api") {
		t.Fatalf("deploy did not verify JSON job status: %#v", calls)
	}
	if !hasCallPrefix(calls, "job run -detach ", "/nomad/jobs/sample-api.nomad.hcl") {
		t.Fatalf("deploy did not submit the job detached: %#v", calls)
	}
	if !strings.Contains(out, "Verified Nomad job status") {
		t.Fatalf("unexpected deploy output %q", out)
	}
	_, state, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if got := state.Apps["sample-api"]; got.Status != "deployed" || got.Node != "oracle-main" {
		t.Fatalf("deployment state = %#v", got)
	}
}

func TestDeploymentVerifiedRejectsWrongNode(t *testing.T) {
	raw := []byte(`[{"Allocations":[{
		"EvalID":"eval-new","JobID":"sample-api","NodeName":"do-worker-1",
		"ClientStatus":"running","DesiredStatus":"run",
		"DeploymentStatus":{"Healthy":true}
	}]}]`)
	ok, reason, err := deploymentVerified(raw, "sample-api", "oracle-main", "eval-new")
	if err != nil {
		t.Fatal(err)
	}
	if ok || !strings.Contains(reason, "none are healthy and running on oracle-main") {
		t.Fatalf("verified=%t reason=%q", ok, reason)
	}
}

func TestDeploymentVerifiedIgnoresHealthyAllocationFromOldEvaluation(t *testing.T) {
	raw := []byte(`[{"Allocations":[
		{"EvalID":"eval-old","JobID":"sample-api","NodeName":"oracle-main","ClientStatus":"running","DesiredStatus":"run","DeploymentStatus":{"Healthy":true}},
		{"EvalID":"eval-new","JobID":"sample-api","NodeName":"oracle-main","ClientStatus":"pending","DesiredStatus":"run","DeploymentStatus":{"Healthy":false}}
	]}]`)
	ok, reason, err := deploymentVerified(raw, "sample-api", "oracle-main", "eval-new")
	if err != nil {
		t.Fatal(err)
	}
	if ok || !strings.Contains(reason, "none are healthy") {
		t.Fatalf("verified=%t reason=%q", ok, reason)
	}
}

func TestValidProjectID(t *testing.T) {
	for _, valid := range []string{"splidt", "project-alpha", "team_2"} {
		if !validProjectID(valid) {
			t.Fatalf("expected %q to be valid", valid)
		}
	}
	for _, invalid := range []string{"", "two projects", "../escape", "project/one"} {
		if validProjectID(invalid) {
			t.Fatalf("expected %q to be invalid", invalid)
		}
	}
}

func TestCORSAllowsDashboardAppEdits(t *testing.T) {
	handler := withHeaders(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	req := httptest.NewRequest(http.MethodOptions, "/__poolctl/api/apps/resume-builder", nil)
	req.Header.Set("Origin", "https://myprod-control.vercel.app")
	req.Header.Set("Access-Control-Request-Method", http.MethodPut)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)

	if got := recorder.Header().Get("Access-Control-Allow-Origin"); got != "https://myprod-control.vercel.app" {
		t.Fatalf("allow origin = %q", got)
	}
	if got := recorder.Header().Get("Access-Control-Allow-Methods"); !strings.Contains(got, http.MethodPut) || !strings.Contains(got, http.MethodDelete) {
		t.Fatalf("allow methods = %q", got)
	}
}

func testStore(t *testing.T) pool.Store {
	t.Helper()
	store := pool.NewStore(filepath.Join(t.TempDir(), ".poolctl"))
	if _, err := store.Init(); err != nil {
		t.Fatal(err)
	}
	if err := store.AddNode(pool.Node{
		Name: "do-worker-1", Role: "worker", Provider: "digitalocean",
		PublicIP: "203.0.113.10", SSHUser: "ubuntu", SSHKey: "worker.key", OverlayIP: "10.44.0.2",
	}); err != nil {
		t.Fatal(err)
	}
	return store
}

func nodeListJSON(t *testing.T) string {
	t.Helper()
	raw, err := json.Marshal([]nomadNode{
		{ID: "control-id", Name: "oracle-main", Status: "ready", SchedulingEligibility: "eligible"},
		{ID: "worker-id", Name: "do-worker-1", Status: "ready", SchedulingEligibility: "eligible"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func hasCall(calls [][]string, want string) bool {
	for _, call := range calls {
		if strings.Join(call, " ") == want {
			return true
		}
	}
	return false
}

func hasCallPrefix(calls [][]string, prefix, suffix string) bool {
	for _, call := range calls {
		joined := strings.Join(call, " ")
		if strings.HasPrefix(joined, prefix) && strings.HasSuffix(joined, suffix) {
			return true
		}
	}
	return false
}
