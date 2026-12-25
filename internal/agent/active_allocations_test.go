package agent

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestActiveAllocations(t *testing.T) {
	for _, tc := range []struct {
		name, out, want string
		err             error
		fails           bool
	}{
		{name: "idle node", out: `[]`},
		{name: "running", out: `[{"ID":"0123456789","JobID":"api","ClientStatus":"running","DesiredStatus":"run"}]`, want: "api/01234567"},
		{name: "starting", out: `[{"ID":"a","JobID":"api","ClientStatus":"pending","DesiredStatus":"run"}]`, want: "api/a"},
		{name: "still stopping", out: `[{"ID":"a","JobID":"api","ClientStatus":"running","DesiredStatus":"stop"}]`, want: "api/a"},
		{name: "disconnected", out: `[{"ID":"a","JobID":"api","ClientStatus":"unknown","DesiredStatus":"run"}]`, want: "api/a"},
		{name: "finished", out: `[{"ID":"a","JobID":"api","ClientStatus":"complete"},{"ID":"b","JobID":"api","ClientStatus":"failed"},{"ID":"c","JobID":"api","ClientStatus":"lost"}]`},
		{name: "not a list", out: `{"ID":"worker-id"}`, fails: true},
		{name: "null", out: `null`, fails: true},
		{name: "command error", out: "denied", err: errors.New("exit status 1"), fails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &server{runNomad: func(_ context.Context, args ...string) (string, error) {
				if got := strings.Join(args, " "); got != "operator api /v1/node/worker-id/allocations" {
					t.Fatalf("unexpected Nomad call %q", got)
				}
				return tc.out, tc.err
			}}
			got, err := s.activeAllocations(context.Background(), "worker-id")
			if (err != nil) != tc.fails || strings.Join(got, ",") != tc.want {
				t.Fatalf("got %q, err %v", got, err)
			}
		})
	}
}
