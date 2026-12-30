package migration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pg-sage/sidecar/internal/catalogread"
	"github.com/pg-sage/sidecar/internal/testdb"
)

const (
	caPrefix  = "COPY trial.goods (batch, qty, units) FROM STDIN ("
	caIgnore  = "ON_ERROR IGNORE can skip entire rows with conversion errors."
	caNull    = "ON_ERROR SET_NULL can replace invalid fields with NULL and keep the row."
	caQuiet   = " LOG_VERBOSITY SILENT suppresses conversion notices."
	caCaveat  = " A missing field or a constraint violation can still stop the load."
	caStop    = "Loading rows can change data, skip input or replace bad values with nulls."
	caCSV     = "1,bad,wrong\n2,42,5\n3,6,bad\n"
	caSeed    = "0=7/8"
	caKept    = caSeed + ",2=42/5"
	caChanged = caSeed + ",1=~/~,2=42/5,3=6/~"
	caOK      = "00000"
)

// effect is empty for a deliberate refusal, even if native COPY succeeds.
// state is the native SQLSTATE at and above major. Older servers reject options first.
type caCase struct {
	name, options string
	major         int
	state, effect string
	input, inside string
	notices       int
}

func caCases() []caCase {
	const ignore = "ON_ERROR ignore, FORMAT csv"
	const null = "ON_ERROR set_null, FORMAT csv"
	const silent = ", LOG_VERBOSITY silent"
	const verbose = ", LOG_VERBOSITY verbose"
	const limit = ", REJECT_LIMIT "
	const text = "1\tbad\twrong\n2\t42\t5\n3\t6\tbad\n"
	const headers = "batch,qty,units\nsecond\nthird\n"
	return append([]caCase{
		{"text", "ON_ERROR /* outer /* nested */ ok */ IgNoRe",
			17, caOK, caIgnore, text, caKept, 1},
		{"empty", ignore, 17, caOK, caIgnore, "", caSeed, 0},
		{"row_not_field", ignore + verbose, 17, caOK, caIgnore, caCSV, caKept, 3},
		{"silent", ignore + silent, 18, caOK, caIgnore + caQuiet, caCSV, caKept, 0},
		{"text_null", "ON_ERROR set_null", 19, caOK, caNull, text, caChanged, 1},
		{"all_fields", null + verbose, 19, caOK, caNull, caCSV, caChanged, 4},
		{"three_headers", null + ", HEADER 3" + silent,
			19, caOK, caNull + caQuiet, headers + caCSV, caChanged, 0},
		{"missing_field", ignore, 17, "22P04", caIgnore, "4,11\n", "", 0},
		{"required_field", null, 19, "23502", caNull, "bad,11,2\n", "", 0},
		{"quoted", "ON_ERROR 'ignore', FORMAT csv", 17, caOK, "", caCSV, caKept, 1},
		{"stop", "ON_ERROR stop, FORMAT csv", 17, "22P02", caStop, caCSV, "", 0},
		{"null_limit", null + limit + "8", 19, "22023", "", caCSV, "", 0},
		{"zero", ignore + limit + "0", 18, "22023", "", caCSV, "", 0},
		{"overflow", ignore + limit + "9223372036854775808",
			18, "22003", "", caCSV, "", 0},
	}, caLimits()...)
}

func caLimits() []caCase {
	const prefix = "ON_ERROR ignore, REJECT_LIMIT "
	const suffix = ", FORMAT csv"
	const one = " REJECT_LIMIT 1 aborts the load if more than 1 row is rejected."
	cases := []caCase{
		{"past_limit", prefix + "1" + suffix, 18, "22P02", caIgnore + one, caCSV, "", 0},
	}
	for _, value := range []string{
		"2", "2147483647", "2147483648", "9007199254740993", "9223372036854775807",
	} {
		// Keep the decimal oracle independent of the parser and host integer size.
		opts := prefix + value + suffix
		effect, notices := caIgnore, 1
		if value == "9007199254740993" {
			opts += ", LOG_VERBOSITY silent"
			effect, notices = effect+caQuiet, 0
		}
		effect += " REJECT_LIMIT " + value + " aborts the load if more than " +
			value + " rows are rejected."
		cases = append(cases, caCase{
			"limit_" + value, opts, 18, caOK, effect, caCSV, caKept, notices,
		})
	}
	return cases
}

func (tc caCase) expectedState(major int) string {
	switch {
	case major < 17:
		return "42601" // Unknown ON_ERROR.
	case major == 17 && tc.major == 18 && strings.Contains(tc.options, "REJECT_LIMIT"):
		return "42601" // This option precedes SILENT in combined cases.
	case major < tc.major:
		return "22023" // Unknown SILENT or SET_NULL value.
	default:
		return tc.state
	}
}

type caReceipt struct {
	Case                          string
	Version                       int
	Parser                        bool
	Status                        StatementStatus
	Verdict, Rule, Advice, Target string
	Reads                         int
	Unchanged                     bool
	SQLState, WantState           string
	Copied                        int64
	Notices                       int
	Inside, Rollback              string
	Restored                      bool
	Problems                      []string
}

func (r *caReceipt) require(ok bool, problem string) {
	if !ok {
		r.Problems = append(r.Problems, problem)
	}
}

func caState(err error) string {
	var pgErr *pgconn.PgError
	switch {
	case err == nil:
		return caOK
	case errors.As(err, &pgErr):
		return pgErr.Code
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	default:
		return fmt.Sprintf("%T", err)
	}
}

func caConnect(t *testing.T, notices *int) *pgx.Conn {
	t.Helper()
	cfg, err := pgx.ParseConfig(testdb.CreateDatabase(t, "copy_advice_judge"))
	if err != nil {
		t.Fatalf("parse fixture configuration: %s", caState(err))
	}
	cfg.ConnectTimeout = 5 * time.Second
	cfg.RuntimeParams["client_min_messages"] = "notice"
	cfg.RuntimeParams["statement_timeout"] = "5000"
	cfg.RuntimeParams["idle_in_transaction_session_timeout"] = "10000"
	cfg.OnNotice = func(_ *pgconn.PgConn, _ *pgconn.Notice) { (*notices)++ }
	c, err := pgx.ConnectConfig(t.Context(), cfg)
	if err != nil {
		t.Fatalf("connect to fixture: %s", caState(err))
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := c.Close(ctx); err != nil {
			t.Errorf("close fixture: %s", caState(err))
		}
	})
	return c
}

type caSnapshot struct {
	rows, identity string
}

func caInspect(ctx context.Context, c *pgx.Conn) (caSnapshot, error) {
	const sql = `SELECT string_agg(batch::text || '=' || coalesce(qty::text, '~') ||
		'/' || coalesce(units::text, '~'), ',' ORDER BY batch),
		string_agg(xmin::text || '/' || ctid::text, ',' ORDER BY batch) FROM trial.goods`
	var s caSnapshot
	err := c.QueryRow(ctx, sql).Scan(&s.rows, &s.identity)
	return s, err
}

func caSetup(t *testing.T, c *pgx.Conn) (int, caSnapshot) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	const setup = `CREATE SCHEMA trial;
		CREATE TABLE trial.goods (batch integer NOT NULL, qty integer, units integer);
		INSERT INTO trial.goods VALUES (0,7,8);
		ANALYZE trial.goods`
	if _, err := c.Exec(ctx, setup); err != nil {
		t.Fatalf("prepare COPY fixture: %s", caState(err))
	}
	var version int
	const query = "SELECT current_setting('server_version_num')::int"
	if err := c.QueryRow(ctx, query).Scan(&version); err != nil {
		t.Fatalf("read server version: %s", caState(err))
	}
	if version < 140000 || version >= 200000 {
		t.Fatalf("expected PG14 through PG19, got %d", version)
	}
	base, err := caInspect(ctx, c)
	if err != nil || base.rows != caSeed || base.identity == "" {
		t.Fatalf("inspect COPY seed: %s, rows %q", caState(err), base.rows)
	}
	return version, base
}

func (r *caReceipt) review(ctx context.Context, c *pgx.Conn, tc caCase, base caSnapshot) {
	q := catalogread.New(c, catalogread.Default())
	q.Done = func(_ context.Context, _ catalogread.ReadStat) { r.Reads++ }
	rep, err := Review(ctx, q, caPrefix+tc.options+")", ReviewOptions{})
	r.Verdict = rep.Verdict
	r.require(err == nil, "review_"+caState(err))
	r.require(!rep.Static && rep.PGVersion == r.Version && r.Reads > 0, "connected")
	r.require(rep.Verdict == VerdictReview && rep.ExitCode() == 1, "verdict")
	now, err := caInspect(ctx, c)
	r.Unchanged = err == nil && now == base
	r.require(r.Unchanged, "review_changed_seed_"+caState(err))
	r.require(len(rep.Statements) == 1, "statement_count")
	if len(rep.Statements) != 1 {
		return
	}
	st := rep.Statements[0]
	r.Status = st.Status
	r.require(st.Verdict == VerdictReview && st.GuardedRewrite == "", "statement")
	r.require(!st.LockTimeoutMissing && len(st.Annotations) == 0, "annotation")
	if len(st.Hazards) > 0 {
		h := st.Hazards[0]
		r.Rule, r.Advice, r.Target = h.RuleID, h.Description, h.Table
	}
	if !r.Parser || r.Version/10000 < tc.major || tc.effect == "" {
		r.require(st.Status == StatementUnrecognized && len(st.Hazards) == 0, "refusal")
		return
	}
	r.require(st.Status == StatementKnown && len(st.Hazards) == 1, "missing_warning")
	if len(st.Hazards) == 1 {
		r.warning(tc, st.Hazards[0])
	}
}

func (r *caReceipt) warning(tc caCase, h Hazard) {
	r.require(r.Rule == "copy_input" && h.Verdict == VerdictReview, "rule")
	r.require(r.Target == "trial.goods" && h.SizeKnown, "target")
	r.require(h.LiveRows == 1 && h.TableSizeBytes > 0, "stats")
	r.require(h.LockLevel == "ROW EXCLUSIVE" && !h.RequiresRewrite, "lock")
	want := tc.effect + caCaveat
	if tc.effect == caStop {
		want = caStop
	}
	r.require(r.Advice == want, "effect")
	guidance := []string{"staging table", "rejected rows", "null counts", "constraints"}
	for _, phrase := range guidance {
		r.require(strings.Contains(h.SafeAlternative, phrase), "guidance_"+phrase)
	}
}

func (r *caReceipt) native(ctx context.Context, c *pgx.Conn, tc caCase, notices *int) {
	tx, err := c.Begin(ctx)
	if err != nil {
		r.require(false, "begin_"+caState(err))
		return
	}
	defer func() {
		end, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		r.Rollback = caState(tx.Rollback(end))
		r.require(r.Rollback == caOK, "rollback")
	}()
	*notices = 0
	sql := caPrefix + tc.options + ")"
	tag, err := c.PgConn().CopyFrom(ctx, strings.NewReader(tc.input), sql)
	r.SQLState, r.Copied, r.Notices = caState(err), tag.RowsAffected(), *notices
	r.WantState = tc.expectedState(r.Version / 10000)
	r.require(r.SQLState == r.WantState, "native_state")
	if err != nil {
		r.require(c.PgConn().TxStatus() == 'E', "transaction_error")
		return
	}
	now, err := caInspect(ctx, c)
	r.Inside = now.rows
	r.require(err == nil && r.Inside == tc.inside, "native_rows_"+caState(err))
	r.require(r.Copied == int64(strings.Count(tc.inside, ",")), "command_count")
	r.require(r.Notices == tc.notices, "notice_count")
}

// One dedicated connection keeps notice counts scoped to the native COPY invocation.
// The package exercises parallel reviews separately in TestReviewConcurrent.
func TestPG19CopyAdviceJudge(t *testing.T) {
	var notices int
	c := caConnect(t, &notices)
	version, base := caSetup(t, c)
	for _, tc := range caCases() {
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		r := caReceipt{Case: tc.name, Version: version, Parser: parserAvailable}
		r.review(ctx, c, tc, base)
		r.native(ctx, c, tc, &notices)
		after, err := caInspect(ctx, c)
		cancel()
		r.Restored = err == nil && after == base && c.PgConn().TxStatus() == 'I'
		r.require(r.Restored, "restored_"+caState(err))
		payload, err := json.Marshal(r)
		if err != nil {
			t.Fatalf("encode COPY receipt for %s: %s", tc.name, caState(err))
		}
		t.Logf("COPYADVICE %s", payload)
		if len(r.Problems) > 0 {
			t.Errorf("%s: %s", tc.name, strings.Join(r.Problems, ","))
		}
		if !r.Restored {
			t.Fatal("fixture not restored after native COPY")
		}
	}
}
