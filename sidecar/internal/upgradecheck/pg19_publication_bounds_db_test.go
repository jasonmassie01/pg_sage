package upgradecheck

import (
	"context"
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// Keep catalog failures inside real savepoints and the same read-only snapshot.
type scopeReads struct {
	base, publication int
	fault             string
}

type scopeTx struct {
	pgx.Tx
	seen *scopeReads
}

func (q scopeTx) Begin(ctx context.Context) (pgx.Tx, error) {
	sp, err := q.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return scopeTx{sp, q.seen}, nil
}

func (q scopeTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	arm := ""
	switch {
	case sql == identitySQL:
		q.seen.base++
		arm = "base"
	case strings.Contains(sql, "pg_catalog.pg_publication"):
		q.seen.publication++
		arm = "publication"
	}
	if arm != "" && (q.seen.fault == arm || q.seen.fault == "both") {
		return q.Tx.Query(ctx, Tag+"SELECT 1 / 0")
	}
	return q.Tx.Query(ctx, sql, args...)
}

type scopeObservation struct {
	PG, Created, Total, Shown, Base, Publication int
	Method, Fault, Code                          string
	Status                                       Status
	Incomplete, Full, Recovered                  bool
}

func (o *scopeObservation) collect(t *testing.T, d liveDB, tx pgx.Tx, src source) Check {
	t.Helper()
	var item check
	for _, c := range checks() {
		if c.id == "U1" {
			item = c
		}
	}
	if item.run == nil {
		t.Fatal("missing table check")
	}
	s := &scopeReads{fault: o.Fault}
	in := input{src: src, target: Target{Major: 19, Method: o.Method}}
	c, err := runOne(d.ctx, scopeTx{tx, s}, item, in)
	if err != nil {
		t.Fatalf("catalog error escaped the table check: %T", err)
	}
	o.Base, o.Publication = s.base, s.publication
	o.Total, o.Shown = c.Total, len(c.Rows)
	o.Code, o.Status, o.Incomplete = c.SQLState, c.Status, c.Incomplete
	return c
}

func (o *scopeObservation) check(t *testing.T, c Check) {
	t.Helper()
	n, pub := o.Created, 0
	if o.PG >= 15 {
		pub = 1
	}
	if o.Fault == "base" || o.Fault == "both" {
		n = 0
	}
	full := pub == 1 && o.Fault != "publication" && o.Fault != "both"
	total := n
	if full {
		total++
	}
	if o.Base != 1 || o.Publication != pub || o.Total != total || o.Shown != min(total, 50) {
		t.Errorf("wrong catalog counts: %+v, want total %d", o, total)
	}
	seen := make(map[string]bool)
	for _, row := range c.Rows {
		name := row["table"]
		if seen[name] {
			t.Errorf("duplicate row %q", name)
		}
		seen[name] = true
		if name == "public.zz_subject" {
			o.Full = row["replica_identity"] == "full" && strings.Contains(row["cause"], "UPDATE")
			continue
		}
		id, err := strconv.Atoi(strings.TrimPrefix(name, "public.qty_"))
		if err != nil || name != "public.qty_"+strconv.Itoa(id) || id < 1 || id > n ||
			row["replica_identity"] != "default" {
			t.Errorf("unexpected sample row %+v", row)
		}
	}
	if o.Full != full {
		t.Errorf("lost a separate publication observation: %+v", o)
	}
	o.verdict(t, c)
}

func (o scopeObservation) verdict(t *testing.T, c Check) {
	t.Helper()
	gap := o.Fault == "base" || o.Fault == "both" || o.Fault == "publication" && o.PG >= 15
	code := ""
	want := Pass
	if gap {
		code, want = "22012", Unknown
	}
	if o.Total > 0 {
		want = Block
		if o.Method == PGUpgrade {
			want = Warn
		}
	}
	if c.ID != "U1" || c.Title == "" || o.Status != want || o.Code != code || o.Incomplete != gap ||
		c.Reason == "" || strings.Contains(c.Reason, "division by zero") ||
		gap && strings.Contains(c.Reason, "No replica identity issue") {
		t.Errorf("wrong disposition %+v reason %q", o, c.Reason)
	}
	if !o.Recovered {
		t.Errorf("the same transaction was unusable after the check: %+v", o)
	}
}

func scopeRound(t *testing.T, d liveDB, n int, method string) {
	t.Helper()
	opts := pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}
	err := pgx.BeginTxFunc(d.ctx, d.pool, opts, func(tx pgx.Tx) error {
		src, err := readSource(d.ctx, tx)
		if err != nil || src.major != d.major || src.database != d.name {
			t.Fatalf("wrong source for sample: %T", err)
		}
		var first Check
		for _, arm := range []string{"none", "publication", "base", "both", "recovered"} {
			o := scopeObservation{PG: src.major, Created: n, Method: method, Fault: arm}
			c := o.collect(t, d, tx, src)
			var count int
			const q = "SELECT count(*) FROM public.zz_subject WHERE k = 7 AND v = 41"
			o.Recovered = tx.QueryRow(d.ctx, q).Scan(&count) == nil && count == 1
			o.check(t, c)
			if arm == "none" {
				first = c
			}
			if arm == "recovered" && !reflect.DeepEqual(c, first) {
				t.Errorf("unstable observation after partial reads on %s", method)
			}
			data, err := json.Marshal(o)
			if err != nil {
				return err
			}
			t.Logf("BOUNDED %s", data)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("bounded table check transaction failed: %T", err)
	}
}

// Serial to compare each threshold on the same server and to exercise recovery.
func TestPG19PublicationBounds(t *testing.T) {
	d := newDB(t, "")
	d.exec(t, "CREATE TABLE public.zz_subject (k integer, v integer)",
		"ALTER TABLE public.zz_subject REPLICA IDENTITY FULL",
		"INSERT INTO public.zz_subject VALUES (7, 41)")
	if d.major >= 15 {
		d.exec(t, "CREATE PUBLICATION z_changes FOR TABLE public.zz_subject (v) "+
			"WITH (publish='update')")
	}
	created := 0
	for _, target := range []int{0, 48, 49, 50, 51} {
		for created < target {
			d.exec(t, scopeDDL[created])
			created++
		}
		for _, method := range []string{PGUpgrade, Logical, BlueGreen} {
			scopeRound(t, d, created, method)
		}
	}
	if d.major >= 15 {
		d.exec(t, "DROP PUBLICATION z_changes")
	}
}

// Fixed statements, no SQL generated from input.
var scopeDDL = [...]string{
	"CREATE TABLE public.qty_1 (k integer)",
	"CREATE TABLE public.qty_2 (k integer)",
	"CREATE TABLE public.qty_3 (k integer)",
	"CREATE TABLE public.qty_4 (k integer)",
	"CREATE TABLE public.qty_5 (k integer)",
	"CREATE TABLE public.qty_6 (k integer)",
	"CREATE TABLE public.qty_7 (k integer)",
	"CREATE TABLE public.qty_8 (k integer)",
	"CREATE TABLE public.qty_9 (k integer)",
	"CREATE TABLE public.qty_10 (k integer)",
	"CREATE TABLE public.qty_11 (k integer)",
	"CREATE TABLE public.qty_12 (k integer)",
	"CREATE TABLE public.qty_13 (k integer)",
	"CREATE TABLE public.qty_14 (k integer)",
	"CREATE TABLE public.qty_15 (k integer)",
	"CREATE TABLE public.qty_16 (k integer)",
	"CREATE TABLE public.qty_17 (k integer)",
	"CREATE TABLE public.qty_18 (k integer)",
	"CREATE TABLE public.qty_19 (k integer)",
	"CREATE TABLE public.qty_20 (k integer)",
	"CREATE TABLE public.qty_21 (k integer)",
	"CREATE TABLE public.qty_22 (k integer)",
	"CREATE TABLE public.qty_23 (k integer)",
	"CREATE TABLE public.qty_24 (k integer)",
	"CREATE TABLE public.qty_25 (k integer)",
	"CREATE TABLE public.qty_26 (k integer)",
	"CREATE TABLE public.qty_27 (k integer)",
	"CREATE TABLE public.qty_28 (k integer)",
	"CREATE TABLE public.qty_29 (k integer)",
	"CREATE TABLE public.qty_30 (k integer)",
	"CREATE TABLE public.qty_31 (k integer)",
	"CREATE TABLE public.qty_32 (k integer)",
	"CREATE TABLE public.qty_33 (k integer)",
	"CREATE TABLE public.qty_34 (k integer)",
	"CREATE TABLE public.qty_35 (k integer)",
	"CREATE TABLE public.qty_36 (k integer)",
	"CREATE TABLE public.qty_37 (k integer)",
	"CREATE TABLE public.qty_38 (k integer)",
	"CREATE TABLE public.qty_39 (k integer)",
	"CREATE TABLE public.qty_40 (k integer)",
	"CREATE TABLE public.qty_41 (k integer)",
	"CREATE TABLE public.qty_42 (k integer)",
	"CREATE TABLE public.qty_43 (k integer)",
	"CREATE TABLE public.qty_44 (k integer)",
	"CREATE TABLE public.qty_45 (k integer)",
	"CREATE TABLE public.qty_46 (k integer)",
	"CREATE TABLE public.qty_47 (k integer)",
	"CREATE TABLE public.qty_48 (k integer)",
	"CREATE TABLE public.qty_49 (k integer)",
	"CREATE TABLE public.qty_50 (k integer)",
	"CREATE TABLE public.qty_51 (k integer)",
}
