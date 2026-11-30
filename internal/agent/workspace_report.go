package agent

import (
	"fmt"
	"time"
)

type runReport struct {
	Action           string `json:"action"`
	Explanation      string `json:"explanation"`
	PollAfterSeconds int    `json:"pollAfterSeconds,omitempty"`
}

func (r computeRun) report(now time.Time) runReport {
	switch r.Phase {
	case "done":
		return runReport{Action: "collect_results", Explanation: "Command completed. Collect its saved results."}
	case "failed", "paused":
		reason := r.Reason
		if reason == "" {
			reason = "Run ended. Inspect its exit evidence and saved files."
		}
		return runReport{Action: "inspect_results", Explanation: reason}
	}
	if r.CheckedAt != nil && now.Sub(*r.CheckedAt) > 90*time.Second {
		return runReport{Action: "report_blocker", Explanation: "Scheduler observation is stale. Report the last known state and retain this run ID."}
	}
	if r.Blocker != "" {
		if r.BlockedSince != nil && now.Sub(*r.BlockedSince) >= 2*time.Minute {
			return runReport{Action: "report_blocker", Explanation: r.Blocker}
		}
		return runReport{Action: "wait", Explanation: r.Blocker, PollAfterSeconds: 15}
	}
	return runReport{Action: "poll", Explanation: fmt.Sprintf("Run is %s. Continue observing the same run ID.", r.Phase), PollAfterSeconds: 5}
}

// Record scheduler contact separately from successful contact with a worker.
func (r *computeRun) checked(now time.Time, blocker string) {
	if r.Blocker != blocker {
		r.Blocker = blocker
		r.BlockedSince = nil
		if blocker != "" {
			r.BlockedSince = &now
		}
		r.CheckedAt = &now
	}
	if r.CheckedAt == nil || now.Sub(*r.CheckedAt) >= 30*time.Second {
		r.CheckedAt = &now
	}
}

func (w workspace) report(now time.Time) runReport {
	if w.Phase == "releasing" {
		return runReport{Action: "wait", Explanation: "Release accepted. The operator can track cleanup on the original worker.", PollAfterSeconds: 15}
	}
	if len(w.Runs) > 0 {
		return w.Runs[len(w.Runs)-1].report(now)
	}
	if w.Slot != nil {
		return runReport{Action: "submit_run", Explanation: "Workspace assigned. Submit a command when ready."}
	}
	reason := w.Message
	if reason == "" {
		reason = "Waiting for scheduler placement"
	}
	if !w.Created.IsZero() && now.Sub(w.Created) >= 2*time.Minute {
		return runReport{Action: "report_blocker", Explanation: reason}
	}
	return runReport{Action: "wait", Explanation: reason, PollAfterSeconds: 15}
}
