package backendguard

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var signalPattern = regexp.MustCompile(
	`(?i)^\s*SELECT\s+PG_(CANCEL|TERMINATE)_BACKEND\s*` +
		`\(\s*([0-9]+)\s*\)\s*;?\s*$`,
)

// ParseSignal recognizes only the executor's two supported backend commands.
func ParseSignal(sql string) (string, int, bool) {
	matches := signalPattern.FindStringSubmatch(sql)
	if len(matches) != 3 {
		return "", 0, false
	}
	pid, err := strconv.Atoi(matches[2])
	if err != nil || pid <= 0 {
		return "", 0, false
	}
	return strings.ToLower(matches[1]), pid, true
}

const GenerationField = "signal_generation"

// Zero is the observed value on databases without computed query IDs.
// The empty string is a valid application name. Missing fields cannot be
// interpreted as those values. Read the original JSON without float64.
type observation struct {
	Witness      *LockWitness `json:"lock_witness,omitempty"`
	Idle         *IdleBlock   `json:"idle_block,omitempty"`
	PID          int          `json:"pid"`
	QueryID      *int64       `json:"query_id"`
	QueryStart   time.Time    `json:"query_start"`
	BackendStart time.Time    `json:"backend_start"`
	Query        string       `json:"query"`
	AppName      *string      `json:"app_name"`
}

// SignalGeneration identifies a specific statement reviewed in one
// database. It is an equality check, never an authorization credential.
// A blank result means this observation cannot support execution.
func SignalGeneration(database, category, sql string, detail []byte) string {
	op, pid, ok := ParseSignal(sql)
	if !ok || strings.TrimSpace(database) == "" ||
		(category != "lock_chain" && category != "runaway_query") {
		return ""
	}
	var ev observation
	if json.Unmarshal(detail, &ev) != nil || ev.PID != pid || ev.QueryID == nil || ev.AppName == nil ||
		ev.BackendStart.IsZero() || ev.QueryStart.IsZero() ||
		ev.QueryStart.Before(ev.BackendStart) || strings.TrimSpace(ev.Query) == "" {
		return ""
	}
	if ev.Witness != nil && (category != "lock_chain" || !ev.Witness.Valid(pid, op)) {
		return ""
	}
	if category == "lock_chain" && op == "terminate" {
		if !ev.Idle.Valid(pid, ev.BackendStart, ev.QueryStart) {
			return ""
		}
	} else if ev.Idle != nil {
		return ""
	}
	ev.BackendStart = ev.BackendStart.UTC()
	ev.QueryStart = ev.QueryStart.UTC()
	raw, err := json.Marshal(struct {
		Database, Category, Operation string
		Target                        observation
	}{database, category, op, ev})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return "v1:" + hex.EncodeToString(sum[:])
}
