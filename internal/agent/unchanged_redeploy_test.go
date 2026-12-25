package agent

import (
	"context"
	"strings"
	"testing"
)

// The shapes below follow "nomad job status -json" of Nomad 2.0.4.
func TestDeploymentVerifiedUnchangedJob(t *testing.T) {
	const (
		eval    = `{"ID":"eval-new","Status":"complete","FailedTGAllocs":null,"BlockedEval":"","QueuedAllocations":{"app":0}}`
		alloc   = `{"ID":"a1","EvalID":"eval-old","JobID":"sample-api","JobVersion":3,"NodeName":"oracle-main","ClientStatus":"running","DesiredStatus":"run","DeploymentStatus":{"Healthy":true}}`
		success = `{"JobVersion":3,"Status":"successful"}`
	)
	swap := func(raw, old, new string) string {
		if !strings.Contains(raw, old) {
			t.Fatalf("%q is not in the fixture", old)
		}
		return strings.Replace(raw, old, new, 1)
	}
	noHealth := swap(alloc, `{"Healthy":true}`, `null`)
	for _, tc := range []struct {
		name, eval, alloc, deployment string
		want                          bool
	}{
		{"healthy allocation from before", eval, alloc, success, true},
		{"replaced after a successful deployment", eval, noHealth, success, true},
		{"deployment still running, health unknown", eval, noHealth, swap(success, "successful", "running"), false},
		{"unhealthy allocation", eval, swap(alloc, "true", "false"), success, false},
		{"allocation not running", eval, swap(alloc, `"running"`, `"pending"`), success, false},
		{"allocation being stopped", eval, swap(alloc, `"run"`, `"stop"`), success, false},
		{"allocation on another node", eval, swap(alloc, "oracle-main", "do-worker-1"), success, false},
		{"allocation of an older job version", eval, alloc, swap(success, "3", "4"), false},
		{"evaluation pending", swap(eval, "complete", "pending"), alloc, success, false},
		{"evaluation missing", swap(eval, "eval-new", "eval-other"), alloc, success, false},
		{"placement failed", swap(eval, "null", `{"app":{}}`), alloc, success, false},
		{"placement queued", swap(eval, `"app":0`, `"app":1`), alloc, success, false},
		{"placement blocked", swap(eval, `"BlockedEval":""`, `"BlockedEval":"eval-next"`), alloc, success, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := `[{"Allocations":[` + tc.alloc + `],"Evaluations":[` + tc.eval + `],"LatestDeployment":` + tc.deployment + `}]`
			got, reason, err := deploymentVerified([]byte(raw), "sample-api", "oracle-main", "eval-new")
			if err != nil || got != tc.want {
				t.Fatalf("verified=%t reason=%q err=%v, want %t", got, reason, err, tc.want)
			}
		})
	}
}

func TestUnchangedRedeploySucceedsAtOnce(t *testing.T) {
	calls := 0
	s := &server{runNomad: func(_ context.Context, args ...string) (string, error) {
		calls++
		return `[{"Allocations":[{"EvalID":"eval-old","JobID":"sample-api","NodeName":"oracle-main","ClientStatus":"running","DesiredStatus":"run","DeploymentStatus":{"Healthy":true}}],
			"Evaluations":[{"ID":"eval-new","Status":"complete","QueuedAllocations":{"app":0}}],"LatestDeployment":{"Status":"successful"}}]`, nil
	}}
	if _, err := s.verifyJobDeployment(context.Background(), "sample-api", "oracle-main", "eval-new"); err != nil || calls != 1 {
		t.Fatalf("err=%v after %d status calls", err, calls)
	}
}
