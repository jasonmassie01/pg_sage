package rubric

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// Limit citations, never categories. Rank inside each category so the
// highest severity has a witness even when the oldest rows are benign.
const citationsPerCategory = 8

// findings reads the open findings of the rubric's categories and which
// producers have run, from the database's own sage schema.
func (l *DBLoader) findings(ctx context.Context) FindingsInput {
	ctx, cancel := l.bounded(ctx)
	defer cancel()
	rows, err := l.Pool.Query(ctx, `/* pg_sage review v1 */
		SELECT id,category,severity,total FROM (
   SELECT id,category,severity,count(*) OVER (PARTITION BY category) AS total,
     row_number() OVER (PARTITION BY category ORDER BY
       CASE severity WHEN 'critical' THEN 3 WHEN 'warning' THEN 2
         WHEN 'info' THEN 1 ELSE 4 END DESC,id) AS rn
   FROM sage.findings WHERE status='open' AND category=ANY($1)
  ) ranked WHERE rn<=$2 ORDER BY category,rn`, findingCategories(V1()), citationsPerCategory)
	if err != nil {
		return FindingsInput{Err: fmt.Errorf("read sage.findings: %w", err)}
	}
	open, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (OpenFinding, error) {
		var f OpenFinding
		return f, row.Scan(&f.ID, &f.Category, &f.Severity, &f.Total)
	})
	if err != nil {
		return FindingsInput{Err: fmt.Errorf("read sage.findings: %w", err)}
	}
	states, err := l.receipts(ctx)
	if err != nil {
		return FindingsInput{Open: open, ReceiptErr: err}
	}
	return FindingsInput{Open: open, Receipts: states}
}

// findingCategories are the categories r's finding, runway and upgrade
// checks read.
func findingCategories(r Rubric) []string {
	out := []string{"upgrade_readiness"}
	for _, d := range r.Dimensions {
		for _, c := range d.Checks {
			if c.Source == SourceFinding || c.Source == SourceRunway {
				out = append(out, c.Ref)
			}
		}
	}
	return out
}

func (l *DBLoader) receipts(ctx context.Context) (map[string]string, error) {
	rows, err := l.Pool.Query(ctx, `/* pg_sage review v1 */
 SELECT category,CASE
  WHEN state <> 'success' THEN state
  WHEN version <> 'cycle/1' OR uncovered<>0 THEN 'partial'
  WHEN expires_at<=now() OR started_at>now() OR finished_at>now()
    OR finished_at<started_at THEN 'stale'
  ELSE 'success' END FROM sage.review_producer_receipt
  WHERE database_name=$1 AND category=ANY($2)`, l.Database, findingCategories(V1()))
	if err != nil {
		return nil, fmt.Errorf("read producer receipts of %s: %w", l.Database, err)
	}
	defer rows.Close()
	states := map[string]string{}
	for rows.Next() {
		var category, state string
		if err := rows.Scan(&category, &state); err != nil {
			return nil, err
		}
		states[category] = state
	}
	return states, rows.Err()
}
