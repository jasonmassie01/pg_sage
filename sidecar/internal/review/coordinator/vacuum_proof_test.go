package coordinator

import (
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
)

// This comparison is stateless. Concurrency and database scope use PostgreSQL
// in vacuum_proof_db_test.go. These cases cover long-lived cluster histories
// a newly started disposable server cannot legitimately produce.
func proofInputs() (vacuumHistory, vacuumReading) {
	stamp := time.Date(2026, 10, 7, 18, 20, 0, 0, time.FixedZone("India", 19800))
	h := vacuumHistory{oid: 72567, schema: "PRIVATE", table: "SECRET", last: stamp, peak: 12000,
		epoch: stamp.Add(-100 * time.Hour)}
	r := vacuumReading{at: stamp.Add(time.Hour), epoch: h.epoch, identity: true, stats: true,
		dead: 3200, tuples: 10000, base: 50, scale: 0.2, automatic: true}
	return h, r
}

func TestVacuumProofThresholdAndProgress(t *testing.T) {
	h, r := proofInputs()
	yes, no := true, false
	swept := h.last.Add(15 * time.Minute)
	scenarios := []struct {
		dead            int64
		active, blocked *bool
		last            *time.Time
		want            string
	}{
		{2051, nil, nil, nil, "current_pressure"},
		{2050, &no, nil, nil, "below_threshold"},
		{0, &no, nil, nil, "below_threshold"},
		{0, &no, nil, &h.last, "below_threshold"},
		{0, &no, nil, &swept, "resolved_since"},
		{2051, &no, nil, &swept, "current_pressure"},
		{2051, &yes, nil, nil, "active"},
		{0, &yes, &no, &swept, "active"},
		{0, &yes, &yes, nil, "blocked"},
	}
	for _, tc := range scenarios {
		r.dead, r.active, r.wait, r.lastVacuum = tc.dead, tc.active, tc.blocked, tc.last
		c := assessVacuum(h, r)
		if c.State != tc.want || c.Detail == "" || c.Threshold == nil || *c.Threshold != 2050 ||
			c.DeadRows == nil || *c.DeadRows != tc.dead || c.Base == nil || *c.Base != 50 ||
			c.Scale == nil || *c.Scale != 0.2 || c.Automatic == nil || !*c.Automatic ||
			!c.ObservedAt.Equal(r.at) || !c.HistoryAt.Equal(h.last) ||
			c.ObservedAt.Location() != time.UTC || c.HistoryAt.Location() != time.UTC ||
			!reflect.DeepEqual(c.Active, r.active) || !reflect.DeepEqual(c.WaitingForLock, r.wait) {
			t.Fatalf("scenario %+v gave %+v", tc, c)
		}
		cleanCheck(t, c)
	}
}

func cleanCheck(t *testing.T, c *VacuumCheck) {
	t.Helper()
	doc, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"PRIVATE", "SECRET", "72567", "relid", "pid", "ALTER ", "VACUUM "} {
		if strings.Contains(string(doc), bad) {
			t.Fatalf("unsafe current evidence %s", doc)
		}
	}
}

func TestVacuumProofUnknownCountersAndResets(t *testing.T) {
	cases := []struct {
		state string
		edit  func(*vacuumReading)
	}{
		{"changed_identity", func(r *vacuumReading) { r.identity = false }},
		{"changed_epoch", func(r *vacuumReading) { r.epoch = r.epoch.Add(time.Hour) }},
		{"unknown", func(r *vacuumReading) { r.epoch = time.Time{} }},
		{"unknown", func(r *vacuumReading) { r.stats = false }},
		{"unknown", func(r *vacuumReading) { r.dead = -1 }},
		{"unknown", func(r *vacuumReading) { r.scale = math.NaN() }},
		{"unknown", func(r *vacuumReading) { r.tuples = math.Inf(1) }},
		{"unknown", func(r *vacuumReading) { r.base = -1 }},
		{"unknown", func(r *vacuumReading) { r.at = r.at.Add(-time.Hour) }},
		{"unknown", func(r *vacuumReading) { r.at = r.at.Add(48 * time.Hour) }},
		{"unknown", func(r *vacuumReading) { v := r.at.Add(1); r.lastVacuum = &v }},
	}
	for n, item := range cases {
		h, r := proofInputs()
		item.edit(&r)
		c := assessVacuum(h, r)
		if c.State != item.state || c.Detail == "" || c.Threshold != nil || c.DeadRows != nil ||
			c.Active != nil || c.LastVacuumAt != nil {
			t.Fatalf("case %d crossed invalid boundary %+v", n, c)
		}
		cleanCheck(t, c)
	}
}

func TestVacuumProofCapDisabledAndRounding(t *testing.T) {
	h, r := proofInputs()
	limit := int64(300)
	r.maxThreshold = &limit
	r.automatic = false
	r.dead = 301
	c := assessVacuum(h, r)
	if c.State != "current_pressure" || c.Threshold == nil || *c.Threshold != 300 ||
		c.MaxThreshold == nil || *c.MaxThreshold != 300 || c.Automatic == nil || *c.Automatic ||
		!strings.Contains(strings.ToLower(c.Detail), "disabled") {
		t.Fatalf("server or table override %+v", c)
	}
	limit = -1
	c = assessVacuum(h, r)
	if c.State != "below_threshold" || *c.Threshold != 2050 || *c.MaxThreshold != -1 {
		t.Fatalf("disabled cap %+v", c)
	}
	limit = -2
	if c = assessVacuum(h, r); c.State != "unknown" || c.Threshold != nil {
		t.Fatalf("bad cap %+v", c)
	}
	r.maxThreshold = nil
	// PostgreSQL compares both operands as float4, so adding one here rounds away.
	r.tuples, r.base, r.scale, r.dead = 16777216, 0, 1, 16777217
	c = assessVacuum(h, r)
	if c.State != "below_threshold" || *c.Threshold != 16777216 || c.MaxThreshold != nil {
		t.Fatalf("float4 boundary %+v", c)
	}
	r.tuples, r.base, r.dead = -1, 10, 20
	if c = assessVacuum(h, r); c.State != "current_pressure" || *c.Threshold != 10 {
		t.Fatalf("never counted table %+v", c)
	}
}

func TestVacuumProofNoNewFieldsForOldStages(t *testing.T) {
	old := `{"topic":"vacuum_debt","state":"rising","evidence":"table/av/key",
        "values":{"last_dead_rows":540}}`
	var s Signal
	err := json.Unmarshal([]byte(old), &s)
	if err != nil || s.State != "rising" || s.Current != nil || s.Values["last_dead_rows"] != 540 {
		t.Fatalf("legacy receipt %+v %v", s, err)
	}
	raw, err := json.Marshal(s)
	if err != nil || strings.Contains(string(raw), "current") {
		t.Fatalf("fabricated current state %s %v", raw, err)
	}
}
