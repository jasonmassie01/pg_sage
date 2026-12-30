package analyzer

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/notify"
	"github.com/pg-sage/sidecar/internal/testdb"
	"github.com/pg-sage/sidecar/internal/testsupport/subfixture"
)

// The subscriber, finding store, control store and dispatcher are real.
// Inject the counter readings and capture only the last transport call.
type routeRecorder struct {
	mu    sync.Mutex
	calls []notify.Event
}

func (*routeRecorder) Type() string { return "teams" }

func (r *routeRecorder) Send(_ context.Context, _ notify.Channel, e notify.Event) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, e)
	return nil
}

type routeStores struct {
	source  *signalHistory
	control *pgxpool.Pool
	sub     collector.SubscriptionInfo
	sink    *routeRecorder
}

func newRouteStores(t *testing.T) *routeStores {
	t.Helper()
	return routeWithSource(t, newInventoryHistory(t))
}

// A PG15 logical slot needs a consistent snapshot. An unrelated writer in
// another database can hold that up past the subscriber setup deadline.
func newResetRouteStores(t *testing.T) *routeStores {
	t.Helper()
	dsn := testdb.Exclusive(t, "create the PG15 logical slot without unrelated open writers")
	r := routeWithSource(t, inventoryHistoryOn(t, dsn))
	subfixture.PrimeSubscriptionReset(t, r.source.a.pool, r.sub.OID)
	return r
}

func routeWithSource(t *testing.T, h *signalHistory) *routeStores {
	t.Helper()
	control := newInventoryHistory(t).a.pool
	mustExec(t, h.a.pool, `CREATE SUBSCRIPTION orders CONNECTION ''
        PUBLICATION not_connected WITH (connect=false, create_slot=false,
        enabled=false, copy_data=false, slot_name=NONE)`)
	t.Cleanup(func() { mustExec(t, h.a.pool, "DROP SUBSCRIPTION orders") })
	var oid uint32
	err := h.a.pool.QueryRow(t.Context(), `SELECT oid FROM pg_catalog.pg_subscription
        WHERE subname='orders' AND subdbid=(SELECT oid FROM pg_catalog.pg_database
          WHERE datname=current_database())`).Scan(&oid)
	if err != nil || oid == 0 {
		t.Fatalf("read local subscription: %d %v", oid, err)
	}
	r := &routeStores{source: h, control: control, sub: signalCritical(t, oid), sink: &routeRecorder{}}
	r.channel(t, "first")
	return r
}

func (r *routeStores) channel(t *testing.T, name string) {
	t.Helper()
	mustExec(t, r.control, `WITH c AS (
        INSERT INTO sage.notification_channels(name,type,config,enabled)
        VALUES ($1,'teams','{}',true) RETURNING id)
        INSERT INTO sage.notification_rules(channel_id,event,min_severity,enabled)
        SELECT id,'finding_opened','info',true FROM c`, name)
}

func (r *routeStores) restart(t *testing.T) (*signalHistory, *notify.Dispatcher) {
	t.Helper()
	h := inventoryWriter(r.source.a.pool, 500)
	store := notify.NewPoolStore(r.control, nil)
	d := notify.NewDispatcherWithStore(store, noopLog)
	d.RegisterSender(r.sink)
	d.UseOutbox(store)
	d.BindSubscriptionFindings(t.Context(), "orders", h.a.pool)
	h.a.WithDispatcher(d)
	return h, d
}

func (r *routeStores) drain(t *testing.T, d *notify.Dispatcher, want int) {
	t.Helper()
	got, err := d.DrainOutbox(t.Context())
	if err != nil || got.Sent != want || got.Retried+got.Failed != 0 {
		t.Fatalf("control drain: %+v %v, want %d deliveries", got, err, want)
	}
	for _, e := range r.sink.calls {
		if e.Data["database"] != "orders" || e.Data["object"] != subscriptionKey(r.sub) ||
			strings.Contains(e.Body, "ALTER SUBSCRIPTION") {
			t.Fatalf("wrong destination, identity or message: %+v", e)
		}
	}
}

// Queue processing does not wait for the end of the analyzer cycle. Drive
// the worker between the two commits so this cannot pass by good timing.
func TestSubscriptionRouteGapAtRestart(t *testing.T) {
	for _, gap := range []string{"missing", "reset", "failed write"} {
		t.Run(gap, func(t *testing.T) {
			r := newRouteStores(t)
			interruptSubscription(t, stageInventory(t, r.source, 1, r.sub))
			h, d := r.restart(t)
			s := r.sub
			switch gap {
			case "missing":
				s.ApplyErrorCount = nil
			case "reset":
				s.ApplyErrorCount = i64(0)
			case "failed write":
				mustExec(t, h.a.pool, `ALTER TABLE sage.findings
                    ADD CONSTRAINT reject_update CHECK (false) NOT VALID`)
			}
			v := stageInventory(t, h, 2, s)
			published, write, filter := h.a.persistFindings(t.Context(), v.all)
			if filter != nil || (write != nil) != (gap == "failed write") {
				t.Fatalf("unexpected write and filter errors: %v %v", write, filter)
			}
			r.drain(t, d, 0)
			checkNoticeCount(t, h, 1)
			if gap == "failed write" {
				mustExec(t, h.a.pool, "ALTER TABLE sage.findings DROP CONSTRAINT reject_update")
			}
			if err := h.a.reconcileSubscriptions(t.Context(), published, v.cats, true); err != nil {
				t.Fatal(err)
			}
			stageInventory(t, h, 3, r.sub).commit(t)
			r.drain(t, d, 1)
			checkNoticeCount(t, h, 0)
			if len(r.sink.calls) != 1 || r.sink.calls[0].Resolve {
				t.Fatalf("confirmed evidence did not recover one page: %+v", r.sink.calls)
			}
		})
	}
}

func TestSubscriptionRoutePartialSchedule(t *testing.T) {
	r := newRouteStores(t)
	r.channel(t, "second")
	mustExec(t, r.control, `CREATE FUNCTION public.refuse_second() RETURNS trigger
        LANGUAGE plpgsql AS $$ BEGIN
        IF EXISTS(SELECT 1 FROM sage.notification_channels
             WHERE id=NEW.channel_id AND name='second') THEN
             RAISE EXCEPTION 'channel unavailable';
        END IF;
        RETURN NEW;
        END $$;
        CREATE TRIGGER refusal BEFORE INSERT ON sage.notification_outbox
        FOR EACH ROW EXECUTE FUNCTION public.refuse_second()`)
	h, d := r.restart(t)
	v := stageInventory(t, h, 1, r.sub)
	err := h.a.finalizeCycle(t.Context(), v.all, v.cats)
	if err == nil || !strings.Contains(err.Error(), "refused on 1") {
		t.Fatalf("expected one unavailable route: %v", err)
	}
	checkNoticeCount(t, h, 1)
	r.drain(t, d, 1)
	var first string
	err = h.a.pool.QueryRow(t.Context(), `SELECT accepted_channels::text
        FROM sage.subscription_notice`).Scan(&first)
	if err != nil || first == "{}" {
		t.Fatalf("partial schedule was not saved: %s %v", first, err)
	}
	mustExec(t, r.control, "DROP TRIGGER refusal ON sage.notification_outbox")
	next, d2 := r.restart(t)
	stageInventory(t, next, 2, r.sub).commit(t)
	r.drain(t, d2, 1)
	checkNoticeCount(t, h, 0)
	stageInventory(t, next, 3, r.sub).commit(t)
	r.drain(t, d2, 0)
	stageInventory(t, next, 4).commit(t)
	r.drain(t, d2, 2)
	if len(r.sink.calls) != 4 {
		t.Fatalf("wanted two openings and two closures: %+v", r.sink.calls)
	}
	for _, e := range r.sink.calls[2:] {
		if !e.Resolve || e.Data["resolution"] != notify.IdentityRetired {
			t.Fatalf("retirement reported as recovery: %+v", e)
		}
	}
}
