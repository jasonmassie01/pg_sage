package upgradecheck

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// The prior suite covers two simultaneous independent snapshots. Here every
// subcase uses its own input slice against the same read-only catalog snapshot.
func TestReadCopySharedRequiredCatalog(t *testing.T) {
	base := cleanShared(t).on18()
	for major := 14; major <= 18; major++ {
		src := base.withOlderDefaults(major)
		clean := requireShared(t, readCopyShared(t.Context(), src, major))[1]
		if clean.Status != Pass || clean.Incomplete || clean.Total != 0 {
			t.Fatalf("PG%d complete projection: %+v", major, clean)
		}
		for i, r := range src.active {
			name := r["name"]
			if name == "unrelated_private" {
				continue
			}
			absent := src
			absent.active = slices.Delete(slices.Clone(src.active), i, i+1)
			checkSharedSourceGap(t, major, absent, name)
			if name == "promote_trigger_file" {
				// An unset default is valid. Its row must still exist.
				continue
			}
			empty := src
			empty.active = slices.Clone(src.active)
			empty.active[i] = maps.Clone(r)
			delete(empty.active[i], "setting")
			checkSharedSourceGap(t, major, empty, name)
		}
	}
}

func checkSharedSourceGap(t *testing.T, major int, q sharedProjection, name string) {
	t.Helper()
	before := requireShared(t, readCopyShared(t.Context(), q, major))[1]
	if before.Status != Unknown || !before.Incomplete || before.Total != 0 ||
		!strings.Contains(before.Reason, name) {
		t.Errorf("PG%d missing %s needs a named gap: %+v", major, name, before)
	}
	q.files = []Row{{"name": "escape_string_warning", "setting": "on"}}
	after := requireShared(t, readCopyShared(t.Context(), q, major))[1]
	if after.Status != Warn || !after.Incomplete || after.Total != 1 ||
		!strings.Contains(after.Reason, name) {
		t.Errorf("PG%d missing %s with file risk: %+v", major, name, after)
	}
	requireCopySetting(t, after, "configuration file", "server", "escape_string_warning")
}

func TestReadCopySharedMissingOverrideValue(t *testing.T) {
	base := cleanShared(t).on18()
	for _, major := range []int{14, 18} {
		src := base.withOlderDefaults(major)
		for i, r := range src.active {
			if r["name"] == "unrelated_private" {
				continue
			}
			for _, origin := range []string{"configuration file", "command line"} {
				q := src
				q.active = slices.Clone(src.active)
				q.active[i] = Row{"name": r["name"], "source": origin}
				checkSharedUncertainOverride(t, q, major, r["name"], origin)
			}
		}
	}
}

func checkSharedUncertainOverride(t *testing.T, q sharedProjection, major int,
	name, origin string) {
	t.Helper()
	c := requireShared(t, readCopyShared(t.Context(), q, major))[1]
	if !c.Incomplete || !strings.Contains(c.Reason, name) {
		t.Errorf("missing value for %s at %s needs a gap: %+v", name, origin, c)
	}
	if name == stringMode {
		if c.Status != Unknown || c.Total != 0 {
			t.Errorf("unknown string mode is not a confirmed incompatibility: %+v", c)
		}
		return
	}
	if c.Status != Warn || c.Total != 1 {
		t.Errorf("missing value lost the known %s override at %s: %+v", name, origin, c)
	}
	requireCopySetting(t, c, origin, "server", name)
	q.files = []Row{{"name": name, "setting": "734219"}}
	count := 1
	if origin == "command line" {
		count++
	}
	c = requireShared(t, readCopyShared(t.Context(), q, major))[1]
	if c.Status != Warn || !c.Incomplete || c.Total != count || !strings.Contains(c.Reason, name) {
		t.Errorf("overlapping %s settings lost an origin or gap: %+v", name, c)
	}
	requireCopySetting(t, c, origin, "server", name)
	requireCopySetting(t, c, "configuration file", "server", name)
}

func TestReadCopySharedFileNulls(t *testing.T) {
	q := cleanShared(t).on18()
	for _, name := range []string{stringMode, "io_workers", "escape_string_warning", testLockName} {
		q.files = []Row{{"name": name}, {"name": "unrelated_private"}}
		c := requireShared(t, readCopyShared(t.Context(), q, 18))[1]
		if !c.Incomplete || !strings.Contains(c.Reason, "file") ||
			!strings.Contains(c.Reason, name) {
			t.Errorf("NULL file input for %s must appear as a named gap: %+v", name, c)
		}
		if name == stringMode {
			if c.Status != Unknown || c.Total != 0 {
				t.Errorf("unknown file string mode cannot establish a conflict: %+v", c)
			}
			continue
		}
		if c.Status != Warn || c.Total != 1 {
			t.Errorf("NULL file value must retain the recognized override: %+v", c)
		}
		requireCopySetting(t, c, "configuration file", "server", name)
	}
	q.files = []Row{{"name": stringMode}, {"name": stringMode, "setting": "off"},
		{"name": "io_workers", "error": "private_parser_message"}}
	c := requireShared(t, readCopyShared(t.Context(), q, 18))[1]
	if c.Status != Warn || !c.Incomplete || c.Total != 2 || !strings.Contains(c.Reason, "file") {
		t.Errorf("parser error or NULL removed confirmed file conflicts: %+v", c)
	}
	requireCopySetting(t, c, "configuration file", "server", stringMode)
	requireCopySetting(t, c, "configuration file", "server", "io_workers")
	q.files = []Row{{"name": "unrelated_private"}}
	c = requireShared(t, readCopyShared(t.Context(), q, 18))[1]
	if c.Status != Pass || c.Total != 0 || c.Incomplete {
		t.Errorf("unrelated NULL setting changed the verdict: %+v", c)
	}
}

// Roll the selected savepoint back after a successful query and simulate
// a canceled release. The parent transaction remains available for controls.
type failedSharedRelease struct {
	pgx.Tx
	at, attempts, discarded int
}

func (s *failedSharedRelease) Begin(ctx context.Context) (pgx.Tx, error) {
	s.attempts++
	sp, err := s.Tx.Begin(ctx)
	if err != nil || s.attempts != s.at {
		return sp, err
	}
	return sharedReleaseError{sp, s}, nil
}

type sharedReleaseError struct {
	pgx.Tx
	parent *failedSharedRelease
}

func (sp sharedReleaseError) Commit(ctx context.Context) error {
	if err := sp.Tx.Rollback(ctx); err != nil {
		return err
	}
	sp.parent.discarded++
	return &pgconn.PgError{Code: "57014", Message: "private_release_message"}
}

func TestReadCopySharedReleaseBoundary(t *testing.T) {
	q := cleanShared(t).on18()
	q.names = 1
	q.files = []Row{{"name": stringMode, "setting": "off"}}
	q.active[1]["source"] = "command line"
	for at := 1; at <= 6; at++ {
		lost := &failedSharedRelease{Tx: q, at: at}
		got := requireShared(t, readCopyShared(t.Context(), lost, 18))
		index := []int{0, 0, 0, 1, 1, 2}[at-1]
		if lost.discarded != 1 || lost.attempts != at || got[index].SQLState != "57014" {
			t.Fatalf("probe %d had %d attempts and %d lost releases: %+v",
				at, lost.attempts, lost.discarded, got[index])
		}
		requireReleasedShared(t, got, at-1)
		ctx, cancel := context.WithCancel(t.Context())
		done := &copyInterruptTx{Tx: q, stop: at, cancel: cancel}
		after := readCopyShared(ctx, done, 18)
		cancel()
		if done.attempts != at {
			t.Fatalf("canceled after %d releases but attempted %d", at, done.attempts)
		}
		requireReleasedShared(t, requireShared(t, after), at)
	}
}

func requireReleasedShared(t *testing.T, got []Check, n int) {
	t.Helper()
	objects, startup, checksum := got[0], got[1], got[2]
	if objects.Total != min(n, 3) || objects.Incomplete != (n < 3) ||
		(n == 0 && objects.Status != Unknown) || (n > 0 && objects.Status != Block) {
		t.Errorf("object evidence after %d releases: %+v", n, objects)
	}
	if startup.Total != max(0, min(n-3, 2)) || startup.Incomplete != (n < 5) ||
		(n < 4 && startup.Status != Unknown) || (n >= 4 && startup.Status != Warn) {
		t.Errorf("startup evidence after %d releases: %+v", n, startup)
	}
	if n >= 4 {
		requireCopySetting(t, startup, "configuration file", "server", stringMode)
	}
	if n >= 5 {
		requireCopySetting(t, startup, "command line", "server", testLockName)
	}
	if n == 6 {
		requireCopyInitdb(t, checksum, "--data-checksums")
	} else if checksum.Status != Unknown || !checksum.Incomplete || checksum.Total != 0 {
		t.Errorf("unconfirmed checksum after %d releases: %+v", n, checksum)
	}
}
