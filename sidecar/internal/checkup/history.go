package checkup

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Changes struct {
	Days  int      `json:"days"`
	New   []string `json:"new"`
	Fixed []string `json:"fixed"`
}

func openIDs(in Input) []string {
	ids := []string{}
	for _, i := range in.Issues {
		if !i.Note && i.ID != "" && i.Category != "agent_ask" {
			ids = append(ids, i.ID)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

const saveDay = `WITH expire AS (DELETE FROM sage.checkup_day
 WHERE database_name=$1 AND day < ($2::timestamptz AT TIME ZONE 'UTC')::date-399)
 INSERT INTO sage.checkup_day AS d(database_name,day,checked_at,to_fix,cant_tell,ok,open_ids,evidence)
 VALUES ($1,($2::timestamptz AT TIME ZONE 'UTC')::date,$2,$3,$4,$5,$6,$7)
 ON CONFLICT(database_name,day) DO UPDATE SET checked_at=excluded.checked_at,to_fix=excluded.to_fix,
 cant_tell=excluded.cant_tell,ok=excluded.ok,open_ids=excluded.open_ids,evidence=excluded.evidence
 WHERE d.checked_at<=excluded.checked_at`

func Save(ctx context.Context, pool *pgxpool.Pool, db string, in Input) error {
	if db == "" || in.Now.IsZero() || in.Offline || in.Incomplete || pool == nil {
		return errors.New("missing live check-up")
	}
	raw, err := json.Marshal(in.Receipts)
	if err != nil {
		return err
	}
	r := Build(in)
	_, err = pool.Exec(ctx, saveDay, db, in.Now, r.ToFix, r.Unknown, r.OK, openIDs(in), raw)
	return err
}

func Latest(ctx context.Context, pool *pgxpool.Pool, db string) (map[string]Receipt, error) {
	var data []byte
	err := pool.QueryRow(ctx, `SELECT evidence FROM sage.checkup_day
 WHERE database_name=$1 ORDER BY day DESC LIMIT 1`, db).Scan(&data)
	out := map[string]Receipt{}
	if errors.Is(err, pgx.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	if err = json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	if out == nil {
		out = map[string]Receipt{}
	}
	return out, nil
}

func Since(ctx context.Context, pool *pgxpool.Pool, db string, in Input) (*Changes, error) {
	if in.Offline || in.Incomplete {
		return nil, nil
	}
	var old []string
	var days int
	err := pool.QueryRow(ctx, `SELECT open_ids,($2::timestamptz AT TIME ZONE 'UTC')::date-day
 FROM sage.checkup_day WHERE database_name=$1
 AND day BETWEEN ($2::timestamptz AT TIME ZONE 'UTC')::date-7
 AND ($2::timestamptz AT TIME ZONE 'UTC')::date-1 ORDER BY day LIMIT 1`, db, in.Now).
		Scan(&old, &days)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	now := openIDs(in)
	d := Changes{Days: days, Fixed: []string{}, New: []string{}}
	for _, id := range old {
		if _, ok := slices.BinarySearch(now, id); !ok {
			d.Fixed = append(d.Fixed, id)
		}
	}
	for _, id := range now {
		if _, ok := slices.BinarySearch(old, id); !ok {
			d.New = append(d.New, id)
		}
	}
	return &d, nil
}
