package agent

import (
	"bytes"
	"context"
	"crypto/subtle"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"strconv"
	"strings"
	"time"
)

const computeFileLimit = 4 << 20

type boundedFileOutput struct{ buf bytes.Buffer }

func (b *boundedFileOutput) Write(p []byte) (int, error) {
	if len(p) > computeFileLimit-b.buf.Len() {
		return 0, errors.New("file exceeds transfer limit")
	}
	return b.buf.Write(p)
}
func (s *server) workspaceFile(w http.ResponseWriter, r *http.Request, id, token string, scoped bool) {
	item, err := s.compute.read(id)
	if scoped && (err != nil || item.Phase == "releasing" || subtle.ConstantTimeCompare([]byte(item.Digest), []byte(computeDigest(token))) != 1) {
		computeError(w, 401, "unauthorized")
		return
	}
	if err != nil {
		computeError(w, 404, "unknown workspace")
		return
	}
	if r.Method != "GET" && r.Method != "PUT" {
		computeError(w, 405, "use GET or PUT")
		return
	}
	file := r.URL.Query().Get("path")
	if len(file) == 0 || len(file) > 1024 || file == "." || file == ".." || path.IsAbs(file) || path.Clean(file) != file || strings.HasPrefix(file, "../") || strings.ContainsRune(file, 0) {
		computeError(w, 400, "supply a relative workspace file path")
		return
	}
	run := currentRun(&item)
	if item.Phase == "releasing" || run == nil || run.Phase != "running" || run.Allocation == "" {
		computeError(w, 409, "file transfer requires a running command")
		return
	}
	if !s.compute.beginTransfer(id) {
		computeError(w, 429, "workspace transfers busy")
		return
	}
	defer s.compute.endTransfer(id)
	var data []byte
	operation := "get"
	if r.Method == "PUT" {
		operation = "put"
		deadline := time.Now().Add(2 * time.Minute)
		controller := http.NewResponseController(w)
		if err := controller.SetReadDeadline(deadline); err != nil {
			computeError(w, 503, "cannot enforce upload deadline")
			return
		}
		defer controller.SetReadDeadline(time.Time{})
		data, err = io.ReadAll(http.MaxBytesReader(w, r.Body, computeFileLimit))
		if err != nil {
			if errors.Is(err, os.ErrDeadlineExceeded) {
				computeError(w, 408, "upload timed out")
				return
			}
			var tooLarge *http.MaxBytesError
			if !errors.As(err, &tooLarge) {
				computeError(w, 400, "upload interrupted")
				return
			}
			computeError(w, 413, "file exceeds 4 MiB")
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	credential := firstExistingToken()
	if credential == "" {
		computeError(w, 503, "compute transport unavailable")
		return
	}
	// All exec arguments are fixed except the validated allocation ID, file name
	// and length. Inside the image, drop privilege before opening any user path.
	cmd := exec.CommandContext(ctx, "nomad", "alloc", "exec", "-namespace="+workspaceNamespace, "-i=true", "-t=false", "-task=compute", run.Allocation,
		"/usr/bin/env", "-i", "PATH=/usr/bin:/bin", "/usr/sbin/chroot", "--userspec=65534:65534", "--groups=65534", "/runtime", "/usr/bin/python3", "-I", "-S", "/usr/local/lib/workspace-transfer.py", operation, file, strconv.Itoa(len(data)))
	cmd.Env = append(os.Environ(), "NOMAD_ADDR=https://10.44.0.1:4646", "NOMAD_CACERT=/etc/nomad.d/tls/nomad-agent-ca.pem", "NOMAD_TOKEN="+credential)
	cmd.Stdin = bytes.NewReader(data)
	var out boundedFileOutput
	cmd.Stdout = &out
	s.compute.mu.Lock()
	latest, err := s.compute.read(id)
	active := currentRun(&latest)
	if scoped && (err != nil || latest.Phase == "releasing" || subtle.ConstantTimeCompare([]byte(latest.Digest), []byte(computeDigest(token))) != 1) {
		s.compute.mu.Unlock()
		computeError(w, 401, "unauthorized")
		return
	}
	if err != nil || latest.Phase == "releasing" || active == nil || active.Phase != "running" || active.Job != run.Job || active.Allocation != run.Allocation {
		s.compute.mu.Unlock()
		computeError(w, 409, "workspace run changed during transfer")
		return
	}
	err = cmd.Start()
	s.compute.mu.Unlock()
	if err == nil {
		err = cmd.Wait()
	}
	if err != nil {
		computeError(w, 409, "transfer failed; check the run, path, file size and slot space")
		return
	}
	if operation == "put" {
		computeReply(w, 200, fields{"ok": true, "bytes": len(data)})
		return
	}
	controller := http.NewResponseController(w)
	if err := controller.SetWriteDeadline(time.Now().Add(2 * time.Minute)); err != nil {
		computeError(w, 503, "cannot enforce download deadline")
		return
	}
	defer controller.SetWriteDeadline(time.Time{})
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", "attachment")
	_, _ = w.Write(out.buf.Bytes())
}

// Bound both buffered bytes and transports, with at most one transfer per workspace.
func (m *workspaceManager) beginTransfer(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.activeTransfers[id] {
		return false
	}
	select {
	case m.transfers <- struct{}{}:
		if m.activeTransfers == nil {
			m.activeTransfers = make(map[string]bool)
		}
		m.activeTransfers[id] = true
		return true
	default:
		return false
	}
}

func (m *workspaceManager) endTransfer(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.activeTransfers, id)
	<-m.transfers
}
