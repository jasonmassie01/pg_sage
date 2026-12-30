//go:build pg19pair

package api

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	uc "github.com/pg-sage/sidecar/internal/upgradecheck"
)

// Fixed evidence shape, including failed assertions. No client or diagnostic data.
type opEvidence struct {
	Primary, PG                            int
	Phase, Method, SourceID, PeerID        string
	Source, Target, Empty, Prepared, Value string
	U2                                     uc.Status
	Total                                  int
	Patch, Hstore                          string
	Unknown                                bool
	Blocked                                int
	TypeWarning, Split                     bool
	Saved                                  int64
	Stored                                 bool
	Hash                                   string
	History                                int
	Matched, Complete                      bool
	Errors                                 []string
}

type opView struct {
	uc.Brief
	ID         int64     `json:"brief_id"`
	Stored     *bool     `json:"stored"`
	StoredAt   time.Time `json:"stored_at"`
	StoreError string    `json:"store_error"`
}

type opTrial struct {
	src, dst opDatabase
	catalog  opCatalog
	history  []opView
}

func (e *opEvidence) require(ok bool, reason string) {
	if !ok {
		e.Errors = append(e.Errors, reason)
	}
}

func (e *opEvidence) emit(t *testing.T) {
	t.Helper()
	e.require(e.Complete && e.Saved > 0 && e.Matched, "incomplete")
	data, err := json.Marshal(e)
	if err != nil {
		t.Fatalf("encode operator evidence: %v", err)
	}
	t.Logf("OPERATORREADBACK %s", data)
	if len(e.Errors) != 0 {
		t.Errorf("%s: %v", e.Phase, e.Errors)
	}
}

func opTime() time.Time {
	return time.Date(2026, 12, 29, 18, 0, 0, 0, time.UTC)
}

func (s *opTrial) observe(t *testing.T, e *opEvidence) {
	t.Helper()
	defer e.emit(t)
	d, peer := s.src, s.dst
	if e.Phase == "wrong" {
		peer = d
	}
	target := uc.Target{Major: 19, Method: e.Method, Provider: "self-managed"}
	opts := uc.Options{TargetDB: peer.pool, TargetDatabase: peer.name, Now: opTime}
	report, re := uc.Run(d.ctx, d.pool, target, opts)
	response, be := UpgradeBriefMCP(d.ctx, nil, d.name, d.pool, target, opts)
	e.require(re == nil, "readiness")
	e.require(be == nil, "brief")
	if re != nil || be != nil {
		return
	}
	raw, err := json.Marshal(response)
	var b opView
	if err != nil || json.Unmarshal(raw, &b) != nil {
		e.require(false, "decode-view")
		return
	}
	e.Source, e.Target = b.Database, b.TargetDatabase
	e.require(e.Source == d.name && e.Target == peer.name && b.Method == e.Method &&
		b.Source.Major == d.major && b.Target.Major == 19 && b.Provider == target.Provider &&
		b.BuiltAt.Equal(opTime()), "brief-identity")
	e.require(report.Database == d.name && report.TargetDatabase == peer.name &&
		report.SourceMajor == d.major && report.Target == target &&
		report.CheckedAt.Equal(opTime()), "report-identity")
	e.inspect(report, b, s.catalog)
	s.verifyStore(t, e, b)
	s.catalog.unchanged(t, s.src, s.dst)
	e.Complete = true
}

func (e *opEvidence) inspect(r uc.Report, b opView, c opCatalog) {
	u, ok := r.Check("U2")
	e.U2, e.Total = u.Status, u.Total
	wrong := e.Phase == "wrong"
	mixed := !wrong && e.Method != uc.PGUpgrade
	status, count, state := uc.Block, 2, uc.SectionKnown
	if wrong {
		status, state = uc.Unknown, uc.SectionUnknown
	} else if !mixed {
		status, count = uc.Warn, 1
	}
	e.require(ok && e.U2 == status && e.Total == count && len(u.Rows) == count &&
		!u.Incomplete && u.SQLState == "" && u.Reason != "" && u.Title != "", "U2-verdict")
	e.Unknown = slices.Contains(b.Blockers.Unknown, "U2")
	path := b.ExtensionPath
	e.require(e.Unknown == wrong && path.State == state && len(path.Items) == 2 &&
		path.SQLState == "", "U2-inventory")
	if wrong {
		why := fmt.Sprintf("PostgreSQL %d, not the target 19", e.PG)
		e.require(strings.Contains(u.Reason, why) && strings.Contains(path.Reason, why) &&
			b.Blockers.State == uc.SectionUnknown, "wrong-major")
	}
	e.checkGroup(b, u, mixed)
	if len(b.Checklist) < 2 {
		e.require(false, "missing-steps")
		return
	}
	e.checkSteps(b, u, mixed)
	e.checkItem(b, u, "astra_patch", "1.0", []string{})
	e.checkItem(b, u, "hstore", c.version, c.offers)
	e.checkAdvice(mixed, wrong)
}

func (e *opEvidence) checkGroup(b opView, u uc.Check, mixed bool) {
	groups := 0
	for _, group := range b.Blockers.Items {
		if group.Check == "U2" {
			groups++
			e.require(group.Total == 2 && group.Title == u.Title && group.Reason == u.Reason,
				"U2-group")
		}
	}
	e.require((mixed && groups == 1) || (!mixed && groups == 0), "U2-group-count")
}

func (e *opEvidence) checkSteps(b opView, u uc.Check, mixed bool) {
	first, next := b.Checklist[0], b.Checklist[1]
	e.require(first.Order == 1 && first.Owner == "operator" && first.Step == "resolve_blockers" &&
		next.Order == 2 && next.Owner == "operator" && next.Step == "extension_path", "steps")
	split := "U2 " + u.Title + " (1 blocked, 1 more to review)"
	e.Split = strings.Count(first.Detail, split) == 1
	e.require(e.Split == mixed, "split")
	if mixed || e.Phase == "wrong" {
		e.require(strings.Count(first.Detail, "U2") == 1 &&
			!strings.Contains(strings.ToLower(first.Detail), uc.NoBlockersFound), "resolution")
	} else {
		e.require(!strings.Contains(first.Detail, "U2"), "physical-resolution")
	}
	cutover := 0
	for _, step := range b.Checklist {
		if step.Step == "cutover" {
			cutover++
			e.require(step.Owner == "operator" &&
				strings.Contains(step.Detail, e.Method+" to PostgreSQL 19"), "method-in-plan")
		}
	}
	e.require(cutover == 1, "cutover-step")
}

func (e *opEvidence) checkItem(b opView, u uc.Check, name, version string, offered []string) {
	var item uc.ExtensionStep
	seen := 0
	for _, step := range b.ExtensionPath.Items {
		if step.Extension == name {
			seen++
			item = step
		}
	}
	if item.Blocker {
		e.Blocked++
	}
	wrong := e.Phase == "wrong"
	patch := name == "astra_patch"
	blocked := patch && !wrong && e.Method != uc.PGUpgrade
	if wrong {
		offered = nil
	}
	e.require(seen == 1 && item.Blocker == blocked && item.InstalledVersion == version &&
		reflect.DeepEqual(item.TargetVersions, offered), name+"-inventory")
	line := name + " " + version + ": " + item.Path
	e.require(strings.Count(b.Checklist[1].Detail, line) == 1, name+"-step")
	if patch {
		e.Patch = item.Path
	} else {
		e.Hstore = item.Path
	}
	rows := 0
	for _, row := range u.Rows {
		if row["extension"] == name {
			rows++
			e.require(row["installed_version"] == version, name+"-source")
			if wrong {
				e.require(row["target"] == "" && row["plan"] == "", name+"-stale")
			} else {
				e.require(row["plan"] == item.Path, name+"-plan")
				if blocked {
					e.require(row["target"] == "no fresh installation available", "patch-target")
				} else if !patch {
					e.require(row["target"] == "offers "+strings.Join(offered, ", "), "offers")
				}
			}
		}
	}
	listed := patch || e.Method != uc.PGUpgrade
	e.require((listed && rows == 1) || (!listed && rows == 0), name+"-rows")
}

func (e *opEvidence) checkAdvice(mixed, wrong bool) {
	e.TypeWarning = strings.Contains(e.Hstore, "A source column needs this extension's type")
	e.require(e.TypeWarning == mixed, "type-warning")
	switch {
	case mixed:
		e.require(e.Blocked == 1 && strings.Contains(e.Patch, "no fresh installation") &&
			strings.Contains(e.Hstore, "prepare a compatible installation before copying") &&
			!strings.Contains(e.Hstore, "carried"), "receiver-advice")
	case wrong:
		e.require(e.Blocked == 0 && e.Patch == "unknown" && e.Hstore == "unknown",
			"unknown-advice")
	default:
		e.require(e.Blocked == 0 && strings.Contains(e.Patch, "1.0--2.0") &&
			strings.Contains(e.Patch, "rehearse") && strings.HasPrefix(e.Hstore, "carried:") &&
			!strings.Contains(e.Patch+e.Hstore, "before copying"), "physical-advice")
	}
}

// Compare the typed payload after independent readback and the real storage time.
func (d opDatabase) matches(t *testing.T, b opView) bool {
	t.Helper()
	const q = `SELECT hash, built_at, brief FROM sage.upgrade_briefs
        WHERE database=$1 AND target_major=19 AND id=$2`
	var hash string
	var at time.Time
	var actual uc.Brief
	err := d.pool.QueryRow(d.ctx, q, d.name, b.ID).Scan(&hash, &at, &actual)
	if err != nil {
		t.Errorf("read stored operator brief %d: %v", b.ID, err)
		return false
	}
	return hash == b.Hash && !at.IsZero() && at.Equal(b.StoredAt) &&
		reflect.DeepEqual(actual, b.Brief)
}

func (s *opTrial) verifyStore(t *testing.T, e *opEvidence, b opView) {
	t.Helper()
	d := s.src
	repeat := e.Phase == "repeat"
	e.Saved, e.Hash, e.Stored = b.ID, b.Hash, b.Stored != nil && *b.Stored
	digest, err := hex.DecodeString(b.Hash)
	e.require(b.StoreError == "" && b.Stored != nil && e.Stored == !repeat &&
		err == nil && len(digest) == 32, "store-result")
	for i, prior := range s.history {
		same := i == 0 && (repeat || e.Phase == "recovered")
		e.require((prior.Hash == b.Hash) == same, "history-hash")
		if same {
			e.require(reflect.DeepEqual(prior.Brief, b.Brief), "content-recovery")
		}
		if repeat {
			e.require(prior.ID == b.ID && prior.StoredAt.Equal(b.StoredAt), "repeat-identity")
		}
		e.require(d.matches(t, prior), "prior-payload")
	}
	if !repeat {
		s.history = append(s.history, b)
	}
	err = d.pool.QueryRow(d.ctx, "SELECT count(*) FROM sage.upgrade_briefs").Scan(&e.History)
	e.require(err == nil && e.History == len(s.history) && int64(e.History) == e.Saved,
		"history-count")
	e.Matched = d.matches(t, b)
}

// Serial transitions exercise one ordered history. Concurrent writes would change this oracle.
// Store concurrency has a separate TestBriefDB_ConcurrentStoreKeepsOneRow in upgradecheck.
func TestPG19OperatorReadback(t *testing.T) {
	primary, src, dst := opDatabases(t)
	opSeed(t, src)
	c := opCatalogRead(t, src, dst)
	empty := opReplay(t, dst, c.value, false)
	c.unchanged(t, src, dst)
	prepared := opReplay(t, dst, c.value, true)
	c.unchanged(t, src, dst)
	trial := opTrial{src: src, dst: dst, catalog: c}
	for _, phase := range []struct{ name, method string }{
		{"logical", uc.Logical},
		{"repeat", uc.Logical},
		{"blue_green", uc.BlueGreen},
		{"physical", uc.PGUpgrade},
		{"wrong", uc.Logical},
		{"recovered", uc.Logical},
	} {
		e := opEvidence{Primary: primary, PG: src.major, SourceID: src.id, PeerID: dst.id,
			Phase: phase.name, Method: phase.method, Empty: empty, Prepared: prepared,
			Value: c.value.color, Errors: []string{}}
		trial.observe(t, &e)
	}
}
