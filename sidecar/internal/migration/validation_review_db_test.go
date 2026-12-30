//go:build cgo && integration

package migration

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/catalogread"
)

const validateOrder = "ALTER TABLE g7_orders.orders VALIDATE CONSTRAINT paid"

type reviewWire struct {
	State  string
	Proof  string
	Column string
	Target string
	Bytes  int64
}

func validationOrders(t *testing.T) (*pgxpool.Pool, int) {
	t.Helper()
	pool, ctx := requireDB(t)
	var version int
	versionSQL := "SELECT current_setting('server_version_num')::int"
	if err := pool.QueryRow(ctx, versionSQL).Scan(&version); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(ctx, "DROP SCHEMA g7_orders CASCADE"); err != nil {
			t.Error(err)
		}
	})
	mustExecAll(t, ctx, pool,
		"CREATE SCHEMA g7_orders",
		"CREATE TABLE g7_orders.orders (id int PRIMARY KEY, amount int)",
		"INSERT INTO g7_orders.orders VALUES (1,3),(2,NULL)",
		"CREATE TABLE g7_orders.other (amount int CHECK (amount > 0))",
		"ALTER TABLE g7_orders.other ADD CONSTRAINT paid CHECK (amount >= 0) NOT VALID")
	return pool, version
}

func validationWire(t *testing.T, rep Report) *reviewWire {
	t.Helper()
	if len(rep.Statements) == 0 || rep.Verdict == VerdictSafe {
		t.Fatalf("lost the validation warning: %+v", rep)
	}
	data, err := json.Marshal(rep.Statements[0])
	if err != nil {
		t.Fatal(err)
	}
	var row struct{ Validation *reviewWire }
	if err := json.Unmarshal(data, &row); err != nil {
		t.Fatal(err)
	}
	return row.Validation
}

func assertValidation(t *testing.T, q catalogread.Querier, sql, state string) string {
	t.Helper()
	rep, err := Review(context.Background(), q, sql, ReviewOptions{})
	if err != nil {
		t.Fatal(err)
	}
	w := validationWire(t, rep)
	if w == nil || w.State != state || rep.Statements[0].Note == "" {
		t.Fatalf("want %q and next step, got %+v, %+v", state, w, rep)
	}
	if state != "pending" {
		if w.Proof != "" {
			t.Fatalf("offered approval for %s", state)
		}
		return ""
	}
	if w.Column != "amount" || w.Bytes < 1 ||
		w.Target != `ALTER TABLE "g7_orders"."orders" VALIDATE CONSTRAINT "paid"` ||
		!regexp.MustCompile("^[a-f0-9]{64}$").MatchString(w.Proof) {
		t.Fatalf("missing the exact eligible server target: %+v", w)
	}
	return w.Proof
}

func TestValidationReviewLive(t *testing.T) {
	pool, version := validationOrders(t)
	q := catalogread.New(pool, catalogread.Default())
	if version < 180000 {
		assertValidation(t, q, validateOrder, "unsupported")
		return
	}
	assertValidation(t, q, validateOrder, "missing")
	assertValidation(t, q, "ALTER TABLE g7_orders.other VALIDATE CONSTRAINT paid", "unsupported")
	ctx := context.Background()
	add := "ALTER TABLE g7_orders.orders ADD CONSTRAINT paid NOT NULL amount NOT VALID"
	mustExecAll(t, ctx, pool, add)
	one := assertValidation(t, q, validateOrder, "pending")
	assertOrderData(t, pool)
	mustExecAll(t, ctx, pool, "UPDATE g7_orders.orders SET amount=7 WHERE id=2")
	two := assertValidation(t, q, validateOrder, "pending")
	if one != two {
		t.Error("ordinary writes changed the identity of the constraint")
	}
	mustExecAll(t, ctx, pool, validateOrder)
	assertValidation(t, q, validateOrder, "validated")
	mustExecAll(t, ctx, pool, "ALTER TABLE g7_orders.orders DROP CONSTRAINT paid", add)
	if next := assertValidation(t, q, validateOrder, "pending"); next == one {
		t.Fatal("reused a proof across constraint replacement")
	}
}

func assertOrderData(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	var total, retained, valid int
	err := pool.QueryRow(context.Background(), `
  SELECT count(*),count(*) FILTER (WHERE amount IS NULL),
    (SELECT count(*) FROM pg_constraint WHERE conrelid='g7_orders.orders'::regclass
       AND conname='paid' AND convalidated)
  FROM g7_orders.orders`).Scan(&total, &retained, &valid)
	if err != nil || total != 2 || retained != 1 || valid != 0 {
		t.Fatalf("review altered rows or constraint: %d/%d/%d %v", total, retained, valid, err)
	}
}

func TestValidationReviewNoOffer(t *testing.T) {
	pool, version := validationOrders(t)
	q := catalogread.New(pool, catalogread.Default())
	if version >= 180000 {
		mustExecAll(t, context.Background(), pool,
			"ALTER TABLE g7_orders.orders ADD CONSTRAINT paid NOT NULL amount NOT VALID")
	}
	for _, sql := range []string{validateOrder + "; SELECT 1", validateOrder + "; /*",
		validateOrder + ", VALIDATE CONSTRAINT paid",
		strings.Replace(validateOrder, "TABLE ", "TABLE ONLY ", 1),
		strings.Replace(validateOrder, "TABLE ", "TABLE IF EXISTS ", 1),
		strings.Replace(validateOrder, "g7_orders.", "", 1)} {
		rep, err := Review(context.Background(), q, sql, ReviewOptions{})
		if err != nil && !errors.Is(err, ErrCatalogUnavailable) {
			t.Fatal(err)
		}
		if err == nil && validationWire(t, rep) != nil {
			t.Errorf("unexpected handoff for %s", sql)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	cancel()
	_, err := Review(ctx, q, validateOrder, ReviewOptions{})
	if !errors.Is(err, ErrCatalogUnavailable) {
		t.Fatalf("cancelled read: %v", err)
	}
}

func TestValidationReviewStatic(t *testing.T) {
	for _, major := range []int{14, 15, 16, 17, 18, 19} {
		t.Run(strconv.Itoa(major), func(t *testing.T) {
			t.Parallel()
			rep, err := Review(context.Background(), nil, validateOrder, ReviewOptions{PGVersion: major})
			if err != nil || !rep.Static || rep.PGVersion != major*10000 ||
				validationWire(t, rep) != nil || rep.ExitCode() != 1 {
				t.Fatalf("no live evidence on %d: %+v, %v", major, rep, err)
			}
		})
	}
}
