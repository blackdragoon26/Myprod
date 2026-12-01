package agent

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"
)

type computeEvent struct {
	At   time.Time `json:"at"`
	Text string    `json:"text"`
}

func (w *workspace) event(text string) {
	w.Events = append(w.Events, computeEvent{At: time.Now().UTC(), Text: text})
	if len(w.Events) > 48 {
		w.Events = w.Events[len(w.Events)-48:]
	}
}
func (w *workspace) changes(old workspace) {
	w.Events = old.Events
	if old.ID == "" {
		w.event("Reservation requested")
	}
	if w.Slot != nil && old.Slot == nil {
		w.event("Assigned to " + w.Slot.Node)
	}
	if w.Phase == "releasing" && old.Phase != "releasing" {
		w.event("Release requested")
	}
	if old.Digest != "" && w.Digest != "" && w.Digest != old.Digest {
		w.event("Access token rotated")
	}
	if w.Message != old.Message && w.Message != "" {
		w.event(w.Message)
	}
	if len(w.Runs) > 0 {
		r := w.Runs[len(w.Runs)-1]
		if len(old.Runs) == 0 || old.Runs[len(old.Runs)-1].ID != r.ID || old.Runs[len(old.Runs)-1].Phase != r.Phase {
			detail := r.ID + " · " + r.Phase
			if r.Reason != "" {
				detail += " · " + r.Reason
			}
			w.event(detail)
		}
	}
	if w.Cleanup != nil && (old.Cleanup == nil || old.Cleanup.Phase != w.Cleanup.Phase) {
		w.event("Cleanup · " + w.Cleanup.Phase)
	}
}
func (m *workspaceManager) history() ([]workspace, error) {
	raw, err := os.ReadFile(filepath.Join(m.dir, ".released"))
	if errors.Is(err, os.ErrNotExist) {
		return []workspace{}, nil
	}
	if err != nil {
		return nil, err
	}
	var rows []workspace
	err = json.Unmarshal(raw, &rows)
	return rows, err
}
func (m *workspaceManager) archive(w workspace) error {
	rows, err := m.history()
	if err != nil {
		return err
	}
	for _, item := range rows {
		if item.ID == w.ID {
			return nil
		}
	}
	w = publicWorkspace(w)
	w.Runs = nil
	w.Cleanup = nil
	w.Phase = "released"
	w.Message = ""
	w.event("Released")
	rows = append([]workspace{w}, rows...)
	return m.writeRecord(".released", rows[:min(64, len(rows))])
}
