package coordinator

import (
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/evidence/workpack"
	"github.com/pg-sage/sidecar/internal/histstore"
	"github.com/pg-sage/sidecar/internal/retention"
	"github.com/pg-sage/sidecar/internal/review/rubric"
	"github.com/pg-sage/sidecar/internal/testsupport/histfixture"
)

func retentionReview(t *testing.T, p *histfixture.Pair) (*Coordinator, int64) {
	t.Helper()
	cfg := config.DefaultConfig()
	cfg.Review.DeepReview.Enabled = true
	cfg.Review.ModelPass = config.ReviewModelPassOff
	cfg.Retention.WorkloadPacksDays = 1
	c := &Coordinator{Config: cfg, Database: "monitored", Owner: "worker", Pool: p.Monitored}
	return c, anotherGrade(t, c)
}

func TestReviewRetentionAcrossPackRefresh(t *testing.T) {
	for _, mode := range histfixture.Modes() {
		t.Run(string(mode), func(t *testing.T) {
			p := histfixture.NewPair(t)
			p.Switch(t, mode)
			ctx := t.Context()
			db := p.Monitored
			if mode == histstore.ModeMeta {
				db = p.Meta
			}
			seedPackAge(t, db)
			c, id := retentionReview(t, p)
			old := waitForHourlyEvidence(t, c, id)
			if err := Control(ctx, c.Pool, c.Database, id, "resume"); err != nil {
				t.Fatal(err)
			}
			e, err := c.claim(ctx, 0)
			if err != nil || e == nil {
				t.Fatalf("reclaim: %v", err)
			}
			pack, err := e.capturePack(ctx, time.Now().UTC().Truncate(time.Hour))
			if err != nil || pack == nil || pack.ContentSHA256 == old {
				t.Fatalf("missing refreshed pack: %v", err)
			}
			if err = e.finish(ctx, "waiting_observation", "awaiting evidence"); err != nil {
				t.Fatal(err)
			}
			if err = Control(ctx, c.Pool, c.Database, id, "pause"); err != nil {
				t.Fatal(err)
			}
			v := readEpisode(t, c, id, "waiting_operator")
			if mode == histstore.ModeMeta {
				checkRemoteProtection(t, db, v)
			}
			checkPackSweep(t, c, db, old, v, mode)
		})
	}
}

// A disposable pair has its own databases. Supply historical build times
// before insertion, keeping the saved evidence immutable through both sweeps.
func seedPackAge(t *testing.T, db *pgxpool.Pool) {
	t.Helper()
	_, err := db.Exec(t.Context(), `CREATE FUNCTION public.seed_pack_age() RETURNS trigger
 LANGUAGE plpgsql AS $$ BEGIN
 NEW.built_at := now() - interval '7 days';
 RETURN NEW;
 END $$;
 CREATE TRIGGER seed_pack_age BEFORE INSERT ON sage.workload_packs
 FOR EACH ROW EXECUTE FUNCTION public.seed_pack_age()`)
	if err != nil {
		t.Fatal(err)
	}
}

func checkRemoteProtection(t *testing.T, db *pgxpool.Pool, v *View) {
	t.Helper()
	ctx := t.Context()
	var n int
	err := db.QueryRow(ctx, `SELECT count(*) FROM sage.review_pack_hold h
 JOIN sage.workload_packs p ON h.pack_id=p.id
 WHERE p.database_id=$1 AND h.expires_at=$2`, histfixture.DatabaseID, v.Deadline).Scan(&n)
	if err != nil || n != 2 {
		t.Fatalf("missing scoped references through the original deadline: %d %v", n, err)
	}
	// A delete that selected the row just before the hold committed must
	// still fail at the FK check. Never drop the pack from under its reader.
	_, err = db.Exec(ctx, `DELETE FROM sage.workload_packs WHERE database_id=$1
 AND content_sha256=$2`, histfixture.DatabaseID, v.Pack)
	var pg *pgconn.PgError
	if !errors.As(err, &pg) || pg.Code != "23503" {
		t.Fatalf("concurrent delete could remove remote evidence: %v", err)
	}
	// A different database in the same store has the same digest.
	tag, err := db.Exec(ctx, `INSERT INTO sage.workload_packs
 (database_id,window_from,window_to,format,content_sha256,tier,bytes,built_at,built_by,
  manifest,body)
 SELECT $2,window_from,window_to,format,content_sha256,tier,bytes,built_at,built_by,
  manifest,body FROM sage.workload_packs WHERE database_id=$1 AND content_sha256=$3`,
		histfixture.DatabaseID, histfixture.OtherDatabaseID, v.Pack)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("unrelated database: %v %v", tag, err)
	}
}

func checkPackSweep(t *testing.T, c *Coordinator, db *pgxpool.Pool,
	old string, v *View, mode histstore.Mode) {
	t.Helper()
	ctx := t.Context()
	var oldEnough bool
	err := db.QueryRow(ctx, `SELECT count(*)>=2 AND bool_and(built_at < now()-interval '1 day')
 FROM sage.workload_packs`).Scan(&oldEnough)
	if err != nil || !oldEnough {
		t.Fatalf("pack age did not cross the retention cutoff: %v", err)
	}
	cleaner := retention.New(db, c.Config, func(level, format string, args ...any) {
		if level == "ERROR" {
			t.Errorf(format, args...)
		}
	})
	if mode == histstore.ModeMeta {
		cleaner = cleaner.ForHistoryStore()
	}
	cleaner.RunOnce(ctx)
	assertPackCount(t, db, 2)
	for _, hash := range []string{old, v.Pack} {
		if _, p, err := workpack.Load(ctx, c.Pool, hash); err != nil || p == nil {
			t.Fatalf("cited pack unreadable: %v", err)
		}
	}
	_, err = c.Pool.Exec(ctx, `UPDATE sage.review_investigation SET deadline=now()
 WHERE run_id=$1`, v.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if err = c.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	readEpisode(t, c, v.RunID, "expired")
	if mode == histstore.ModeMeta {
		_, err = db.Exec(ctx, `UPDATE sage.review_pack_hold SET expires_at=now()-interval '2 days'`)
		if err != nil {
			t.Fatal(err)
		}
	}
	cleaner.RunOnce(ctx)
	assertPackCount(t, db, 0)
}

func assertPackCount(t *testing.T, db *pgxpool.Pool, want int) {
	t.Helper()
	var n int
	err := db.QueryRow(t.Context(), "SELECT count(*) FROM sage.workload_packs").Scan(&n)
	if err != nil || n != want {
		t.Fatalf("want %d retained packs, got %d err=%v", want, n, err)
	}
}

func TestReviewRetentionUnavailableRemoteStore(t *testing.T) {
	p := histfixture.NewPair(t)
	p.Switch(t, histstore.ModeMeta)
	ctx := t.Context()
	c, id := retentionReview(t, p)
	if _, err := p.Meta.Exec(ctx, "DROP TABLE sage.review_pack_hold"); err != nil {
		t.Fatal(err)
	}
	err := c.Run(ctx, rubric.Outcome{RunID: id})
	var pg *pgconn.PgError
	if !errors.As(err, &pg) || pg.Code != "42P01" {
		t.Fatalf("missing remote protection was ignored: %v", err)
	}
	v := readEpisode(t, c, id, "failed")
	if v.Pack != "" || v.Plan != nil || v.Usage.Runs != 0 || v.Observation != nil {
		t.Fatalf("unprotected evidence was bound or used: %+v", v)
	}
}
