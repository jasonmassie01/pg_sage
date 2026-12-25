package agentask

import (
	"github.com/pg-sage/sidecar/internal/agentguard/asklimit"

	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/agentguard/classify"
)

func (s Submission) other(ctx context.Context) (Answer, error) {
	if s.Other == nil {
		return Answer{}, errors.New("the selected request service is unavailable")
	}
	var hidden []string
	if s.Ask.Kind == "read_rows" {
		tables, omitted, err := s.publicColumns(ctx)
		if err != nil {
			return Answer{}, err
		}
		s.Ask.Tables, hidden = tables, omitted
		if len(tables) == 0 {
			return Answer{Verdict: "refuse", Reason: "agent_classification",
				Text: "These columns are private: " + strings.Join(hidden, ", ") + ".",
				Fix:  "Request only columns that are safe for an agent to read."}, nil
		}
	}
	a, err := s.Other(ctx, s)
	if errors.Is(err, asklimit.ErrFull) {
		return Answer{Verdict: "refuse", Reason: "too_many_requests", Text: "10 of your asks still wait for a person.",
			Fix: "Try again after an answer."}, nil
	}
	if err == nil && len(hidden) > 0 {
		a.Text += " Left out private columns: " + strings.Join(hidden, ", ") + "."
	}
	return a, err
}

const columnSQL = `SELECT c.oid,a.attnum,pg_catalog.format_type(a.atttypid,NULL)
 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
 JOIN pg_catalog.pg_attribute a ON a.attrelid=c.oid
 WHERE n.nspname=$1 AND c.relname=$2 AND a.attname=$3 AND a.attnum>0
 AND NOT a.attisdropped AND c.relkind IN ('r','p')
 AND n.nspname NOT IN ('sage','information_schema') AND left(n.nspname,3)<>'pg_'`

func (s Submission) publicColumns(ctx context.Context) ([]Table, []string, error) {
	var safe []Table
	var hidden []string
	catalog := classify.NewStore(s.Pool)
	n := 0
	for _, table := range s.Ask.Tables {
		out := Table{Table: table.Table}
		schema, name, _ := strings.Cut(table.Table, ".")
		for _, key := range table.Columns {
			n++
			if n > 200 {
				return nil, nil, invalid("Ask for at most 200 columns at a time.")
			}
			c := classify.Column{Schema: schema, Table: name, Name: key}
			err := s.Pool.QueryRow(ctx, columnSQL, schema, name, key).Scan(&c.RelID, &c.AttNum, &c.Type)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, nil, invalid("Choose an existing table and columns.")
			}
			if err != nil {
				return nil, nil, err
			}
			entry, err := catalog.ClassOf(ctx, c.RelID, c.AttNum)
			if err != nil {
				return nil, nil, err
			}
			if entry.Class == classify.ClassPII || entry.Class == classify.ClassSecret ||
				len(classify.Suggest([]classify.Column{c})) > 0 {
				hidden = append(hidden, table.Table+"."+key)
				continue
			}
			out.Columns = append(out.Columns, key)
		}
		if len(out.Columns) > 0 {
			safe = append(safe, out)
		}
	}
	return safe, hidden, nil
}
