package analyzer

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/notify"
	"github.com/pg-sage/sidecar/internal/testdb"
)

// Each stage runs in a new copy of this binary, including its normal TestMain.
// The controller alone owns the experiment database. No process survives into
// the next stage. The only interleaving is a drain between persist and reconcile.
func TestSubscriptionWorkerRestart(t *testing.T) {
	if args := flag.Args(); len(args) > 0 && args[0] == "subscription-worker" {
		runSubscriptionWorker(t, args)
		return
	}
	for _, scenario := range []string{"quiet", "current", "retired"} {
		t.Run(scenario, func(t *testing.T) {
			p := newInventoryHistory(t).a.pool
			prepareRestartFixture(t, p)
			if scenario == "quiet" {
				restartQuiet(t, p)
				return
			}
			restartQueued(t, p, scenario)
		})
	}
}

func prepareRestartFixture(t *testing.T, p *pgxpool.Pool) {
	t.Helper()
	// Disconnected catalog identity only. No publisher, slot or replication worker.
	mustExec(t, p, `CREATE SUBSCRIPTION orders CONNECTION ''
	    PUBLICATION not_connected WITH (connect=false, create_slot=false,
	    enabled=false, copy_data=false, slot_name=NONE)`)
	t.Cleanup(func() { mustExec(t, p, "DROP SUBSCRIPTION IF EXISTS orders") })
	mustExec(t, p, `CREATE TABLE public.restart_receipt (
	    phase text PRIMARY KEY, worker integer UNIQUE, backend integer UNIQUE,
	    subid oid, finding bigint, created timestamptz, openings integer,
	    reminders integer, closures integer)`)
	r := routeStores{control: p}
	r.channel(t, "restart")
	var version int
	err := p.QueryRow(t.Context(), "SELECT current_setting('server_version_num')::int").
		Scan(&version)
	if err != nil || version < 140000 {
		t.Fatalf("read fixture version: %d, %v", version, err)
	}
	t.Logf("PostgreSQL %d, injected split counters, disconnected subscription", version)
}

type restartGeneration struct {
	oid     uint32
	id      int64
	created time.Time
}

type restartSends struct{ openings, reminders, closures int }

func restartPhase(t *testing.T, p *pgxpool.Pool, phase string,
	want restartSends) restartGeneration {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), self, "-test.run=^TestSubscriptionWorkerRestart$",
		"subscription-worker", phase, p.Config().ConnConfig.Database)
	// Never echo subprocess output. The receipt contains only numeric fixture facts.
	if err := cmd.Run(); err != nil {
		var notices, queued, sent int
		read := p.QueryRow(t.Context(), `SELECT
		    (SELECT count(*) FROM sage.subscription_notice),
		    (SELECT count(*) FROM sage.notification_outbox),
		    (SELECT count(*) FROM sage.notification_outbox WHERE status='sent')`).
			Scan(&notices, &queued, &sent)
		t.Fatalf("worker %s failed: %v, notices=%d queue=%d sent=%d read=%v",
			phase, err, notices, queued, sent, read)
	}
	var g restartGeneration
	var got restartSends
	var backend int
	err = p.QueryRow(t.Context(), `SELECT backend, subid, finding, created,
	    openings, reminders, closures FROM public.restart_receipt
	    WHERE phase=$1 AND worker=$2`, phase, cmd.Process.Pid).
		Scan(&backend, &g.oid, &g.id, &g.created, &got.openings, &got.reminders, &got.closures)
	t.Logf("%s pid=%d backend=%d oid=%d finding=%d created=%s sends=%+v",
		phase, cmd.Process.Pid, backend, g.oid, g.id, g.created.UTC().Format(time.RFC3339Nano), got)
	if err != nil || cmd.Process.Pid == os.Getpid() || backend <= 0 || g.oid == 0 ||
		g.id <= 0 || g.created.IsZero() || got != want {
		t.Fatalf("invalid restart receipt for %s, want sends=%+v: %v", phase, want, err)
	}
	return g
}

func runSubscriptionWorker(t *testing.T, args []string) {
	t.Helper()
	// Only the parent's testdb.CreateDatabase("signal_inventory") is eligible.
	pattern := fmt.Sprintf("^pgsage_x_signal_inventory_%d_[0-9a-f]{8}$", os.Getppid())
	if len(args) != 3 || !regexp.MustCompile(pattern).MatchString(args[2]) {
		t.Fatal("missing parent fixture")
	}
	p := dbPool(t, testdb.Pool(t), args[2])
	var oid uint32
	err := p.QueryRow(t.Context(), `SELECT oid FROM pg_catalog.pg_subscription
	    WHERE subname='orders' AND NOT subenabled AND subslotname IS NULL
	    AND subdbid=(SELECT oid FROM pg_catalog.pg_database WHERE datname=current_database())`).
		Scan(&oid)
	if err != nil || oid == 0 {
		t.Fatal("missing offline subscriber")
	}
	r := &routeStores{source: inventoryWriter(p, 500), control: p,
		sub: signalCritical(t, oid), sink: &routeRecorder{}}
	h, d := r.restart(t)
	phase := args[1]
	checkWorkerPredecessor(t, p, oid, phase)
	performRestartPhase(t, r, h, d, phase)
	sent := captureRestartSends(t, r)
	mustExec(t, p, `INSERT INTO public.restart_receipt
	    SELECT $1,$2,pg_backend_pid(),$3,id,created_at,$4,$5,$6
	    FROM sage.findings WHERE category='subscription_errors' AND object_identifier=$7`,
		phase, os.Getpid(), oid, sent.openings, sent.reminders, sent.closures, subscriptionKey(r.sub))
}

func checkWorkerPredecessor(t *testing.T, p *pgxpool.Pool, oid uint32, phase string) {
	t.Helper()
	if phase == "warning" || phase == "critical" {
		return
	}
	g := restartGeneration{oid: oid}
	err := p.QueryRow(t.Context(), `SELECT finding, created FROM public.restart_receipt
	    WHERE phase IN ('warning','critical') AND subid=$1`, oid).Scan(&g.id, &g.created)
	if err != nil {
		t.Fatal("worker could not read its predecessor's receipt")
	}
	switch phase {
	case "quiet":
		g.checkIncident(t, p, "warning", "open", 1)
	case "gap", "confirm":
		g.checkIncident(t, p, "critical", "open", 1)
	case "current", "retired":
		g.checkIncident(t, p, "critical", "open", 2)
		g.checkQueued(t, p)
	}
}

// The enabled reading in the quiet case is synthetic. In the transport control
// and retirement cases, enabled=false and severity=critical match the catalog.
func restartReading(t *testing.T, oid uint32, enabled bool, seq int64) collector.SubscriptionInfo {
	s := signalSub(t, "orders", oid, 0)
	s.SyncErrorCount, s.SyncTableErrorCount, s.SyncSeqErrorCount = nil, i64(0), i64(seq)
	if !enabled {
		s.Enabled, s.WorkerPID, s.LatestEndTime = false, nil, nil
	}
	return s
}

func performRestartPhase(t *testing.T, r *routeStores, h *signalHistory,
	d *notify.Dispatcher, phase string) {
	t.Helper()
	oid := r.sub.OID
	switch phase {
	case "warning", "critical":
		enabled := phase == "warning"
		stageInventory(t, h, 1, restartReading(t, oid, enabled, 0)).commit(t)
		interruptSubscription(t, stageInventory(t, h, 2, restartReading(t, oid, enabled, 1)))
	case "quiet", "gap":
		s := restartReading(t, oid, phase == "quiet", 1)
		if phase == "gap" {
			s.SyncSeqErrorCount = nil
		}
		v := stageInventory(t, h, 3, s)
		published, write, filter := h.a.persistFindings(t.Context(), v.all)
		if write != nil || filter != nil || len(published) != 0 {
			t.Fatalf("unexpected first reading after restart: %v %v", write, filter)
		}
		// A real outbox worker can drain before the analyzer commits clearance.
		drainRestartQueue(t, d, notify.DrainResult{})
		checkNoticeCount(t, h, 1)
		if err := h.a.reconcileSubscriptions(t.Context(), published, v.cats, true); err != nil {
			t.Fatal(err)
		}
		if phase == "quiet" {
			stageInventory(t, h, 4, s).commit(t)
			drainRestartQueue(t, d, notify.DrainResult{})
		}
	case "confirm":
		stageInventory(t, h, 4, restartReading(t, oid, false, 2)).commit(t)
	case "current", "retired":
		if phase == "retired" {
			mustExec(t, r.control, "DROP SUBSCRIPTION orders")
			stageInventory(t, h, 5).commit(t)
		}
		drainRestartQueue(t, d, notify.DrainResult{Sent: 1})
		drainRestartQueue(t, d, notify.DrainResult{})
		checkRestartRepeat(t, r.control, d, phase == "current")
	default:
		t.Fatal("unexpected worker phase")
	}
}

func drainRestartQueue(t *testing.T, d *notify.Dispatcher, want notify.DrainResult) {
	t.Helper()
	got, err := d.DrainOutbox(t.Context())
	if err != nil || got != want {
		t.Fatalf("worker drain: %+v want %+v: %v", got, want, err)
	}
}

func checkRestartRepeat(t *testing.T, p *pgxpool.Pool, d *notify.Dispatcher, current bool) {
	t.Helper()
	// Bring the route past an explicit four-hour repeat without waiting or
	// changing source freshness, open status, queue payload or delivery state.
	policy, warnings := notify.NewAlertPolicy(0, map[string]int{"critical": 240}, "", "", "")
	if len(warnings) != 0 {
		t.Fatalf("repeat configuration: %v", warnings)
	}
	d.SetAlertPolicy(policy)
	tag, err := p.Exec(t.Context(), `UPDATE sage.notification_state
	    SET first_sent_at=first_sent_at-interval '5 hours',
	        last_sent_at=last_sent_at-interval '5 hours' WHERE database='orders'`)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("expected one route to advance: %v", err)
	}
	want := notify.DrainResult{}
	if current {
		want = notify.DrainResult{Sent: 1, Reminders: 1}
	}
	drainRestartQueue(t, d, want)
	drainRestartQueue(t, d, notify.DrainResult{})
}

func captureRestartSends(t *testing.T, r *routeStores) restartSends {
	t.Helper()
	var sent restartSends
	for _, e := range r.sink.calls {
		if e.Data["database"] != "orders" || e.Data["object"] != subscriptionKey(r.sub) ||
			e.Data["category"] != "subscription_errors" || e.Severity != "critical" ||
			strings.Contains(e.Body, "ALTER SUBSCRIPTION") {
			t.Fatal("unexpected alert source, severity or content")
		}
		switch {
		case e.Type == "finding_resolved" && e.Resolve &&
			e.Data["resolution"] == notify.IdentityRetired && strings.Contains(e.Body, "unverified"):
			sent.closures++
		case e.Type == "finding_opened" && !e.Resolve && e.Card != nil:
			if e.Data["reminder"] == true {
				sent.reminders++
			} else {
				sent.openings++
			}
		default:
			t.Fatal("unexpected transport call")
		}
	}
	return sent
}

func restartQuiet(t *testing.T, p *pgxpool.Pool) {
	t.Helper()
	g := restartPhase(t, p, "warning", restartSends{})
	g.checkIncident(t, p, "warning", "open", 1)
	g.checkPending(t, p)
	g.checkUnqueued(t, p, 1)
	g.same(t, restartPhase(t, p, "quiet", restartSends{}))
	g.checkIncident(t, p, "warning", "resolved", 1)
	g.checkUnqueued(t, p, 0)
}

func restartQueued(t *testing.T, p *pgxpool.Pool, scenario string) {
	t.Helper()
	g := restartPhase(t, p, "critical", restartSends{})
	g.checkIncident(t, p, "critical", "open", 1)
	g.checkPending(t, p)
	g.checkUnqueued(t, p, 1)
	g.same(t, restartPhase(t, p, "gap", restartSends{}))
	g.checkIncident(t, p, "critical", "open", 1)
	g.checkPending(t, p)
	g.checkUnqueued(t, p, 1)
	g.same(t, restartPhase(t, p, "confirm", restartSends{}))
	g.checkIncident(t, p, "critical", "open", 2)
	entry := g.checkQueued(t, p)
	if scenario == "current" {
		want := restartSends{openings: 1, reminders: 1}
		g.same(t, restartPhase(t, p, scenario, want))
		g.checkIncident(t, p, "critical", "open", 2)
		g.checkOutcome(t, p, entry, false)
		return
	}
	g.same(t, restartPhase(t, p, scenario, restartSends{closures: 1}))
	g.checkIncident(t, p, "critical", "resolved", 2)
	g.checkOutcome(t, p, entry, true)
}

func (g restartGeneration) same(t *testing.T, next restartGeneration) {
	t.Helper()
	if g.id != next.id || g.oid != next.oid || !g.created.Equal(next.created) {
		t.Fatalf("worker changed incident generation from %+v to %+v", g, next)
	}
}

// The second sequence increment must use the first as its predecessor. A
// fresh baseline or a reset to zero would give a missing or doubled delta.
func (g restartGeneration) checkIncident(t *testing.T, p *pgxpool.Pool,
	severity, status string, total int) {
	t.Helper()
	var valid bool
	err := p.QueryRow(t.Context(), `SELECT count(*)=1 AND bool_and(
	    id=$1 AND created_at=$2 AND object_identifier='subscription-oid:'||$3::oid::text
	    AND (detail->>'subscription_oid')::oid=$3 AND severity=$4 AND status=$5
	    AND (resolved_at IS NOT NULL)=(status='resolved') AND occurrence_count=$6::int
	    AND detail->>'sync_seq_error_count'=$6::int::text
	    AND detail @> '{"sync_seq_error_count_delta":1,"sync_table_error_count_delta":0,
	        "apply_error_count_delta":0,"error_count_delta":1}'::jsonb
	    AND COALESCE(detail->>'resolution','')=CASE
	        WHEN status='resolved' AND severity='critical' THEN 'identity_retired' ELSE '' END)
	    FROM sage.findings WHERE category='subscription_errors'`,
		g.id, g.created, g.oid, severity, status, total).Scan(&valid)
	if err != nil || !valid {
		t.Fatalf("missing %s %s incident with sequence count %d: %v", status, severity, total, err)
	}
	var rows, observed int
	err = p.QueryRow(t.Context(), `SELECT count(*), COALESCE(max(sequence_count),0)
	    FROM sage.subscription_observation
	    WHERE subscription_oid=$1 AND apply_count=0 AND table_count=0`, g.oid).
		Scan(&rows, &observed)
	wantRows := 1
	if severity == "critical" && status == "resolved" {
		wantRows, total = 0, 0
	}
	if err != nil || rows != wantRows || observed != total {
		t.Fatalf("durable observations=%d sequence=%d, want %d/%d: %v",
			rows, observed, wantRows, total, err)
	}
	t.Logf("finding=%d %s %s sequence_delta=1 observations=%d sequence=%d",
		g.id, severity, status, rows, observed)
}

func (g restartGeneration) checkPending(t *testing.T, p *pgxpool.Pool) {
	t.Helper()
	var valid bool
	err := p.QueryRow(t.Context(), `SELECT EXISTS(
	    SELECT FROM sage.subscription_notice n JOIN sage.findings f
	    ON n.finding_id=f.id AND n.finding_created_at=f.created_at
	    AND n.object_identifier=f.object_identifier AND n.severity=f.severity
	    AND n.category=f.category WHERE f.id=$1 AND f.created_at=$2
	    AND n.database_name='orders' AND NOT n.closing AND n.attempt=0)`,
		g.id, g.created).Scan(&valid)
	if err != nil || !valid {
		t.Fatalf("unreleased opening for finding %d missing or claimed: %v", g.id, err)
	}
}

func (g restartGeneration) checkUnqueued(t *testing.T, p *pgxpool.Pool, want int) {
	t.Helper()
	var notices, queued, routes int
	err := p.QueryRow(t.Context(), `SELECT
	    (SELECT count(*) FROM sage.subscription_notice),
	    (SELECT count(*) FROM sage.notification_outbox),
	    (SELECT count(*) FROM sage.notification_state)`).Scan(&notices, &queued, &routes)
	if err != nil || notices != want || queued != 0 || routes != 0 {
		t.Fatalf("finding %d notices=%d want=%d queue=%d routes=%d: %v",
			g.id, notices, want, queued, routes, err)
	}
}

func (g restartGeneration) checkQueued(t *testing.T, p *pgxpool.Pool) int64 {
	t.Helper()
	var id int64
	err := p.QueryRow(t.Context(), `SELECT q.id FROM sage.notification_outbox q
	    JOIN sage.notification_state s USING(database,dedup_key,channel_id)
	    WHERE q.database='orders' AND q.event='finding_opened' AND q.status='pending'
	    AND q.attempts=0 AND s.open AND s.severity='critical' AND s.reminders=0
	    AND q.payload->>'severity'=s.severity
	    AND q.payload->'data'->>'object'='subscription-oid:'||$1::oid::text
	    AND q.payload->'data'->>'finding_id'=$2::bigint::text
	    AND (q.payload->'data'->>'finding_created_at')::timestamptz=$3
	    AND NOT EXISTS(SELECT FROM sage.subscription_notice)
	    AND (SELECT count(*) FROM sage.notification_outbox)=1
	    AND (SELECT count(*) FROM sage.notification_state)=1`, g.oid, g.id, g.created).Scan(&id)
	if err != nil || id <= 0 {
		t.Fatalf("expected one queued critical opening for finding %d: %v", g.id, err)
	}
	t.Logf("finding=%d queued entry=%d, route open, sends=0", g.id, id)
	return id
}

func (g restartGeneration) checkOutcome(t *testing.T, p *pgxpool.Pool,
	entry int64, retired bool) {
	t.Helper()
	var valid bool
	err := p.QueryRow(t.Context(), `SELECT
	    (SELECT count(*) FROM sage.notification_outbox)=2
	    AND NOT EXISTS(SELECT FROM sage.subscription_notice)
	    AND EXISTS(SELECT FROM sage.notification_state WHERE database='orders'
	        AND open<>$2::boolean AND (resolved_at IS NOT NULL)=$2
	        AND reminders=CASE WHEN $2 THEN 0 ELSE 1 END)
	    AND EXISTS(SELECT FROM sage.notification_outbox WHERE id=$1
	        AND status=CASE WHEN $2 THEN 'cancelled' ELSE 'sent' END
	        AND attempts=CASE WHEN $2 THEN 0 ELSE 1 END)
	    AND EXISTS(SELECT FROM sage.notification_outbox WHERE id<>$1
	        AND status='sent' AND attempts=1 AND CASE WHEN $2
	        THEN event='finding_resolved' AND payload->'data'->>'resolution'='identity_retired'
	        ELSE event='finding_opened' AND payload->'data'->>'reminder'='true' END)
	    AND (NOT EXISTS(SELECT FROM pg_catalog.pg_subscription WHERE oid=$3))=$2`,
		entry, retired, g.oid).Scan(&valid)
	if err != nil || !valid {
		t.Fatalf("incorrect queue or repeat state after retirement=%t: %v", retired, err)
	}
	t.Logf("entry=%d retired=%t, checked transport and route after repeat deadline", entry, retired)
}
