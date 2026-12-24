package permission

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrConflict    = errors.New("permission changed")
	ErrInvalid     = errors.New("invalid permission")
	ErrFile        = errors.New("permission is set in the configuration file")
	ErrUnavailable = errors.New("permission store unavailable")
)

// Store belongs to one registration. A YAML installation must never put
// another database's permission in whichever database connected first.
type Store struct {
	display    atomic.Pointer[Record]
	db, target *pgxpool.Pool
	name       string
	file       Permission
}

func NewStore(db, target *pgxpool.Pool, name, file string) *Store {
	return &Store{db: db, target: target, name: name, file: Permission(file)}
}

type Record struct {
	Database        string      `json:"database"`
	Level           Permission  `json:"level"`
	Version         int64       `json:"version"`
	Source          string      `json:"source"`
	Notice          string      `json:"notice,omitempty"`
	ReadOnly        bool        `json:"read_only"`
	UpdatedAt       time.Time   `json:"updated_at"`
	UpdatedBy       string      `json:"updated_by"`
	LearningStarted time.Time   `json:"-"`
	Review          ReviewKinds `json:"step_back"`
	identity        string
}

func (r Record) Day(now time.Time) int {
	return min(LearningDay(r.LearningStarted, now), LearnDays+1)
}

func (l Permission) Valid() bool { return l == Watch || l == AskMe || l == ActFor }

// identity deliberately includes both the configured endpoint and the server
// address. Promotion or a clone needs fresh consent before unattended work.
func (s *Store) identity(ctx context.Context) (string, error) {
	if s == nil || s.db == nil || s.target == nil || strings.TrimSpace(s.name) == "" ||
		strings.EqualFold(s.name, "all") {
		return "", ErrUnavailable
	}
	conn, err := s.target.Acquire(ctx)
	if err != nil {
		return "", fmt.Errorf("connect to permission target: %w", err)
	}
	defer conn.Release()
	var id string
	var allowed bool
	err = conn.QueryRow(ctx, `/* pg_sage permission */
		SELECT has_function_privilege('pg_catalog.pg_control_system()', 'EXECUTE'),
			concat_ws('/', oid::text,current_database(),inet_server_addr(),inet_server_port())
		FROM pg_catalog.pg_database WHERE datname=current_database()`).Scan(&allowed, &id)
	if err != nil {
		return "", fmt.Errorf("read target identity: %w", err)
	}
	// Some providers do not grant EXECUTE on this function. Its presence
	// in a CASE subquery can still trigger a permission error at plan time.
	system := "-"
	if allowed {
		err = conn.QueryRow(ctx, `SELECT system_identifier::text
			FROM pg_catalog.pg_control_system()`).Scan(&system)
		if err != nil {
			return "", fmt.Errorf("read server identifier: %w", err)
		}
	}
	id = system + "/" + id
	cfg := s.target.Config().ConnConfig
	return fmt.Sprintf("%q:%d/%s", cfg.Host, cfg.Port, id), nil
}

// Initialize is serialized by the primary key. Never reinterpret an existing
// human choice on restart. Legacy unattended grants do not widen on upgrade.
func (s *Store) Initialize(ctx context.Context, old Legacy) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	id, err := s.identity(ctx)
	if err != nil {
		return err
	}
	level, _, notice := FromLegacy(old)
	// A mixed legacy policy cannot be described honestly as "ask". Keep
	// every class at most ask until reviewed, even if previously promoted.
	if level == AskMe && old.ExecutionMode == "auto" {
		notice = autoMessage
	}
	_, err = s.db.Exec(ctx, `/* pg_sage permission */
		INSERT INTO sage.permission(database_name,level,identity,source,notice)
		VALUES ($1,$2,$3,'upgrade',$4) ON CONFLICT(database_name) DO NOTHING`,
		s.name, level, id, notice)
	if err != nil {
		return fmt.Errorf("initialize permission: %w", err)
	}
	if err = s.applyFile(ctx); err != nil {
		return err
	}
	_, err = s.Read(ctx)
	return err
}

const columns = `database_name,level,version,source,notice,updated_at,
	updated_by,learning_started_at,identity`

func scanRecord(row pgx.Row) (r Record, err error) {
	err = row.Scan(&r.Database, &r.Level, &r.Version, &r.Source, &r.Notice,
		&r.UpdatedAt, &r.UpdatedBy, &r.LearningStarted, &r.identity)
	r.ReadOnly = r.Source == "file"
	return
}

func (s *Store) Read(ctx context.Context) (Record, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	id, err := s.identity(ctx)
	if err != nil {
		return Record{}, err
	}
	r, err := scanRecord(s.db.QueryRow(ctx, `/* pg_sage permission */
		SELECT `+columns+` FROM sage.permission WHERE database_name=$1`, s.name))
	if err != nil {
		return Record{}, fmt.Errorf("read permission: %w", err)
	}
	if !r.Level.Valid() || r.Database != s.name || (s.file != "" && (s.file != r.Level || !r.ReadOnly)) {
		return Record{}, ErrUnavailable
	}
	if r.identity != id && r.Level == ActFor {
		r.Level = AskMe
		r.Notice = "This database moved or was copied. Review it before switching on automatic work."
	}
	if r.Level == ActFor {
		if err := s.reviewUndos(ctx, &r); err != nil {
			return Record{}, err
		}
	}
	s.remember(r)
	return r, nil
}

func (s *Store) applyFile(ctx context.Context) error {
	var source string
	var level Permission
	var version int64
	err := s.db.QueryRow(ctx, `SELECT level,source,version FROM sage.permission
		WHERE database_name=$1`, s.name).Scan(&level, &source, &version)
	if err != nil {
		return fmt.Errorf("read permission source: %w", err)
	}
	if s.file == "" {
		if source != "file" {
			return nil
		}
		_, err = s.update(ctx, Watch, version, "pg_sage", "upgrade")
	} else if s.file != level || source != "file" {
		_, err = s.update(ctx, s.file, version, "pg_sage", "file")
	}
	return err
}

func (s *Store) Save(ctx context.Context, l Permission, version int64, actor string) (Record, error) {
	if s == nil {
		return Record{}, ErrUnavailable
	}
	if s.file != "" {
		return Record{}, ErrFile
	}
	return s.update(ctx, l, version, actor, "settings")
}

func (s *Store) update(ctx context.Context, l Permission, version int64,
	actor, source string) (result Record, err error) {
	if version < 1 || !l.Valid() || strings.TrimSpace(actor) == "" {
		return Record{}, ErrInvalid
	}
	id, err := s.identity(ctx)
	if err != nil {
		return Record{}, err
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return Record{}, fmt.Errorf("begin permission write: %w", err)
	}
	defer rollbackPermission(ctx, tx, &err)
	old, err := scanRecord(tx.QueryRow(ctx, `SELECT `+columns+`
		FROM sage.permission WHERE database_name=$1 FOR UPDATE`, s.name))
	if err != nil {
		return Record{}, fmt.Errorf("lock permission: %w", err)
	}
	if old.Version != version {
		return Record{}, ErrConflict
	}
	if source == "settings" && old.ReadOnly {
		return Record{}, ErrFile
	}
	next, err := scanRecord(tx.QueryRow(ctx, `UPDATE sage.permission SET level=$2,identity=$3,
		version=version+1,updated_at=now(),updated_by=$4,source=$5,notice=''
		WHERE database_name=$1 RETURNING `+columns, s.name, l, id, actor, source))
	if err != nil {
		return Record{}, fmt.Errorf("change permission: %w", err)
	}
	_, err = tx.Exec(ctx, `INSERT INTO sage.config_audit(key,old_value,new_value,changed_by_actor)
		VALUES ('permission',json_build_object('database',$1::text,'level',$2::text,
		'version',$3::bigint,'source',$4::text)::text,
		json_build_object('database',$1::text,'level',$5::text,'version',$6::bigint,
		'source',$7::text)::text,$8)`, s.name, old.Level, old.Version, old.Source,
		next.Level, next.Version, next.Source, actor)
	if err != nil {
		return Record{}, fmt.Errorf("audit permission: %w", err)
	}
	if err = tx.Commit(ctx); err != nil {
		return Record{}, fmt.Errorf("commit permission: %w", err)
	}
	s.remember(next)
	return next, nil
}

// A client disconnect must not keep an uncommitted permission write open.
// pgx returns ErrTxClosed after a successful commit.
func rollbackPermission(ctx context.Context, tx pgx.Tx, prior *error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if err := tx.Rollback(ctx); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
		*prior = errors.Join(*prior, fmt.Errorf("rollback permission: %w", err))
	}
}
