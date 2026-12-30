package migration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pg-sage/sidecar/internal/catalogread"
	"github.com/pg-sage/sidecar/internal/testdb"
)

const (
	raRead      = "read"
	raUncertain = "uncertain"
	raInvalid   = "invalid"
	raControl   = "control"
	raBaseline  = "1=7"
	raOK        = "00000"
	raBusy      = "55P03"
	raUpdate    = "SELECT qty FROM bench.sweets WHERE k=1 FOR UPDATE NOWAIT"
)

type raCase struct {
	name, sql, kind, mode string
	filter                bool
	result                []int
	inside                string
}

func raCases() []raCase {
	const head = "INSERT INTO bench.sweets AS held "
	const source = head + "VALUES (1,117) ON CONFLICT "
	const read = source + "(k) DO SELECT "
	const cond = head + "VALUES (1,179) ON CONFLICT (k) "
	const end = " RETURNING qty"
	const fromSelect = " ON CONFLICT (k) DO SELECT FOR SHARE" + end
	old := []int{7}
	return append([]raCase{
		{"plain", read + end, raRead, "", false, old, raBaseline},
		{"key", read + "FOR KEY SHARE" + end,
			raRead, "FOR KEY SHARE", false, old, raBaseline},
		{"named", source + "ON CONSTRAINT sweets_key DO SELECT FOR SHARE" + end,
			raRead, "FOR SHARE", false, old, raBaseline},
		{"arbiter", cond + "WHERE k > 0 DO SELECT FOR UPDATE" + end,
			raRead, "FOR UPDATE", false, old, raBaseline},
		{"true", cond + "DO SELECT WHERE held.qty = 7" + end,
			raRead, "", true, old, raBaseline},
		{"false", cond + "DO SELECT WHERE held.qty = 179" + end,
			raRead, "", true, nil, raBaseline},
		{"locked_false", cond + "DO SELECT FOR NO KEY UPDATE WHERE held.qty > 7" + end,
			raRead, "FOR NO KEY UPDATE", true, nil, raBaseline},
		{"both", cond + "WHERE k > 0 DO SELECT FOR KEY SHARE WHERE held.qty < 7" + end,
			raRead, "FOR KEY SHARE", true, nil, raBaseline},
		{"insert", head + "VALUES (2,179) ON CONFLICT (k) " +
			"DO SELECT FOR UPDATE WHERE false" + end,
			raRead, "FOR UPDATE", true, []int{179}, "1=7,2=179"},
		{"comment", head + "VALUES (1,161) /* DO SELECT WHERE false */" + fromSelect,
			raRead, "FOR SHARE", false, old, raBaseline},
		{"projection", head + "SELECT 1 AS keynum, 161" + fromSelect,
			raRead, "FOR SHARE", false, old, raBaseline},
		{"projection_do", head + "SELECT 1 AS do, 161" + fromSelect,
			raRead, "FOR SHARE", false, old, raBaseline},
	}, raControls()...)
}

func raControls() []raCase {
	const head = "INSERT INTO bench.sweets AS held "
	const conflict = head + "VALUES (1,61) ON CONFLICT (k) "
	const read = conflict + "DO SELECT "
	const tail = " ON CONFLICT (k) DO SELECT FOR SHARE RETURNING qty"
	return []raCase{
		{"quoted", `INSERT INTO "bench"."sweets" AS held VALUES (1,161)` + tail,
			raRead, "FOR SHARE", false, []int{7}, raBaseline},
		{"cte", "WITH src AS (SELECT 161 AS q) " + head +
			"SELECT 1,q FROM src WHERE true" + tail,
			raUncertain, "FOR SHARE", false, []int{7}, raBaseline},
		{"nothing", conflict + "DO NOTHING /* DO SELECT FOR SHARE */ RETURNING qty",
			raControl, "", false, nil, raBaseline},
		{"update", conflict + "DO UPDATE SET qty = excluded.qty RETURNING qty",
			raControl, "FOR NO KEY UPDATE", false, []int{61}, "1=61"},
		{"bad_mode", read + "FOR KEY UPDATE RETURNING qty",
			raInvalid, "", false, nil, ""},
		{"bad_predicate", read + "FOR SHARE WHERE RETURNING qty",
			raInvalid, "", false, nil, ""},
		{"bad_tail", read + "RETURNING qty,",
			raInvalid, "", false, nil, ""},
		{"unfinished", read + "RETURNING qty /*",
			raInvalid, "", false, nil, ""},
	}
}

type raReceipt struct {
	Case      string          `json:"case"`
	Version   int             `json:"version"`
	Parser    bool            `json:"parser"`
	Kind      string          `json:"kind"`
	Verdict   string          `json:"verdict"`
	Status    StatementStatus `json:"status"`
	Rule      string          `json:"rule"`
	Rewrite   bool            `json:"rewrite"`
	Advice    string          `json:"advice"`
	Target    string          `json:"target"`
	Reads     int             `json:"reads"`
	InputSeen bool            `json:"input_seen"`
	Unchanged bool            `json:"unchanged"`
	State     string          `json:"sqlstate"`
	Rows      []int           `json:"rows"`
	Inside    string          `json:"inside"`
	Visible   string          `json:"visible"`
	Probes    []string        `json:"probes"`
	Rollback  string          `json:"rollback"`
	Release   string          `json:"release"`
	Restored  bool            `json:"restored"`
	Problems  []string        `json:"problems"`
}

func (r *raReceipt) require(ok bool, issue string) {
	if !ok {
		r.Problems = append(r.Problems, issue)
	}
}

func raState(err error) string {
	if err == nil {
		return raOK
	}
	var p *pgconn.PgError
	switch {
	case errors.As(err, &p):
		return p.Code
	case errors.Is(err, pgx.ErrNoRows):
		return "no_rows"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline"
	default:
		return fmt.Sprintf("%T", err)
	}
}

func raConnect(t *testing.T, dsn string) *pgx.Conn {
	t.Helper()
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse disposable connection: %s", raState(err))
	}
	cfg.ConnectTimeout = 4 * time.Second
	cfg.RuntimeParams["statement_timeout"] = "3000"
	cfg.RuntimeParams["lock_timeout"] = "4000"
	cfg.RuntimeParams["idle_in_transaction_session_timeout"] = "12000"
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	c, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("connect disposable client: %s", raState(err))
	}
	t.Cleanup(func() {
		closeCtx, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		if err := c.Close(closeCtx); err != nil {
			t.Errorf("close disposable client: %s", raState(err))
		}
	})
	return c
}

type raSnapshot struct {
	data, identity string
}

func raInspect(ctx context.Context, c *pgx.Conn) (raSnapshot, error) {
	const sql = `SELECT COALESCE(string_agg(k::text || '=' || qty::text, ',' ORDER BY k),''),
		COALESCE(string_agg(xmin::text || '/' || ctid::text, ',' ORDER BY k),'')
		FROM bench.sweets`
	var s raSnapshot
	err := c.QueryRow(ctx, sql).Scan(&s.data, &s.identity)
	return s, err
}

func raPrepare(t *testing.T, primary, other *pgx.Conn) (int, raSnapshot) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	const setup = `CREATE SCHEMA bench;
		CREATE TABLE bench.sweets (
			k integer CONSTRAINT sweets_key PRIMARY KEY, qty integer NOT NULL
		);
		INSERT INTO bench.sweets VALUES (1,7);
		ANALYZE bench.sweets`
	if _, err := primary.Exec(ctx, setup); err != nil {
		t.Fatalf("prepare and analyze disposable table: %s", raState(err))
	}
	var version int
	const sql = "SELECT current_setting('server_version_num')::int"
	if err := primary.QueryRow(ctx, sql).Scan(&version); err != nil {
		t.Fatalf("identify server: %s", raState(err))
	}
	if version < 140000 || version >= 200000 || primary.PgConn().PID() == other.PgConn().PID() {
		t.Fatalf("require PG14-19 and two separate clients, version %d", version)
	}
	base, err := raInspect(ctx, other)
	if err != nil || base.data != raBaseline || base.identity == "" {
		t.Fatalf("independent visibility of fixture: %s, data %q", raState(err), base.data)
	}
	return version, base
}

func (r *raReceipt) review(ctx context.Context, c *pgx.Conn, tc raCase, base raSnapshot) {
	q := catalogread.New(c, catalogread.Default())
	q.Done = func(_ context.Context, event catalogread.ReadStat) {
		r.Reads++
		if strings.Contains(strings.ToUpper(event.SQL), "INSERT") {
			r.InputSeen = true
		}
	}
	rep, err := Review(ctx, q, tc.sql, ReviewOptions{})
	r.Verdict = rep.Verdict
	r.require(err == nil, "review:"+raState(err))
	r.require(!rep.Static && rep.PGVersion == r.Version, "connected_version")
	r.require(r.Reads > 0 && !r.InputSeen, "catalog_only")
	now, err := raInspect(ctx, c)
	r.Unchanged = err == nil && now == base
	r.require(r.Unchanged, "after_review:"+raState(err))
	r.require(len(rep.Statements) == 1, "statement_count")
	if len(rep.Statements) != 1 {
		return
	}
	r.checkVerdict(rep, tc)
}

func (r *raReceipt) checkVerdict(rep Report, tc raCase) {
	st := rep.Statements[0]
	r.Status = st.Status
	r.Rewrite = st.GuardedRewrite != ""
	r.require(!r.Rewrite, "rewrite")
	if len(st.Hazards) > 0 {
		h := st.Hazards[0]
		r.Rule, r.Advice, r.Target = h.RuleID, h.Description, h.Table
	}
	if tc.kind != raControl {
		r.require(rep.Verdict == VerdictReview && rep.ExitCode() == 1, "report")
		r.require(st.Verdict == VerdictReview, "statement")
	}
	if tc.name == "unfinished" {
		r.require(incompleteDataReview(rep, conflictReviewID, "bench.sweets"), "incomplete")
		return
	}
	if tc.name == "nothing" && r.Parser {
		r.checkNothing(rep, st)
		return
	}
	if r.Version/10000 == 19 && r.Parser && tc.kind == raRead {
		r.require(st.Status == StatementKnown && len(st.Hazards) == 1, "missing_warning")
		if len(st.Hazards) == 1 {
			r.warning(tc, st.Hazards[0])
		}
		return
	}
	if tc.kind != raControl {
		r.require(st.Status == StatementUnrecognized, "uncertain")
	}
	r.require(len(st.Hazards) == 0 && len(st.Annotations) == 0, "unexpected_warning")
}

func (r *raReceipt) checkNothing(rep Report, st StatementReview) {
	r.require(rep.Verdict == VerdictReview && rep.ExitCode() == 1, "nothing_report")
	r.require(st.Verdict == VerdictReview && st.Status == StatementKnown, "nothing_statement")
	r.require(len(st.Hazards) == 1 && len(st.Annotations) == 0, "nothing_hazard")
	if len(st.Hazards) != 1 {
		return
	}
	h := st.Hazards[0]
	r.require(h.RuleID == "dml_conflict_nothing" && h.Verdict == VerdictReview, "nothing_rule")
	r.require(h.Table == "bench.sweets" && h.SizeKnown && h.LiveRows == 1, "nothing_target")
	r.require(h.LockLevel == "ROW EXCLUSIVE" && !h.RequiresRewrite, "nothing_lock")
	r.require(h.Description == "A conflicting row is skipped and will be absent from RETURNING.",
		"nothing_description")
}

func (r *raReceipt) warning(tc raCase, h Hazard) {
	r.require(h.RuleID == "dml_conflict_select" && h.Verdict == VerdictReview, "rule")
	r.require(h.Table == "bench.sweets" && h.SizeKnown && h.LiveRows == 1, "target")
	r.require(h.TableSizeBytes > 0, "measured_size")
	r.require(h.LockLevel == "ROW EXCLUSIVE" && !h.RequiresRewrite, "relation_lock")
	r.require(strings.Contains(h.SafeAlternative, "concurrent writers"), "alternative")
	mode := tc.mode
	if mode == "" {
		mode = "no explicit row lock"
	}
	r.require(strings.Contains(h.Description, "can insert a new row"), "insert_caveat")
	r.require(strings.Contains(h.Description, "requests "+mode+"."), "row_lock")
	r.require(strings.Contains(h.Description, "WHERE") == tc.filter, "action_filter")
	if tc.filter {
		suppressed := strings.Contains(h.Description, "suppress the returned row")
		r.require(suppressed, "filtered_result")
	}
	kept := strings.Contains(h.Description, "row stays locked")
	r.require(kept == (tc.filter && tc.mode != ""), "filtered_lock")
}

func raRollback(tx pgx.Tx) string {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return raState(tx.Rollback(ctx))
}

func raProbe(ctx context.Context, other *pgx.Conn, sql string) string {
	tx, err := other.Begin(ctx)
	if err != nil {
		return "begin:" + raState(err)
	}
	var qty int
	err = tx.QueryRow(ctx, sql).Scan(&qty)
	state := raState(err)
	if end := raRollback(tx); end != raOK {
		return state + "/rollback:" + end
	}
	if err == nil && qty != 7 {
		return "wrong_row"
	}
	return state
}

// Probe strongest to weakest, one independent, immediately rolled-back transaction per lock.
func (r *raReceipt) observe(ctx context.Context, other *pgx.Conn, tc raCase) {
	asks := []string{
		raUpdate,
		"SELECT qty FROM bench.sweets WHERE k=1 FOR NO KEY UPDATE NOWAIT",
		"SELECT qty FROM bench.sweets WHERE k=1 FOR SHARE NOWAIT",
		"SELECT qty FROM bench.sweets WHERE k=1 FOR KEY SHARE NOWAIT",
	}
	blocked := map[string]int{
		"": 0, "FOR KEY SHARE": 1, "FOR SHARE": 2, "FOR NO KEY UPDATE": 3, "FOR UPDATE": 4,
	}
	n, ok := blocked[tc.mode]
	r.require(ok, "unknown_mode")
	if tc.inside == "1=7,2=179" {
		n = 0 // A new key does not lock the existing row.
	}
	for i, sql := range asks {
		actual := raProbe(ctx, other, sql)
		r.Probes = append(r.Probes, actual)
		want := raOK
		if i < n {
			want = raBusy
		}
		r.require(actual == want, fmt.Sprintf("probe_%d_want_%s", i, want))
	}
}

func (r *raReceipt) server(ctx context.Context, tx pgx.Tx, other *pgx.Conn, tc raCase,
	base raSnapshot) {
	rows, err := tx.Query(ctx, tc.sql)
	if err == nil {
		r.Rows, err = pgx.CollectRows(rows, pgx.RowTo[int])
	}
	r.State = raState(err)
	want := raOK
	if tc.kind == raInvalid || (tc.kind != raControl && r.Version < 190000) {
		want = "42601"
	}
	r.require(r.State == want, "want_sqlstate_"+want)
	visible, readErr := raInspect(ctx, other)
	r.Visible = visible.data
	r.require(readErr == nil && visible == base, "visibility:"+raState(readErr))
	if err != nil {
		return
	}
	r.require(slices.Equal(r.Rows, tc.result), "returning")
	inside, readErr := raInspect(ctx, tx.Conn())
	r.Inside = inside.data
	r.require(readErr == nil && inside.data == tc.inside, "inside:"+raState(readErr))
	r.observe(ctx, other, tc)
}

func (r *raReceipt) execute(ctx context.Context, c, other *pgx.Conn, tc raCase,
	base raSnapshot) {
	tx, err := c.Begin(ctx)
	if err != nil {
		r.require(false, "begin:"+raState(err))
		return
	}
	func() {
		defer func() { r.Rollback = raRollback(tx) }()
		r.server(ctx, tx, other, tc, base)
	}()
	r.require(r.Rollback == raOK, "rollback")
	r.Release = raProbe(ctx, other, raUpdate)
	r.require(r.Release == raOK, "post_rollback_lock")
	after, err := raInspect(ctx, other)
	r.Restored = err == nil && after == base && c.PgConn().TxStatus() == 'I'
	r.require(r.Restored, "post_rollback_state:"+raState(err))
}

func raRun(t *testing.T, c, other *pgx.Conn, version int, base raSnapshot, tc raCase) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	r := raReceipt{Case: tc.name, Kind: tc.kind, Version: version, Parser: parserAvailable}
	r.review(ctx, c, tc, base)
	r.execute(ctx, c, other, tc, base)
	payload, err := json.Marshal(r)
	if err != nil {
		t.Fatalf("encode %s receipt: %v", tc.name, err)
	}
	t.Logf("READADVICE %s", payload)
	if len(r.Problems) != 0 {
		t.Errorf("%s: %s", tc.name, strings.Join(r.Problems, ","))
	}
}

// No goroutines or child tests. The two transactions overlap deliberately for lock checks.
func TestPG19ReadAdviceJudge(t *testing.T) {
	dsn := testdb.CreateDatabase(t, "read_advice_judge")
	c, other := raConnect(t, dsn), raConnect(t, dsn)
	version, base := raPrepare(t, c, other)
	for _, tc := range raCases() {
		raRun(t, c, other, version, base, tc)
	}
}
