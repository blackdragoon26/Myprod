package pool

import (
	"strings"
	"testing"
)

// The repository is public, so the sample config must not name a real machine.
func TestDefaultConfigHasNoServerAddress(t *testing.T) {
	store := NewStore(t.TempDir())
	if _, err := store.Init(); err != nil {
		t.Fatal(err)
	}
	cfg, _, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	node, ok := ControlPlaneNode(cfg)
	if !ok || node.PublicIP != "" || node.SSHKey != "" {
		t.Fatalf("default control plane = %#v", node)
	}
	if _, err := RenderControlPlane(cfg); err == nil || !strings.Contains(err.Error(), "public_ip") {
		t.Fatalf("render should ask for the address, got %v", err)
	}
	if err := requireNodeSSH(node); err == nil {
		t.Fatal("SSH must be refused until the connection fields are set")
	}
}
