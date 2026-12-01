package agent

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// Optional contract test against the loopback-only, clientless Nomad container
// in docs/compute-workspaces.md. It never reads NOMAD_ADDR or an operator token.
func TestWorkspaceNomadRegistration(t *testing.T) {
	if os.Getenv("POOLCTL_LOCAL_NOMAD_TEST") != "1" {
		t.Skip("requires the disposable local Nomad server")
	}
	const container = "myprod-workspace-contract-test"
	for _, scenario := range []struct {
		arch  string
		scrub bool
	}{{"arm64", false}, {"arm64", true}, {"amd64", false}, {"amd64", true}} {
		id := "contract-" + computeID()
		raw, err := json.Marshal(workspaceJob(id, "contract", computeSlot{Architecture: scenario.arch, Node: "fixture", Volume: "compute-fixture", CPU: 250, MemoryMB: 256}, "fixture@sha256:"+strings.Repeat("a", 64), "echo hello", scenario.scrub))
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("docker", "exec", "-i", container, "sh", "-ec", `cat >/tmp/job.json
wget -O - -q --header 'Content-Type: application/json' --post-file=/tmp/job.json 'http://127.0.0.1:4646/v1/jobs?namespace=myprod-compute'`)
		cmd.Stdin = bytes.NewReader(raw)
		out, err := cmd.CombinedOutput()
		if err != nil || !bytes.Contains(out, []byte("EvalID")) {
			t.Fatalf("register: %v %s", err, out)
		}
	}
}
