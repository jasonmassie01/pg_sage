package upgradecheck

import (
	"errors"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/pgversion"
)

// Use a primary key too. Once USING INDEX was selected PostgreSQL does
// not fall back to it automatically when a different unique key is dropped.
func TestPG19EvidenceDroppedIdentity(t *testing.T) {
	d := newDB(t, "")
	d.exec(t, "CREATE TABLE public.items(id int PRIMARY KEY, token text NOT NULL)",
		"CREATE UNIQUE INDEX token_key ON public.items(token)",
		"ALTER TABLE public.items REPLICA IDENTITY USING INDEX token_key")
	t.Run("selected", func(t *testing.T) { checkChosenIdentity(t, d, Pass) })
	d.exec(t, "DROP INDEX public.token_key")
	var mode string
	var usable bool
	err := d.pool.QueryRow(d.ctx, `SELECT relreplident::text, EXISTS (
      SELECT 1 FROM pg_catalog.pg_index WHERE indrelid=c.oid AND indisreplident
        AND indisvalid AND indisready AND indislive)
      FROM pg_catalog.pg_class c WHERE c.oid='public.items'::regclass`).Scan(&mode, &usable)
	if err != nil || mode != "i" || usable {
		t.Fatalf("PG%d precondition: mode=%q usable=%t err=%v", d.major, mode, usable, err)
	}
	t.Logf("PG%d retained mode=%s with usable=%t after DROP INDEX", d.major, mode, usable)
	t.Run("dropped", func(t *testing.T) { checkChosenIdentity(t, d, Block) })
	d.exec(t, "ALTER TABLE public.items REPLICA IDENTITY DEFAULT")
	t.Run("restored", func(t *testing.T) { checkChosenIdentity(t, d, Pass) })
}

func checkChosenIdentity(t *testing.T, d liveDB, want Status) {
	t.Helper()
	tx, in := proofInput(t, d)
	for _, method := range []string{BlueGreen, Logical, PGUpgrade} {
		in.target.Method = method
		c, err := checkIdentity(d.ctx, tx, in)
		status := want
		if status == Block && method == PGUpgrade {
			status = Warn
		}
		if err != nil || c.Status != status {
			t.Errorf("%s: got %+v err=%v, want %s", method, c, err, status)
			continue
		}
		if status == Pass {
			if c.Total != 0 || len(c.Rows) != 0 {
				t.Errorf("%s: unexpected evidence %+v", method, c)
			}
			continue
		}
		if c.Total != 1 || len(c.Rows) != 1 || c.Rows[0]["table"] != "public.items" ||
			c.Rows[0]["replica_identity"] != "missing index" ||
			!strings.Contains(c.Reason, "USING INDEX") {
			t.Errorf("%s needs exact missing-index guidance: %+v", method, c)
		}
	}
}

// One isolated member pool. AcquireCount counts distinct target snapshots,
// including the version comparison, without observing other test activity.
func TestPG19EvidenceOneExtensionComparison(t *testing.T) {
	d := newDB(t, "")
	d.exec(t, "CREATE EXTENSION pg_trgm")
	if d.major >= 19 {
		other := newDB(t, "")
		before := other.pool.Stat().AcquireCount()
		opts := BriefOptions{Options: Options{TargetDB: other.pool, TargetDatabase: other.name}}
		_, err := BuildBrief(d.ctx, d.pool, Target{Major: d.major}, opts)
		if !errors.Is(err, ErrInvalidTarget) || other.pool.Stat().AcquireCount() != before {
			t.Fatalf("same-major target read another database, err=%v", err)
		}
		return
	}
	member, name, major, cross := targetMember(t, d)
	if !cross {
		major = 19
	}
	before := member.Stat().AcquireCount()
	opts := BriefOptions{Options: Options{TargetDB: member, TargetDatabase: name}}
	b, err := BuildBrief(d.ctx, d.pool, Target{Major: major, Provider: pgversion.Community}, opts)
	if err != nil || len(b.ExtensionPath.Items) != 1 ||
		b.ExtensionPath.Items[0].Extension != "pg_trgm" {
		t.Fatalf("PG%d target result %+v err=%v", major, b.ExtensionPath, err)
	}
	if n := member.Stat().AcquireCount() - before; n != 1 {
		t.Errorf("PG%d to %d: read comparison member %d times, want one snapshot", d.major, major, n)
	}
	if cross && (b.ExtensionPath.State != SectionKnown || b.ExtensionPath.Items[0].Blocker ||
		len(b.ExtensionPath.Items[0].TargetVersions) == 0) {
		t.Fatalf("available member: %+v", b.ExtensionPath)
	}
	if !cross && (b.ExtensionPath.State != SectionUnknown ||
		b.Blockers.State != SectionUnknown || !strings.Contains(b.ExtensionPath.Reason, "target")) {
		t.Fatalf("wrong-major comparison: %+v %+v", b.ExtensionPath, b.Blockers)
	}
}

func TestPG19EvidenceSlotAndSubscriber(t *testing.T) {
	for _, sub := range []bool{false, true} {
		label := "slot"
		if sub {
			label = "subscriber"
		}
		t.Run(label, func(t *testing.T) {
			d := newDBOn(t, upgradeSlotServer(t), "")
			name := "probe_" + randomSuffix(t)
			if sub {
				name = inertSubscriber(t, d)
			} else {
				createUpgradeSlot(t, d, name)
			}
			c, b := evidenceReplication(t, d)
			checkTransferFacts(t, d.major, c, b, name, sub)
		})
	}
}

func evidenceReplication(t *testing.T, d liveDB) (Check, Brief) {
	t.Helper()
	if d.major >= 19 {
		tx, in := proofInput(t, d)
		c, err := runOne(d.ctx, tx, check{"U3", "replication", checkReplication}, in)
		if err != nil {
			t.Fatalf("PG19 catalog control: %v", err)
		}
		return c, newBrief(truthReport(c, PGUpgrade), briefFacts{}, BriefOptions{})
	}
	target := Target{Major: 19, Provider: pgversion.Community}
	if d.major == 17 {
		target.Major = 18
	}
	rep, err := Run(d.ctx, d.pool, target, Options{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	b, err := BuildBrief(d.ctx, d.pool, target, BriefOptions{})
	if err != nil {
		t.Fatalf("BuildBrief: %v", err)
	}
	return mustCheck(t, rep, "U3"), b
}

func checkTransferFacts(t *testing.T, source int, c Check, b Brief, name string, sub bool) {
	t.Helper()
	sp := b.SlotPlan
	if c.Total != 1 || len(sp.Items) != 1 || sp.Items[0].Name != name {
		t.Fatalf("expected a single %s, got %+v and %+v", name, c, sp)
	}
	if source < 17 {
		if (!sub && c.Status != Block) || (sub && c.Status != Warn) {
			t.Fatalf("lost legacy transfer constraints: %+v", c)
		}
		return
	}
	step := sp.Items[0].Step
	if c.Status != Unknown || sp.State != SectionUnknown || b.Blockers.State != SectionUnknown ||
		strings.Contains(step, "carried by pg_upgrade") {
		t.Errorf("unverified PG%d to %d transfer: %+v %+v", source, b.Target.Major, c, sp)
	}
	if sub {
		if !strings.Contains(c.Reason, "pg_subscription_rel") ||
			!strings.Contains(c.Reason, "pg_replication_origin") ||
			!strings.Contains(c.Reason, "max_active_replication_origins") ||
			!strings.Contains(step, "disabled") || strings.Contains(step, "resume") ||
			strings.Contains(c.Reason, "max_replication_slots") {
			t.Errorf("subscriber needs sync and origin evidence only: %+v %+v", c, sp)
		}
		return
	}
	if !strings.Contains(c.Reason, "max_replication_slots") ||
		!strings.Contains(c.Reason, "wal_level") ||
		!strings.Contains(c.Reason, "output_plugin_libraries") ||
		!strings.Contains(step, "output_plugin_libraries") ||
		(b.Target.Major == 18 && (!strings.Contains(step, "wal_level=logical") ||
			!strings.Contains(step, "if available"))) {
		t.Errorf("slot requirements for %d: %+v %+v", b.Target.Major, c, sp)
	}
}
