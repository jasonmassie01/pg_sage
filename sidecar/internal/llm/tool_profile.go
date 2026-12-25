package llm

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"

	"github.com/pg-sage/sidecar/internal/config"
)

// ToolProfile snapshots the selected model and its provider together. Changes
// to a client between calls are checked against the same digest on dispatch.
// The caller stores only this digest. Exclude credentials and URL parameters.
func (c *Client) ToolProfile() (string, string) {
	if c == nil {
		return "", ""
	}
	cfg, _ := c.configSnapshot()
	return cfg.Model, toolProfile(cfg)
}

func toolProfile(cfg config.LLMConfig) string {
	target := cfg.Endpoint
	if u, err := url.Parse(target); err == nil {
		version := u.Query().Get("api-version")
		u.RawQuery, u.Fragment, u.User = "", "", nil
		target = chatEndpoint(u.String()) + "\x00" + version
	}
	data := fmt.Sprintf("%q", []string{cfg.Model, target, cfg.Auth,
		cfg.TokenParameter, cfg.ToolReasoningEffort})
	digest := sha256.Sum256([]byte(data))
	return hex.EncodeToString(digest[:])
}

// Provider metadata is untrusted. Preserve a comparable identity without
// copying response fields into the operator's trace. Some providers return
// neither the resolved model nor a backend fingerprint.
func responseRevision(model, fingerprint string) string {
	if model == "" && fingerprint == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("%q", []string{model, fingerprint})))
	return hex.EncodeToString(sum[:])
}
