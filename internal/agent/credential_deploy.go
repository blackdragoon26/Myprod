package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/blackdragoon26/Myprod/internal/pool"
)

func withCredentialVersion(cfg pool.Config, name string, v *credentialVersion) (pool.Config, error) {
	if v == nil {
		return cfg, nil
	}
	cfg.Apps = append([]pool.App(nil), cfg.Apps...)
	for i := range cfg.Apps {
		app := &cfg.Apps[i]
		if app.Name != name {
			continue
		}
		if v.ReplacesLegacy {
			app.SecretEnv = false
		}
		if len(v.Keys) > 0 && app.SecretEnv {
			return cfg, errors.New("Managed secrets conflict with the legacy secret file mount")
		}
		for _, key := range v.Keys {
			if _, exists := app.Env[key]; exists {
				return cfg, errors.New("Managed secrets conflict with ordinary environment variables")
			}
		}
		if v.Registry != "" && imageRegistry(app.Image) != v.Host {
			return cfg, errors.New("Image registry does not match the applied registry connection")
		}
		app.Credentials = &pool.RuntimeCredentials{Version: v.ID, Keys: v.Keys, RegistryHost: v.Host}
	}
	return cfg, nil
}
func imageRegistry(image string) string {
	for i, c := range image {
		if c == '/' {
			return image[:i]
		}
	}
	return ""
}
func (s *server) renderAppJob(ctx context.Context, cfg pool.Config, name string) (pool.RenderedFile, error) {
	if _, err := os.Stat(s.store.CredentialDeploymentMarker(name)); !errors.Is(err, os.ErrNotExist) {
		return pool.RenderedFile{}, errors.New("Credential deployment requires reconciliation before deployment")
	}
	if s.secretRequest != nil {
		d, _, err := s.credentialDocument(ctx, name)
		if err != nil {
			return pool.RenderedFile{}, err
		}
		app, _ := cfg.FindApp(name)
		if d.Active != nil && !app.ManagedCredentials {
			return pool.RenderedFile{}, errors.New("Managed credentials require compatibility marker repair")
		}
		cfg, err = withCredentialVersion(cfg, name, d.Active)
		if err != nil {
			return pool.RenderedFile{}, err
		}
	}
	return pool.RenderAppJob(cfg, name)
}

// Called with deployMu held. Immutable task-scoped paths preserve the exact
// values used by previous allocations, even if an apply fails or is rolled back.
func (s *server) deployCredentials(ctx context.Context, cfg pool.Config, app pool.App, rollback bool, confirmed credentialConfirmation) (string, error) {
	d, index, err := s.credentialDocument(ctx, app.Name)
	if err != nil {
		return "", err
	}
	if confirmed.Revision != d.Revision || (rollback && (d.Previous == nil || d.Previous.ID != confirmed.PreviousID)) {
		return "", errCredentialChanged
	}
	if d.Revision == "" {
		return "", errors.New("Save credentials before applying")
	}
	_, state, err := s.store.Load()
	if err != nil {
		return "", err
	}
	live, err := s.findNomadNode(ctx, app.PreferNode)
	if err != nil {
		return "", errors.New("Cannot verify target node readiness")
	}
	major, _ := strconv.Atoi(strings.SplitN(strings.TrimPrefix(live.Version, "v"), ".", 2)[0])
	if major < 2 {
		return "", errors.New("Managed credentials require Nomad 2.0 or later on the target node")
	}
	ns := state.Nodes[app.PreferNode]
	if live.Status != "ready" || live.SchedulingEligibility != "eligible" || live.Drain || ns.Frozen || ns.Draining || ns.ReservedFor != "" {
		return "", errors.New("Target node is not ready and eligible")
	}
	if app.ManageDNS && state.Apps[app.Name].DNSStatus != "ready" {
		return "", errors.New("Verify managed DNS before applying credentials")
	}
	var previousJob json.RawMessage
	err = s.secretRequest(ctx, "GET", "/v1/job/"+app.Name, nil, &previousJob)
	var checkpointJob credentialJobIdentity
	switch {
	case errors.Is(err, errNomadMissing):
		previousJob = nil
	case err != nil:
		return "", errors.New("Cannot checkpoint existing job; no deployment attempted")
	default:
		if json.Unmarshal(previousJob, &checkpointJob) != nil || checkpointJob.ID != app.Name || checkpointJob.JobModifyIndex == 0 {
			return "", errors.New("Cannot verify existing job identity; no deployment attempted")
		}
	}
	var items map[string]string
	var version *credentialVersion
	if rollback {
		if d.Previous == nil {
			return "", errors.New("No previous credential version exists")
		}
		version = d.Previous
	} else {
		version = &credentialVersion{ID: freshCredentialID(), DraftRevision: d.Revision, Keys: credentialKeys(d.Values), Registry: d.Registry}
		version.ReplacesLegacy = app.SecretEnv && len(version.Keys) > 0 || d.Active != nil && d.Active.ReplacesLegacy
		items = map[string]string{"myprod_version": version.ID}
		for k, v := range d.Values {
			items["env_"+k] = v
		}
		if d.Registry != "" {
			catalog, _, e := s.registryCatalog(ctx)
			if e != nil {
				return "", e
			}
			connection, ok := catalog[d.Registry]
			if !ok {
				return "", errors.New("Saved registry connection no longer exists")
			}
			if connection.Revision != confirmed.RegistryRevision {
				return "", errCredentialChanged
			}
			if e := testGHCRPull(ctx, connection, app.Image); e != nil {
				return "", e
			}
			version.Host = connection.Host
			version.RegistryRevision = connection.Revision
			items["registry_username"] = connection.Username
			items["registry_password"] = connection.Password
		}
		raw, _ := json.Marshal(items)
		if len(raw) > 48000 {
			return "", errors.New("Applied credentials exceed 48 KB")
		}
	}
	activated := d
	activated.Previous, activated.Active = d.Active, version
	if _, err := credentialRecordBytes(activated); err != nil {
		return "", err
	}
	candidate, err := withCredentialVersion(cfg, app.Name, version)
	if err != nil {
		return "", err
	}
	file, err := pool.RenderAppJob(candidate, app.Name)
	if err != nil {
		return "", err
	}
	temp, err := os.MkdirTemp("", "poolctl-credential-deploy-")
	if err != nil {
		return "", errors.New("Cannot create deployment directory")
	}
	defer os.RemoveAll(temp)
	if err = pool.WriteRendered(temp, []pool.RenderedFile{file}); err != nil {
		return "", errors.New("Cannot render credential deployment")
	}
	marker := s.store.CredentialDeploymentMarker(app.Name)
	guard, err := os.OpenFile(marker, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", errors.New("Cannot start credential deployment; check for an unfinished deployment")
	}
	// Persist only identifiers so an operator can reconcile after an agent restart.
	guardInfo := credentialDeploymentGuard{
		CheckpointJobModifyIndex: checkpointJob.JobModifyIndex,
		CandidateVersion:         version.ID,
	}
	guardErr := json.NewEncoder(guard).Encode(guardInfo)
	if guardErr == nil {
		guardErr = guard.Sync()
	}
	if err := errors.Join(guardErr, guard.Close()); err != nil {
		return "", errors.New("Cannot persist credential deployment guard; no deployment attempted")
	}
	dir, err := os.Open(filepath.Dir(marker))
	if err != nil {
		return "", err
	}
	defer dir.Close()
	if err := dir.Sync(); err != nil {
		return "", err
	}
	clearGuard := func() error {
		if err := os.Remove(marker); err != nil {
			return err
		}
		return dir.Sync()
	}
	// Called only after a successful candidate write, before submission or after verified recovery.
	discardCandidate := func() error {
		if items == nil {
			return nil
		}
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err := s.secretRequest(cleanup, "DELETE", "/v1/var/"+runtimePath(app.Name, version.ID), nil, nil)
		if errors.Is(err, errNomadMissing) {
			return nil
		}
		return err
	}
	if items != nil {
		path := runtimePath(app.Name, version.ID)
		if err := s.secretRequest(ctx, "PUT", "/v1/var/"+path+"?cas=0", nomadVariable{Path: path, Items: items}, nil); err != nil {
			if clearErr := clearGuard(); clearErr != nil {
				return "", clearErr
			}
			return "", err
		}
	}
	if err := ctx.Err(); err != nil {
		cleanupErr := discardCandidate()
		if clearErr := clearGuard(); clearErr != nil {
			return "", clearErr
		}
		return "", errors.Join(err, cleanupErr)
	}
	// Once submission begins, verify or recover even if the initiating browser closes.
	ctx, cancelDeployment := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancelDeployment()
	checkIndex := fmt.Sprintf("-check-index=%d", checkpointJob.JobModifyIndex)
	out, submitErr := s.nomad(ctx, "job", "run", "-detach", checkIndex, temp+"/"+file.Path)
	evalID, evalErr := submittedEvaluationID(out)
	if submitErr != nil || evalErr != nil {
		// Nomad checks the index before applying the write through Raft. A lost
		// reply can leave an accepted write in flight, even if a read still shows
		// the checkpoint. Retain the guard and candidate until reconciliation.
		return "", errors.New("Nomad did not confirm credential deployment submission. Candidate credentials retained. Operator reconciliation required before deployment")
	}
	_, deployErr := s.verifyJobDeployment(ctx, app.Name, app.PreferNode, evalID)
	checkpoint := d
	pointerAttempted := false
	if deployErr == nil {
		pointerAttempted = true
		deployErr = s.writeCredentialRecord(ctx, draftPath(app.Name), index, activated)
	}
	if deployErr != nil {
		// A disconnected browser must not prevent recovery of the checkpointed job.
		recovery, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if err := s.restoreCredentialJob(recovery, app.Name, previousJob); err != nil {
			return "", errors.New("Credential deployment failed and restoration could not be verified. Candidate credentials retained for operator reconciliation")
		}
		if pointerAttempted {
			// Even if the first read still shows the checkpoint, advance its CAS
			// index to fence a delayed candidate write before lifting the guard.
			current, idx, e := s.credentialDocument(recovery, app.Name)
			if e == nil && current.Revision == checkpoint.Revision && (reflect.DeepEqual(current.Active, checkpoint.Active) || reflect.DeepEqual(current.Active, version)) {
				current.Active, current.Previous = checkpoint.Active, checkpoint.Previous
				e = s.writeCredentialRecord(recovery, draftPath(app.Name), idx, current)
				if e == nil {
					current, _, e = s.credentialDocument(recovery, app.Name)
					if e == nil && (!reflect.DeepEqual(current.Active, checkpoint.Active) || !reflect.DeepEqual(current.Previous, checkpoint.Previous)) {
						e = errors.New("credential pointer mismatch")
					}
				}
			} else {
				e = errors.New("credential record changed")
			}
			if e != nil {
				return "", errors.New("Credential reference recovery unverified; ordinary deployment blocked pending operator reconciliation")
			}
		}
		cleanupErr := discardCandidate()
		if err := clearGuard(); err != nil {
			return "", errors.Join(err, cleanupErr)
		}
		return "", errors.Join(errors.New("Credential deployment failed; previous workload state restored. Saved draft remains pending"), cleanupErr)
	}
	if err := s.store.MarkAppManagedCredentials(app.Name); err != nil {
		return "", errors.New("Credentials applied and workload healthy, but compatibility marker could not be saved; operator attention required")
	}
	if err := clearGuard(); err != nil {
		return "", err
	}
	if err := s.store.RecordAppDeployment(app.Name, app.PreferNode, ""); err != nil {
		return "", errors.New("Credentials applied and workload healthy, but application status could not be saved; refresh before retrying")
	}
	log.Printf("credential_audit action=apply app=%s version=%s rollback=%t", app.Name, version.ID, rollback)
	message := fmt.Sprintf("Applied credential version %s to %s. Healthy allocation verified; other apps were not changed.", version.ID, app.Name)
	current, _, err := s.credentialDocument(ctx, app.Name)
	if err != nil || !reflect.DeepEqual(current.Active, activated.Active) || !reflect.DeepEqual(current.Previous, activated.Previous) {
		return message + " Could not verify the credential references for cleanup. Older versions were retained.", nil
	}
	if err := s.pruneRuntimeVersions(ctx, app.Name, current.Active, current.Previous); err != nil {
		return message + " Cleanup of older credential versions is incomplete.", nil
	}
	return message, nil
}

type credentialDeploymentGuard struct {
	CheckpointJobModifyIndex uint64 `json:"checkpointJobModifyIndex"`
	CandidateVersion         string `json:"candidateVersion"`
}

type credentialJobIdentity struct {
	ID             string
	JobModifyIndex uint64
	Version        *uint64
	Stop           bool
}

// Called only after Nomad acknowledged the candidate registration. Verify
// the restored job itself before its candidate variable can be removed.
func (s *server) restoreCredentialJob(ctx context.Context, name string, previous json.RawMessage) error {
	path := "/v1/job/" + name
	if len(previous) == 0 {
		if err := s.purgeExactAppJob(ctx, name); err != nil {
			return err
		}
		var live credentialJobIdentity
		if err := s.secretRequest(ctx, "GET", path, nil, &live); !errors.Is(err, errNomadMissing) {
			return errors.New("job absence after purge could not be confirmed")
		}
		return nil
	}
	var registered struct {
		EvalID         string
		JobModifyIndex uint64
	}
	if err := s.secretRequest(ctx, "POST", "/v1/jobs", map[string]any{"Job": previous}, &registered); err != nil {
		return err
	}
	// Re-registering an unchanged job can create no new allocations.
	if s.healthyCheckpointUnchanged(ctx, name, previous) {
		return nil
	}
	if registered.EvalID == "" || registered.JobModifyIndex == 0 {
		return errors.New("missing restore registration evidence")
	}
	if _, err := s.verifyJobDeployment(ctx, name, "", registered.EvalID); err != nil {
		return err
	}
	var live credentialJobIdentity
	if err := s.secretRequest(ctx, "GET", path, nil, &live); err != nil {
		return err
	}
	if live.ID != name || live.JobModifyIndex != registered.JobModifyIndex || live.Stop {
		return errors.New("live job no longer matches the restored registration")
	}
	return nil
}

// Prove a no-op restoration using the unchanged job index and the healthy
// allocation's job version. A healthy allocation from an older job is insufficient.
func (s *server) healthyCheckpointUnchanged(ctx context.Context, name string, previous json.RawMessage) bool {
	var checkpoint, live credentialJobIdentity
	if json.Unmarshal(previous, &checkpoint) != nil || checkpoint.ID != name || checkpoint.JobModifyIndex == 0 || checkpoint.Version == nil || checkpoint.Stop {
		return false
	}
	if s.secretRequest(ctx, "GET", "/v1/job/"+name, nil, &live) != nil || live.ID != name || live.JobModifyIndex != checkpoint.JobModifyIndex || live.Version == nil || *live.Version != *checkpoint.Version || live.Stop {
		return false
	}
	var allocs []struct {
		JobID, Namespace, ClientStatus, DesiredStatus string
		JobVersion                                    *uint64
		DeploymentStatus                              *struct{ Healthy *bool }
	}
	if s.secretRequest(ctx, "GET", "/v1/job/"+name+"/allocations", nil, &allocs) != nil {
		return false
	}
	for _, a := range allocs {
		if a.Namespace == "default" && a.JobID == name && a.JobVersion != nil && *a.JobVersion == *checkpoint.Version && a.DesiredStatus == "run" && a.ClientStatus == "running" && a.DeploymentStatus != nil && a.DeploymentStatus.Healthy != nil && *a.DeploymentStatus.Healthy {
			return true
		}
	}
	return false
}

// The HTTP endpoint addresses an exact job ID. A missing job is success for
// a retried deletion, including a retry after credential cleanup failed.
func (s *server) purgeExactAppJob(ctx context.Context, name string) error {
	request := s.secretRequest
	if request == nil {
		var err error
		request, err = newNomadSecretClient()
		if err != nil {
			return err
		}
	}
	err := request(ctx, "DELETE", "/v1/job/"+name+"?purge=true", nil, nil)
	if errors.Is(err, errNomadMissing) {
		return nil
	}
	return err
}

// Managed task diagnostics may contain third-party registry/task error text.
// Keep such output out of dashboard and CI responses, even on ordinary deploys.
func redactManagedDeployment(managed bool, output *string, err *error) {
	if !managed {
		return
	}
	if *err != nil {
		*output = ""
		*err = errors.New("Managed application deployment failed; credential-bearing diagnostics are withheld. Check image access, node readiness and application health")
	} else {
		*output = "Managed application deployment verified healthy. Credential values and raw task diagnostics are withheld."
	}
}
