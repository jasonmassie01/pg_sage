package store

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/card"
	"github.com/pg-sage/sidecar/internal/permission"
	"github.com/pg-sage/sidecar/internal/urgency"
)

var ErrAnswer = errors.New("invalid or stale answer")

// AnswerTarget is server-derived. Browser input can only reject a mismatched
// target, never select a table for the operator.
type AnswerTarget struct {
	Database, Kind, Object, SQL, Urgency string
	Table                                bool
}

func (t AnswerTarget) CanDeclineTable() bool {
	return t.Table && t.Object != "" && t.Kind != "" && t.Urgency != "now"
}

func (t AnswerTarget) Hours() int {
	return int(card.NotNow(urgency.Urgency(t.Urgency)) / time.Hour)
}

func (t AnswerTarget) digest() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.TrimSpace(t.SQL))))
}

type ChangeAnswer struct {
	ID         int64      `json:"id"`
	Kind       string     `json:"kind"`
	Object     string     `json:"object"`
	Answer     string     `json:"answer"`
	Urgency    string     `json:"urgency"`
	AnsweredAt time.Time  `json:"answered_at"`
	Until      *time.Time `json:"until"`
}

func RecordAnswer(ctx context.Context, tx pgx.Tx, queue, user int, key AnswerTarget,
	choice, note string) (*time.Time, error) {
	if queue <= 0 || user <= 0 || key.Database == "" || key.Kind == "" ||
		strings.TrimSpace(key.SQL) == "" || utf8.RuneCountInString(note) > 500 {
		return nil, ErrAnswer
	}
	digest := key.digest()
	switch choice {
	case "not_now":
	case "never":
		if !key.CanDeclineTable() {
			return nil, ErrAnswer
		}
		digest = ""
	default:
		return nil, ErrAnswer
	}
	var until *time.Time
	err := tx.QueryRow(ctx, `INSERT INTO sage.change_answer(
		database_name,queue_id,kind,object,answer,sql_sha256,urgency,note,answered_by,until)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,
			CASE WHEN $5='not_now' THEN now()+make_interval(hours=>$10) END)
		ON CONFLICT(database_name,kind,object,answer,sql_sha256)
		DO UPDATE SET id=DEFAULT,queue_id=excluded.queue_id,urgency=excluded.urgency,
			note=excluded.note,answered_by=excluded.answered_by,answered_at=now(),
			until=excluded.until,withdrawn_at=NULL,withdrawn_by=NULL,approved_at=NULL
		RETURNING until`, key.Database, queue, key.Kind, key.Object, choice, digest,
		key.Urgency, note, user, key.Hours()).Scan(&until)
	if err != nil {
		return nil, fmt.Errorf("record answer for question %d: %w", queue, err)
	}
	return until, nil
}

// A withdrawn or elapsed answer means "ask again". Neither permits a
// silent escalation to unattended work. A new explicit approval clears it.
func AnswerState(ctx context.Context, pool *pgxpool.Pool, key AnswerTarget) (string, error) {
	var prior permission.Earlier
	var now time.Time
	err := pool.QueryRow(ctx, `SELECT CASE WHEN withdrawn_at IS NULL THEN answer
          ELSE 'brought_back' END,coalesce(until,now()),now(),
        ((urgency<>'now' AND $5='now') OR (urgency='tidy' AND $5='plan'))
        FROM sage.change_answer WHERE database_name=$1 AND approved_at IS NULL
        AND ((answer='not_now' AND sql_sha256=$2) OR
            (answer='never' AND kind=$3 AND object=$4 AND $6))
        ORDER BY (withdrawn_at IS NULL) DESC, (answer='never') DESC,answered_at DESC
        LIMIT 1`, key.Database, key.digest(), key.Kind, key.Object, key.Urgency, key.Table).
		Scan(&prior.Said, &prior.Until, &now, &prior.Rose)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read prior answer: %w", err)
	}
	// A rise in severity is a request for review. It alone is never proof
	// that an imminent critical deadline requires bypassing a refusal.
	_, reason := prior.Highest(now)
	return string(reason), nil
}

func ListAnswers(ctx context.Context, pool *pgxpool.Pool, name string) ([]ChangeAnswer, error) {
	rows, err := pool.Query(ctx, `SELECT id,kind,object,answer,urgency,answered_at,until
		FROM sage.change_answer WHERE database_name=$1 AND withdrawn_at IS NULL
		AND approved_at IS NULL AND (until IS NULL OR until>now())
		ORDER BY answered_at DESC,id DESC`, name)
	if err != nil {
		return nil, fmt.Errorf("list change answers: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (ChangeAnswer, error) {
		var a ChangeAnswer
		err := row.Scan(&a.ID, &a.Kind, &a.Object, &a.Answer, &a.Urgency, &a.AnsweredAt, &a.Until)
		return a, err
	})
}

func WithdrawAnswer(ctx context.Context, pool *pgxpool.Pool, name string, id int64, user int) error {
	if name == "" || id <= 0 || user <= 0 {
		return ErrAnswer
	}
	tag, err := pool.Exec(ctx, `UPDATE sage.change_answer SET withdrawn_at=now(),withdrawn_by=$3
		WHERE database_name=$1 AND id=$2 AND withdrawn_at IS NULL AND approved_at IS NULL`,
		name, id, user)
	if err != nil {
		return fmt.Errorf("withdraw answer: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return ErrAnswer
	}
	return nil
}

type queueDecisionKey struct{}

// Bind the question to its real, recorded decision in the same transaction.
func WithQueueDecision(ctx context.Context, id int64) context.Context {
	return context.WithValue(ctx, queueDecisionKey{}, id)
}
