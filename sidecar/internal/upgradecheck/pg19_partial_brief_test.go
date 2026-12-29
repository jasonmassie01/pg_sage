package upgradecheck

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Rendering has no shared state. Concurrency and real storage have their
// own cases. An unverified reading can have a confirmed risk at the same time.
func TestPG19PartialBriefChecklist(t *testing.T) {
	for _, status := range []Status{Unknown, Warn, Block} {
		r := Report{Database: "example", SourceMajor: 18, SourceVersionNum: 180007,
			Target: Target{Major: 19, Method: PGUpgrade, Provider: "self-managed"}}
		for _, spec := range checks() {
			c := Check{ID: spec.id, Status: Pass}
			if spec.id == "U6" {
				c.Title = "Startup settings"
				c.Status, c.Incomplete = status, true
				c.Reason = "Review the startup settings before copying them."
				if status != Unknown {
					c.Total = 1
				}
			}
			r.Checks = append(r.Checks, c)
		}
		b := newBrief(r, briefFacts{}, BriefOptions{})
		if len(b.Checklist) == 0 || b.Checklist[0].Step != "resolve_blockers" ||
			b.Checklist[0].Owner != "operator" {
			t.Fatalf("%s: missing first operator step", status)
		}
		first := b.Checklist[0].Detail
		if b.Blockers.State != SectionUnknown || !slices.Equal(b.Blockers.Unknown, []string{"U6"}) ||
			!strings.Contains(first, "U6") || strings.Contains(first, NoBlockersFound) ||
			b.Blockers.Summary == "" || strings.Contains(b.Blockers.Summary, NoBlockersFound) {
			t.Errorf("%s: misleading summary or checklist %q: %+v", status, first, b.Blockers)
		}
		if status == Block {
			if len(b.Blockers.Items) != 1 || b.Blockers.Items[0].Check != "U6" ||
				!strings.Contains(first, "Startup settings") {
				t.Errorf("unverified source erased confirmed risk: %q", first)
			}
		} else if len(b.Blockers.Items) != 0 {
			t.Errorf("%s became a confirmed blocker: %+v", status, b.Blockers.Items)
		}
	}
}

// A real data error must stay local to its own read. No shared state.
func TestPG19IndependentCatalogEvidence(t *testing.T) {
	d := newDB(t, "")
	err := pgx.BeginTxFunc(d.ctx, d.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly},
		func(tx pgx.Tx) error {
			cols := []string{"database"}
			const q = "SELECT current_database()::text, count(*) OVER () LIMIT $1"
			rows, total, err := readPart(d.ctx, tx, cols, q)
			if err != nil || total != 1 || len(rows) != 1 || rows[0]["database"] != d.name {
				t.Fatalf("expected %s, got %v (%d): %v", d.name, rows, total, err)
			}
			c := Check{ID: "U6", Status: Block, Rows: rows, Total: total}
			for i, expr := range []string{"SELECT (1/0)::text,1::bigint LIMIT $1",
				"SELECT 'not_an_int'::int::text,1::bigint LIMIT $1"} {
				empty, n, err := readPart(d.ctx, tx, cols, expr)
				var problem *pgconn.PgError
				want := []string{"22012", "22P02"}[i]
				if !errors.As(err, &problem) || problem.Code != want || n != 0 || len(empty) != 0 {
					t.Fatalf("expected %s with no evidence, got %v (%d): %v", want, empty, n, err)
				}
				c.gap(fmt.Sprintf("Source %d unavailable.", i+1), err)
			}
			after, n, err := readPart(d.ctx, tx, cols, q)
			if err != nil || n != 1 || len(after) != 1 || after[0]["database"] != d.name ||
				!c.Incomplete || c.Status != Block || c.SQLState != "22012" || c.Total != 1 ||
				c.Reason != "Source 1 unavailable. Source 2 unavailable." ||
				len(c.Rows) != 1 || c.Rows[0]["database"] != d.name {
				t.Fatalf("partial evidence lost after recovery: %+v, %v, %v", c, after, err)
			}
			return nil
		})
	if err != nil {
		t.Fatalf("failed to finish read transaction: %v", err)
	}
}

func TestPG19SettingEvidenceSources(t *testing.T) {
	// The observations below are values, with no shared references.
	newRow := func(source, value string) Row {
		return Row{"name": stringMode, "source": source, "setting": value, "object": "server"}
	}
	files := []Row{newRow("configuration file", "")}
	for _, row := range []struct {
		source, value string
		read, gap     bool
		live          int
	}{
		{"configuration file", "off", true, false, 0},
		{"command line", "off", true, false, 1},
		{"command line", "on", true, false, 0},
		{"database", "off", true, false, 0},
		{"database", "off", false, false, 1},
		{"database", "on", true, true, 0},
		{"session", "off", true, false, 1},
		{"session", "on", true, true, 0},
	} {
		c := Check{Status: Pass}
		e := effectiveRisks([]Row{newRow(row.source, row.value)}, files, row.read, &c)
		if len(e) != row.live || c.Incomplete != row.gap || (c.Status == Unknown) != row.gap {
			t.Errorf("for %+v got effective risks %v and status %+v", row, e, c)
		}
		if row.source == "database" && len(e) == 1 && e[0]["object"] != "current connection" {
			t.Errorf("missing record of fallback source: %v", e)
		}
	}
}

func TestPG19SettingTransferModes(t *testing.T) {
	for _, method := range []string{PGUpgrade, Logical, BlueGreen} {
		var routines []Row
		for i := 0; i <= MaxRows; i++ {
			routines = append(routines, Row{"source": "routine", "name": db19Warning,
				"object": fmt.Sprintf("public.sql_fn_%d()", i)})
		}
		files := []Row{{"source": "configuration file", "name": stringMode}}
		notes := map[string]string{stringMode: "use on", db19Warning: "reset it"}
		c := Check{Total: len(files) + len(routines)}
		settingVerdict(&c, Target{Major: 19, Method: method}, notes, routines, nil, files)
		expected := Warn
		if method == PGUpgrade {
			expected = Block
		}
		if c.Status != expected || c.Total != MaxRows+2 || len(c.Rows) != MaxRows ||
			c.Rows[1]["source"] != "configuration file" || c.Rows[1]["change"] != notes[stringMode] ||
			c.Rows[0]["change"] != notes[db19Warning] ||
			!strings.Contains(c.Reason, db19Warning) || !strings.Contains(c.Reason, stringMode) ||
			!strings.Contains(c.Reason, "startup") {
			t.Errorf("method %s lost source evidence, status %s: %s", method, c.Status, c.Reason)
		}
	}
}
