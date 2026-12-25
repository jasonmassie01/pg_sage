package tuning

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
)

// Exercise the actual statement, including the argument to the set-returning
// function. A text-fetching call fails instead of being hidden by projection.
// No shared state or concurrent mutations. TestPostgresStore_QueryStates covers
// the real extension, hints, absent statements, empty requests and thresholds.
func TestQueryStateCountersOnly(t *testing.T) {
	pool := dbPool(t)
	name := pgx.Identifier{freshSchema(t, pool), "counters"}.Sanitize()
	mustExec(t, pool, `CREATE FUNCTION `+name+`(texts boolean)
		RETURNS TABLE (dbid oid, queryid bigint, calls bigint, mean_exec_time float8,
		               mean_plan_time float8, temp_blks_written bigint)
		LANGUAGE plpgsql AS $$
		BEGIN
			IF texts IS DISTINCT FROM FALSE THEN
				RAISE EXCEPTION 'statement text requested';
			END IF;
			RETURN QUERY SELECT oid, -90551::bigint, 4::bigint, 151::float8, 0::float8, 0::bigint
				FROM pg_catalog.pg_database WHERE datname = pg_catalog.current_database();
			RETURN QUERY SELECT 0::oid, -90552::bigint, 10::bigint, 151::float8, 0::float8, 0::bigint;
		END $$`)
	for _, id := range []int64{-90551, -90552} {
		var key int64
		var st QueryState
		err := pool.QueryRow(context.Background(), queryStatesSQL(name), []int64{id}, 4, 3).
			Scan(&key, &st.Present, &st.Admitted, &st.HintStatus)
		if err != nil {
			t.Fatalf("read counters for %d: %v", id, err)
		}
		want := id == -90551
		if key != id || st.Present != want || st.Admitted != want || st.HintStatus != "" {
			t.Fatalf("id %d: got %d %+v, want present and eligible = %t", id, key, st, want)
		}
	}
}
