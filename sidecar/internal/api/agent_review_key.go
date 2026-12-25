package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"

	"github.com/pg-sage/sidecar/internal/agentguard"
	"github.com/pg-sage/sidecar/internal/config"
)

// The vote identifies exactly one decision. Duplicate keys, aliases,
// trailing objects and partial reads cannot silently change that decision.
func (h agentKillHandlers) decodeReview(w http.ResponseWriter, r *http.Request, to any) bool {
	if !h.available(w) {
		return false
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxAgentKillBody))
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err != nil || !unambiguousReview(json.NewDecoder(bytes.NewReader(raw)), 0) ||
		dec.Decode(to) != nil || !errors.Is(dec.Decode(new(struct{})), io.EOF) {
		denyCode(w, "Send one unambiguous release request.", "invalid_arguments",
			http.StatusUnprocessableEntity)
		return false
	}
	return true
}

func reviewKey(raw json.RawMessage) string {
	var key string
	if json.Unmarshal(raw, &key) != nil {
		return ""
	}
	return key
}

func reviewChanged(w http.ResponseWriter) {
	denyCode(w, "Refresh the freeze details and review the current decision before retrying.",
		"review_changed", http.StatusConflict)
}

func (h agentKillHandlers) readFreezes(w http.ResponseWriter, r *http.Request) (
	agentguard.FreezeList, error, bool) {
	if r.URL.RawQuery == "" {
		list, err := h.sw.OpenFreezes(r.Context())
		return list, err, true
	}
	values, err := url.ParseQuery(r.URL.RawQuery)
	scope, target := values.Get("scope"), values.Get("target")
	valid := scope == "principal" && agentguard.ValidID(target) ||
		scope == "database" && config.ValidateDatabaseName(target) == nil
	if err != nil || !valid || len(values) != 2 ||
		len(values["scope"]) != 1 || len(values["target"]) != 1 {
		denyCode(w, "Specify one principal ID or database name as the target.",
			"invalid_arguments", http.StatusBadRequest)
		return agentguard.FreezeList{}, nil, false
	}
	list, err := h.sw.OpenFreeze(r.Context(), scope, target)
	return list, err, true
}
