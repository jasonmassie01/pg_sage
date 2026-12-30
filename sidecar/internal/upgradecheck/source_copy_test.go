package upgradecheck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// These controls exercise decisions between snapshots. A real copy is required
// to establish PostgreSQL behavior and the accuracy of the catalog reads.
func copyFixture() (CopyOptions, copySnapshot) {
	return CopyOptions{
			Socket: "/isolated/copy", Port: 56078, Database: "postgres",
			SourceMajor: 18, StableCopy: true,
		}, copySnapshot{
			ID: copyServer{"1738", 180007, 2113},
			DB: copyDB{5, "postgres", true, false},
			Members: []copyDB{{1, "template1", true, true}, {5, "postgres", true, false},
				{16398, "Sib\nling", true, false}},
			Checks: []Check{
				{ID: "database_defaults", Status: Pass}, {ID: "routine_settings", Status: Pass},
				{ID: "casts", Status: Pass}, {ID: "network_keys", Status: Pass},
			},
		}
}

func TestSourceCopyValidation(t *testing.T) {
	o, _ := copyFixture()
	for _, change := range []func(*CopyOptions){
		func(p *CopyOptions) { p.Socket = "" },
		func(p *CopyOptions) { p.Socket = "tmp/db" },
		func(p *CopyOptions) { p.Socket = "/tmp,host" },
		func(p *CopyOptions) { p.Socket = "/tmp\x00a" },
		func(p *CopyOptions) { p.Port = 0 },
		func(p *CopyOptions) { p.Port = 65536 },
		func(p *CopyOptions) { p.Port = -50 },
		func(p *CopyOptions) { p.Database = "" },
		func(p *CopyOptions) { p.Database = "x\x00y" },
		func(p *CopyOptions) { p.SourceMajor = 13 },
		func(p *CopyOptions) { p.SourceMajor = 19 },
		func(p *CopyOptions) { p.StableCopy = false },
	} {
		bad := o
		change(&bad)
		if bad.Validate() == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	for _, port := range []int{1, 65535} {
		o.Port = port
		for major := 14; major <= 18; major++ {
			o.SourceMajor = major
			if err := o.Validate(); err != nil {
				t.Errorf("valid %+v rejected: %v", o, err)
			}
		}
	}
}

func TestSourceCopyStable(t *testing.T) {
	for _, count := range []int{1, 3, 50, 51, maxCopyDatabases} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			t.Parallel()
			o, s := copyFixture()
			s.Members = []copyDB{s.DB}
			for i := 1; i < count; i++ {
				s.Members = append(s.Members, copyDB{uint32(5 + i), fmt.Sprintf("team %d", i), true, false})
			}
			var seen []string
			report := surveyCopy(t.Context(), o, func(_ context.Context, r copyRequest) (copySnapshot, error) {
				seen = append(seen, r.DB.Name)
				if len(seen) == 1 && r.Expected != (copyServer{}) {
					t.Fatal("unexpected prior observation")
				}
				if len(seen) > 1 && r.Expected != s.ID {
					t.Fatal("source changed")
				}
				if r.Inventory != (len(seen) == 1 || len(seen) == count+2) {
					t.Fatal("inventory scope")
				}
				s.DB = r.DB
				if r.Inventory {
					s.DB = s.Members[0]
				}
				return s, nil
			})
			if !report.Complete || report.Blockers != 0 || len(report.Databases) != count ||
				len(seen) != count+2 || report.Status != Pass || report.Required != count ||
				seen[0] != o.Database || seen[len(seen)-1] != o.Database {
				t.Fatalf("%d members, %d calls, got %q", count, len(seen), report.Summary())
			}
			if !strings.Contains(report.Summary(), "pg_upgrade") {
				t.Fatal("missing remaining task")
			}
		})
	}
}

func TestSourceCopyBounds(t *testing.T) {
	for _, mode := range []string{"empty", "duplicate", "names", "oversize", "no anchor", "unknown", "old"} {
		o, s := copyFixture()
		switch mode {
		case "empty":
			s.Members = nil
		case "duplicate":
			s.Members[2].OID = s.DB.OID
		case "names":
			s.Members[2].Name = s.DB.Name
		case "oversize":
			for i := 0; i < maxCopyDatabases; i++ {
				s.Members = append(s.Members, copyDB{uint32(20000 + i), fmt.Sprint(i), true, false})
			}
		case "no anchor":
			s.Members = s.Members[:1]
		case "unknown":
			s.ID.System = ""
		case "old":
			s.ID.Version = 170012
		}
		n := 0
		r := surveyCopy(t.Context(), o, func(context.Context, copyRequest) (copySnapshot, error) {
			n++
			return s, nil
		})
		if n != 1 || r.Complete || r.Status != Unknown || r.Problem == "" || r.Blockers != 0 {
			t.Errorf("%s: %d calls, %s", mode, n, r.Summary())
		}
	}
}

func TestSourceCopyMixed(t *testing.T) {
	o, s := copyFixture()
	s.Members[0].Allowed = false
	calls := []string{}
	r := surveyCopy(t.Context(), o, func(_ context.Context, q copyRequest) (copySnapshot, error) {
		calls = append(calls, q.DB.Name)
		if q.Inventory {
			return s, nil
		}
		part := s
		part.Checks = slices.Clone(s.Checks)
		part.DB = q.DB
		if q.DB.Name == "postgres" {
			return part, errors.New("fixture_diagnostic")
		}
		part.Checks[1] = Check{ID: "routine_settings", Status: Block, Total: 51, Rows: []Row{
			{"object": "public.other(integer)", "name": "escape_string_warning"},
		}}
		return part, nil
	})
	if !slices.Equal(calls, []string{"postgres", "postgres", "Sib\nling", "postgres"}) ||
		r.Status != Block || r.Complete || r.Blockers != 51 || r.Required != 3 || len(r.Databases) != 3 {
		t.Fatalf("lost mixed state: %q, %+v", calls, r)
	}
	if r.Databases[0].Gap == "" || r.Databases[1].Gap == "" || r.Databases[2].Gap != "" {
		t.Fatal("wrong list of unobserved databases")
	}
	if r.Databases[1].Checks[1].Status != Pass || r.Databases[2].Checks[1].Total != 51 {
		t.Fatal("one database changed another member's routine findings")
	}
	data, err := json.Marshal(r)
	if err != nil || strings.Contains(string(data), "fixture_diagnostic") {
		t.Fatal("diagnostic in JSON")
	}
	for _, word := range []string{"51", "incomplete", "Sib\\nling", "public.other(integer)",
		"escape_string_warning"} {
		if !strings.Contains(r.Summary(), word) || strings.Contains(r.Summary(), "\n") {
			t.Errorf("summary missing %q: %q", word, r.Summary())
		}
	}
}

func TestSourceCopyDrift(t *testing.T) {
	for _, kind := range []string{"rename", "new", "removed", "recreated", "closed", "template",
		"system", "version", "restart", "wrong db", "missing close", "wrong oid"} {
		t.Run(kind, func(t *testing.T) {
			o, s := copyFixture()
			n := 0
			out := surveyCopy(t.Context(), o, func(_ context.Context, q copyRequest) (copySnapshot, error) {
				n++
				if n == 1 {
					return s, nil
				}
				part := s
				if !q.Inventory {
					part.DB = q.DB
				}
				if !q.Inventory && q.DB.OID != 16398 {
					return part, nil
				}
				if q.Inventory {
					part.Members = changedInventory(kind, s.Members)
				}
				switch kind {
				case "system":
					part.ID.System = "18"
				case "version":
					part.ID.Version++
				case "restart":
					part.ID.Started++
				case "wrong db":
					part.DB.Name = "other"
				case "wrong oid":
					part.DB.OID++
				case "missing close":
					if q.Inventory {
						return part, errors.New("fixture_diagnostic")
					}
				}
				return part, nil
			})
			want := Unknown
			if kind == "closed" {
				want = Block // This same-server change is a known pg_upgrade refusal.
			}
			if out.Complete || out.Status != want || out.Problem == "" ||
				strings.Contains(out.Problem, "fixture_diagnostic") {
				t.Fatal("drift accepted or unexplained", out)
			}
		})
	}
}

func changedInventory(kind string, m []copyDB) []copyDB {
	out := slices.Clone(m)
	switch kind {
	case "rename":
		out[2].Name = "other"
	case "new":
		out = append(out, copyDB{16399, "other", true, false})
	case "removed":
		out = out[:2]
	case "recreated":
		out[2].OID++
	case "closed":
		out[2].Allowed = false
	case "template":
		out[2].Template = true
	}
	return out
}

func TestSourceCopyGaps(t *testing.T) {
	for _, kind := range []string{"partial", "unknown", "incomplete", "duplicate", "zero", "error"} {
		o, s := copyFixture()
		out := surveyCopy(t.Context(), o, func(_ context.Context, q copyRequest) (copySnapshot, error) {
			if q.Inventory {
				return s, nil
			}
			part := s
			part.Checks = slices.Clone(s.Checks)
			part.DB = q.DB
			if q.DB.Name == "postgres" {
				switch kind {
				case "partial":
					part.Checks = part.Checks[1:]
				case "unknown":
					part.Checks[2].Status = Unknown
				case "incomplete":
					part.Checks[3].Incomplete = true
				case "duplicate":
					part.Checks[2] = part.Checks[1]
				case "zero":
					part.Checks[0].Status = ""
				case "error":
					return copySnapshot{}, errors.New("connection lost")
				}
			}
			return part, nil
		})
		if out.Complete || out.Status != Unknown || len(out.Databases) != 3 ||
			out.Databases[1].Gap == "" || out.Databases[2].Gap != "" {
			t.Errorf("%s accepted: %+v", kind, out)
		}
	}
}

func TestSourceCopyStop(t *testing.T) {
	for _, kind := range []string{"timeout", "context", "deadline", "before"} {
		o, s := copyFixture()
		ctx, cancel := context.WithCancel(t.Context())
		if kind == "before" {
			cancel()
		}
		n := 0
		out := surveyCopy(ctx, o, func(_ context.Context, q copyRequest) (copySnapshot, error) {
			n++
			if q.Inventory {
				return s, nil
			}
			s.DB = q.DB
			s.Checks[0] = Check{ID: "database_defaults", Status: Block, Total: 1}
			s.Checks = s.Checks[:1]
			if kind == "timeout" {
				return s, &pgconn.PgError{Code: "57014"}
			}
			if kind == "context" {
				cancel()
				return s, ctx.Err()
			}
			return s, context.DeadlineExceeded
		})
		cancel()
		if out.Complete || out.Problem == "" || out.Status == Pass {
			t.Fatalf("stopped job complete: %+v", out)
		}
		if kind == "before" {
			if n != 0 {
				t.Fatal("opened after stop")
			}
		} else if n != 2 || len(out.Databases) != 3 || out.Blockers != 1 || out.Databases[2].Gap == "" {
			t.Errorf("%s: %d calls, %+v", kind, n, out)
		}
	}
}
