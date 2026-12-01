package agent

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// An already provisioned agent can acquire one workspace using its own
// credential. Access to all other API routes requires a workspace or operator token.
func (c computeConfig) requester(token string) string {
	if !strings.HasPrefix(token, "wc1_") || len(token) != 68 {
		return ""
	}
	digest := computeDigest(token)
	for name, stored := range c.AgentKeys {
		if hmac.Equal([]byte(stored), []byte(digest)) {
			return name
		}
	}
	return ""
}
func issuedWorkspaceKey(token, id string) string {
	h := hmac.New(sha256.New, []byte(token))
	h.Write([]byte("workspace:" + id))
	return "ws1_" + hex.EncodeToString(h.Sum(nil))
}
func computeArch(arch string) string {
	if arch == "" {
		return "arm64"
	}
	return arch
}
func (slot computeSlot) datacenter() string {
	if slot.Architecture == "amd64" {
		return "myprod-compute"
	}
	return "pool"
}
