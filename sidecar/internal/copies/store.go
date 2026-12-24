package copies

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/provider"
)

var (
	ErrNotFound = errors.New("unknown or retired copy")
	ErrChanged  = errors.New("copy is connected or has not been reported missing")
)

const liveSQL = `/* pg_sage copies */ SELECT
 CASE WHEN EXISTS(SELECT 1 FROM pg_catalog.pg_replication_slots s
 WHERE s.active_pid=r.pid AND s.slot_type='logical') THEN 'logical' ELSE 'standby' END,
 coalesce(nullif(r.application_name,''),'(no name)'),coalesce(r.client_addr::text,'local'),
 CASE WHEN r.state IS NULL THEN NULL ELSE coalesce(date_part('epoch',r.replay_lag),
 CASE WHEN r.replay_lsn=CASE WHEN pg_catalog.pg_is_in_recovery()
 THEN pg_catalog.pg_last_wal_receive_lsn() ELSE pg_catalog.pg_current_wal_lsn() END
 THEN 0.0 ELSE -1.0 END) END::float8
 FROM pg_catalog.pg_stat_replication r WHERE r.state IS DISTINCT FROM 'backup'
 AND coalesce(r.application_name,'') !~ '^pg_[0-9]+_sync_[0-9]+_[0-9]+$'
 AND coalesce(r.application_name,'') NOT IN ('pg_receivewal','barman_receive_wal')
 LIMIT 201`

const auroraSQL = `/* pg_sage copies */ SELECT 'reader',server_id::text,'local',
 coalesce(replica_lag_in_msec::float8/1000,-1)
 FROM pg_catalog.aurora_replica_status() WHERE session_id<>'MASTER_SESSION_ID' LIMIT 201`

func readCurrent(ctx context.Context, tx pgx.Tx, platform string) ([]Reading, error) {
	queries := []string{liveSQL}
	if provider.Canonical(platform) == provider.Aurora {
		queries = append(queries, auroraSQL)
	}
	var out []Reading
	seen := map[Key]bool{}
	for _, q := range queries {
		rows, err := tx.Query(ctx, q)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var r Reading
			if err = rows.Scan(&r.Kind, &r.Name, &r.Addr, &r.LagSeconds); err != nil {
				rows.Close()
				return nil, fmt.Errorf("incomplete replica visibility: %w", err)
			}
			if !r.Valid() || seen[r.Key] || len(out) >= 200 {
				rows.Close()
				return nil, errors.New("invalid, ambiguous or incomplete replica identities")
			}
			seen[r.Key] = true
			out = append(out, r)
		}
		rows.Close()
		if err = rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

const rememberSQL = `INSERT /* pg_sage copies */
INTO sage.copy_seen AS c(kind,name,addr,first_seen,last_seen,known,gone,returned_at,
 lagging,lag_seconds) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
 ON CONFLICT(db_name,kind,name,addr) DO UPDATE SET
 first_seen=excluded.first_seen,last_seen=excluded.last_seen,known=excluded.known,
 gone=excluded.gone,returned_at=excluded.returned_at,lagging=excluded.lagging,
 lag_seconds=excluded.lag_seconds,retired_at=NULL,retired_by=''`

func save(ctx context.Context, tx pgx.Tx, book map[Key]Seen) error {
	batch := &pgx.Batch{}
	for _, x := range book {
		if x.Retired {
			continue
		}
		batch.Queue(rememberSQL, x.Kind, x.Name, x.Addr, x.First, x.Last, x.Known, x.Gone, x.Returned,
			x.Lagging, x.LagSeconds)
	}
	if batch.Len() == 0 {
		return nil
	}
	return tx.SendBatch(ctx, batch).Close()
}

func history(ctx context.Context, tx pgx.Tx) (map[Key]Seen, error) {
	const sql = `/* pg_sage copies */ SELECT kind,name,addr,first_seen,last_seen,known,gone,
 returned_at,lagging,lag_seconds,retired_at IS NOT NULL FROM sage.copy_seen
 WHERE db_name=current_database() LIMIT 201`
	rows, err := tx.Query(ctx, sql)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	book := map[Key]Seen{}
	for rows.Next() {
		var x Seen
		if err = rows.Scan(&x.Kind, &x.Name, &x.Addr, &x.First, &x.Last, &x.Known, &x.Gone,
			&x.Returned, &x.Lagging, &x.LagSeconds, &x.Retired); err != nil {
			return nil, err
		}
		if len(book) >= 200 {
			return nil, errors.New("copy history incomplete")
		}
		book[x.Key] = x
	}
	return book, rows.Err()
}

const coverageSQL = `/* pg_sage copies */
 INSERT INTO sage.copy_coverage AS c(db_oid,first_seen,last_seen,provider)
 SELECT oid,now(),now(),$1 FROM pg_catalog.pg_database WHERE datname=current_database()
 ON CONFLICT(db_name) DO UPDATE SET provider=excluded.provider,
 db_oid=excluded.db_oid,last_seen=clock_timestamp(),
 first_seen=CASE WHEN c.db_oid<>excluded.db_oid OR c.provider<>excluded.provider
 OR c.last_seen<now()-interval '1 day' THEN now() ELSE c.first_seen END
 RETURNING first_seen,last_seen`

func Record(ctx context.Context, pool *pgxpool.Pool, platform string, days int) (Status, error) {
	if pool == nil {
		return Status{}, errors.New("no database pool")
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	var out Status
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var start, at time.Time
		if err := tx.QueryRow(ctx, coverageSQL, platform).Scan(&start, &at); err != nil {
			return err
		}
		live, err := readCurrent(ctx, tx, platform)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `/* pg_sage copies */ DELETE FROM sage.copy_seen
 WHERE db_name=current_database() AND last_seen<now()-make_interval(days=>$1)
 AND (NOT gone OR retired_at IS NOT NULL)`, max(days+7, 90))
		if err != nil {
			return err
		}
		book, err := history(ctx, tx)
		if err != nil {
			return err
		}
		for old, next := range moves(book, live, at) {
			_, err = tx.Exec(ctx, `/* pg_sage copies */ DELETE FROM sage.copy_seen
 WHERE db_name=current_database() AND kind=$1 AND name=$2 AND addr=$3`,
				old.Kind, old.Name, old.Addr)
			if err != nil {
				return err
			}
			book[next] = book[old]
			delete(book, old)
		}
		advance(book, live, at)
		if len(book) > 200 {
			return errors.New("copy history would exceed 200 rows")
		}
		if err = save(ctx, tx, book); err != nil {
			return err
		}
		out = assess(book, start, at, platform, days)
		return nil
	})
	return out, err
}

// Retire records an operator's answer only. It changes no PostgreSQL copy,
// replication process, subscription or slot.
func Retire(ctx context.Context, pool *pgxpool.Pool, k Key, actor string) error {
	if pool == nil || !k.Valid() || actor == "" {
		return ErrNotFound
	}
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var platform string
		err := tx.QueryRow(ctx, `/* pg_sage copies */ SELECT provider FROM sage.copy_coverage
 WHERE db_name=current_database() AND db_oid=(SELECT oid FROM pg_catalog.pg_database
 WHERE datname=current_database()) FOR UPDATE`).Scan(&platform)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		xs, err := history(ctx, tx)
		if err != nil {
			return err
		}
		x, ok := xs[k]
		if !ok || x.Retired {
			return ErrNotFound
		}
		if !x.Gone {
			return ErrChanged
		}
		live, err := readCurrent(ctx, tx, platform)
		if err != nil {
			return err
		}
		for _, v := range live {
			if v.Kind == k.Kind && v.Name == k.Name {
				return ErrChanged
			}
		}
		const retireSQL = `/* pg_sage copies */ WITH changed AS (
 UPDATE sage.copy_seen SET retired_at=clock_timestamp(),retired_by=$4
 WHERE db_name=current_database() AND kind=$1 AND name=$2 AND addr=$3
 AND gone AND retired_at IS NULL RETURNING *
 ) INSERT INTO sage.copy_retirements(kind,name,addr,last_seen,retired_at,actor)
 SELECT kind,name,addr,last_seen,retired_at,retired_by FROM changed`
		tag, err := tx.Exec(ctx, retireSQL, k.Kind, k.Name, k.Addr, actor)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrChanged
		}
		return err
	})
}
