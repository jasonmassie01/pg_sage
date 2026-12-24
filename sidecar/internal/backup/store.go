package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Store is bound to a single physical database. Identity is never exposed.
type Store struct {
	DB       *pgxpool.Pool
	Database string
	Identity string
}

type reader interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func (s Store) Read(ctx context.Context) (Answer, error) {
	return s.read(ctx, s.DB, "")
}

func (s Store) read(ctx context.Context, q reader, lock string) (Answer, error) {
	var a Answer
	var identity string
	if s.DB == nil || s.Identity == "" || s.Database == "" || s.Database == "all" {
		return a, ErrConflict
	}
	err := q.QueryRow(ctx, `/* pg_sage */ SELECT identity,who,coalesce(
		to_char(tested_on,'YYYY-MM-DD'),''),remind_months,note,version,disk_host_at,
		coalesce(disk_bytes,0) FROM sage.backup_answer WHERE database_name=$1`+lock,
		s.Database).Scan(&identity, &a.Who, &a.TestedOn, &a.RemindMonths, &a.Note,
		&a.Version, &a.DiskHostAt, &a.DiskBytes)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && identity != s.Identity) {
		return Answer{RemindMonths: 3, Version: a.Version}, nil
	}
	return a, err
}

func (s Store) Save(ctx context.Context, e Edit, actor string, now time.Time) (Answer, error) {
	var next Answer
	if s.DB == nil || s.Identity == "" || s.Database == "" || s.Database == "all" || actor == "" {
		return next, ErrConflict
	}
	err := pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO sage.backup_answer(database_name,identity)
			VALUES($1,$2) ON CONFLICT DO NOTHING`, s.Database, s.Identity)
		if err != nil {
			return fmt.Errorf("initialize backup record: %w", err)
		}
		old, err := s.read(ctx, tx, " FOR UPDATE")
		if err != nil {
			return err
		}
		if old.Version != e.Version {
			return ErrConflict
		}
		next, err = old.Apply(e, now)
		if err != nil {
			return err
		}
		err = tx.QueryRow(ctx, `UPDATE sage.backup_answer SET identity=$2,who=$3,
			tested_on=nullif($4::text,'')::date,remind_months=$5,note=$6,
			version=version+1,answered_by=$7,answered_at=clock_timestamp(),
			disk_host_at=$8,disk_bytes=nullif($9::bigint,0)
			WHERE database_name=$1 RETURNING version`, s.Database, s.Identity, next.Who,
			next.TestedOn, next.RemindMonths, next.Note, actor, next.DiskHostAt,
			next.DiskBytes).Scan(&next.Version)
		if err != nil {
			return fmt.Errorf("record backup answer: %w", err)
		}
		return s.audit(ctx, tx, actor, old, next)
	})
	return next, err
}

func (s Store) audit(ctx context.Context, tx pgx.Tx, actor string, old, next Answer) error {
	old.Note, next.Note = "", ""
	before, err := json.Marshal(old)
	if err != nil {
		return err
	}
	after, err := json.Marshal(next)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO sage.config_audit(key,old_value,new_value,changed_by_actor)
		VALUES ('backup_answer_changed',json_build_object('database',$1::text,
		'answer',$2::jsonb)::text,json_build_object('database',$1::text,
		'answer',$3::jsonb)::text,$4)`, s.Database, string(before), string(after), actor)
	return err
}
