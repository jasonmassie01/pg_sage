package scorecard

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/review/reviewtest"
	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

func TestQualificationReadUsesFilteredLimit(t *testing.T) {
	pool, ctx := livePool(t)
	s := NewStore(pool)
	for _, tc := range []struct {
		model string
		n     int
	}{
		{"provider/m1", 10000}, {"other", 2100},
	} {
		_, err := pool.Exec(ctx, `WITH r AS (INSERT INTO sage.review_run
 (database_name,kind,rubric_version,status,finished_at)
 SELECT 'shop','review','pg_sage-rubric/1','done',now() FROM generate_series(1,$1::int)
 RETURNING id)
 INSERT INTO sage.review_model_run(run_id,attempt,role,model,prompt_version,
 pack_hash,output_sha256,status)
 SELECT id,1,'rank',$2,'review-03a/1',$3,$3,'done' FROM r`,
			tc.n, tc.model, reviewtest.Hex64)
		require.NoError(t, err)
	}
	seed(t, ctx, pool, reviewtest.Review{Database: "shop", Models: []string{"m1", "m2"}})
	seed(t, ctx, pool, reviewtest.Review{Database: "shop", Models: []string{"m1"}, Status: "partial"})
	card, err := s.ReadForGate(ctx, "shop", "m1", 10000, nil)
	require.NoError(t, err)
	require.Equal(t, 10000, card.Reviews)
	require.Equal(t, []string{"m1"}, card.PerReview[0].Run.Models)
	fixture, err := s.ReadForGate(ctx, "shop", "m1", 10000, []string{"shop"})
	require.NoError(t, err)
	require.Equal(t, 0, fixture.Reviews)
	limited, err := s.Read(ctx, "shop", time.Time{}, nil)
	require.NoError(t, err)
	require.Equal(t, MaxReviews, limited.Reviews)
	require.True(t, limited.Truncated)
}

func TestQualificationReadRefusesInvalidInputs(t *testing.T) {
	db := &failingDB{err: errors.New("offline")}
	for _, tc := range []struct {
		model string
		n     int
	}{{"m", 0}, {"m", 10001}, {"", 1}} {
		_, err := NewStore(db).ReadForGate(context.Background(), "shop", tc.model, tc.n, nil)
		require.True(t, errors.Is(err, ErrInvalid))
	}
	require.Empty(t, db.seen)
	_, err := NewStore(db).ReadForGate(context.Background(), "shop", "m", 10000, nil)
	require.True(t, errors.Is(err, db.err))
	require.Equal(t, 1, len(db.seen))
}
