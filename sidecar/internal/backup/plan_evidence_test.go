package backup

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/testdb"
)

// These edits are value operations. TestBackupAnswerSerializesAndOmitsNoteFromAudit
// covers concurrent writers and the durable version check.
func TestBackupDiskChoicesCannotAlterRestoreEvidence(t *testing.T) {
	t.Parallel()
	yes, no := true, false
	start := Answer{Who: "own", TestedOn: "2026-01-01", RemindMonths: 6, Note: "yearly drill"}
	host, err := start.Apply(Edit{DiskHost: &yes}, today)
	if err != nil || host.DiskHostAt == nil || !host.DiskHostAt.Equal(today) || host.DiskBytes != 0 {
		t.Fatalf("host answer %+v %v", host, err)
	}
	for _, b := range []int64{1, 1 << 50} {
		next, err := host.Apply(Edit{DiskBytes: &b}, today)
		want := start
		want.DiskBytes = b
		if err != nil || next != want {
			t.Fatalf("capacity %d changed restore evidence: %+v %v", b, next, err)
		}
		off, err := next.Apply(Edit{DiskHost: &no}, today)
		if err != nil || off != start {
			t.Fatalf("clear host or capacity: %+v %v", off, err)
		}
	}
	both := int64(5)
	var invalid Invalid
	for _, v := range []int64{-1, 0, 1<<50 + 1} {
		_, err := host.Apply(Edit{DiskBytes: &v}, today)
		if !errors.As(err, &invalid) || !strings.Contains(invalid.Error(), "1 PiB") {
			t.Fatalf("bad disk size %d not distinguished: %v", v, err)
		}
	}
	_, err = host.Apply(Edit{DiskBytes: &both, DiskHost: &yes}, today)
	if !errors.As(err, &invalid) || !strings.Contains(invalid.Error(), "or host") {
		t.Fatalf("ambiguous disk authority: %v", err)
	}
}

func TestBackupRestoreAttributionAndDueDateBoundary(t *testing.T) {
	t.Parallel()
	now := time.Date(2028, 2, 29, 23, 59, 59, 999999999, time.UTC)
	in := Input{Answer: Answer{Who: "own", TestedOn: "2027-08-31", RemindMonths: 6},
		LastPass: now.Add(time.Hour)}
	got := Judge(in, now)
	if got.State != "ok" || got.Next != "2028-02-29" || got.Source != "reported" {
		t.Fatalf("future pass credited or wrong leap-day reminder: %+v", got)
	}
	if due := Judge(in, now.Add(time.Nanosecond)); due.Issue != "restore_test_due" {
		t.Fatalf("test not due after the final day: %+v", due)
	}
	in.LastPass = now.Add(-time.Hour)
	if actual := Judge(in, now); actual.Source != "observed" || actual.Next != "2028-08-29" {
		t.Fatalf("newer verified result not preferred: %+v", actual)
	}
	in.LastPass = time.Time{}
	in.TestedOn = ""
	if actual := Judge(in, now); actual.Issue != "restore_not_tested" || actual.Source != "" {
		t.Fatalf("self-reported backup treated as a restore: %+v", actual)
	}
}

func TestBackupComparisonAndArchiveEvidenceOnAnIsolatedCopy(t *testing.T) {
	ctx := t.Context()
	p, err := pgxpool.New(ctx, testdb.CreateDatabase(t, "archive"))
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	in := Input{Answer: Answer{Who: "host", TestedOn: "2026-12-01"}}
	if seen, err := in.Observe(ctx, p, "archive_fixture"); err == nil || seen.LastGood != nil {
		t.Fatalf("missing observation source did not fail: %+v, %v", seen, err)
	}
	_, err = p.Exec(ctx, `CREATE SCHEMA sage;
 CREATE TABLE sage.findings(category text,status text);
 INSERT INTO sage.findings VALUES ('backup_stale','resolved'),('unrelated','open');
 CREATE TABLE public."daily""copy"(i int);
 INSERT INTO public."daily""copy" VALUES (1),(2);
 CREATE UNLOGGED TABLE public.events(id int);
 ANALYZE public."daily""copy"; ANALYZE sage.findings; ANALYZE public.events`)
	if err != nil {
		t.Fatal(err)
	}
	seen, err := in.Observe(ctx, p, "archive_fixture")
	if err != nil || seen.Failing || seen.LastGood != nil || seen.Source != "" || in.Failing {
		t.Fatalf("invented backup evidence: %+v, %v", seen, err)
	}
	_, err = p.Exec(ctx, "INSERT INTO sage.findings VALUES ('wal_archive_failing','open')")
	if err != nil {
		t.Fatal(err)
	}
	seen, err = in.Observe(ctx, p, "archive_fixture")
	if err != nil || !seen.Failing || Judge(in, today).Issue != "old_backup" {
		t.Fatalf("missed live archive failure: %+v, %v", seen, err)
	}
	sql, err := Comparison(ctx, p)
	if err != nil || len(sql) != 1 || sql[0] != `SELECT count(*) FROM "public"."daily""copy";` {
		t.Fatalf("comparison included an unlogged or private table: %v, %v", sql, err)
	}
	var n int
	if err := p.QueryRow(ctx, sql[0]).Scan(&n); err != nil || n != 2 {
		t.Fatalf("comparison read %d rows: %v", n, err)
	}
}
