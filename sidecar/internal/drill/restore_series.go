package drill

import (
	"context"
	"crypto/sha256"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/clone"
)

// Keep database identifiers and the operator's executable path out of reports.
// Command scope never includes arguments or environment values.
func (o restoreOrigin) id() string {
	key := fmt.Sprintf("%d/%d/%s", o.system, o.database, o.name)
	return fmt.Sprintf("%x", sha256.Sum256([]byte(key)))
}

func commandID(scope string) string {
	if scope == "" {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(scope)))
}

func (r Result) origin() (string, string) {
	for _, check := range r.Invariants {
		if check.Name == "database" {
			return check.SourceID, check.CommandID
		}
	}
	return "", ""
}

func sameSeries(first, next Result) bool {
	src, method := first.origin()
	other, via := next.origin()
	return src == other && method == via
}

// CurrentSeries stops at a change in physical source, including a reload that
// retains both the display name and the registration. A change of executable
// resets estimates while preserving the prior observations of the same source.
func CurrentSeries(ctx context.Context, pool *pgxpool.Pool, scope string, history []Result,
	last *Result) ([]Result, *Result, bool, error) {
	if last == nil || last.Provider != clone.CommandAdapter {
		return history, last, false, nil
	}
	expected, method := last.origin()
	if scope == "" && expected == "" {
		return history, last, method == "", nil
	}
	var source restoreOrigin
	err := readOnly(ctx, pool, 2*time.Second, func(tx pgx.Tx) error {
		var err error
		source, err = readOrigin(ctx, tx)
		return err
	})
	if err != nil {
		return nil, nil, false, err
	}
	current := source.id()
	for i, row := range history {
		src, _ := row.origin()
		if src != "" && src != current ||
			row.Passed && row.Provider == clone.CommandAdapter && src == "" {
			history = history[:i]
			break
		}
	}
	if expected != current {
		return history, nil, false, nil
	}
	return history, last, method == commandID(scope), nil
}
