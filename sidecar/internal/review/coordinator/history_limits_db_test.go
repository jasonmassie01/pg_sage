package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/pg-sage/sidecar/internal/agentloop"
)

// A fixed summary uses the same scope, rollups and source limit as model SQL,
// including on builds without the parser. Test it on the monitored store.
func TestHistorySourceCeilingAndScope(t *testing.T) {
	ctx := context.Background()
	c, id := fixture(t)
	ep, err := c.claim(ctx, id)
	if ep == nil || err != nil {
		t.Fatalf("claim %+v %v", ep, err)
	}
	_, err = c.Pool.Exec(ctx, `INSERT INTO sage.query_rollup_hourly
 (database_id,queryid,hour,calls,exec_ms,rows,shared_blks_hit,shared_blks_read,
 temp_blks_read,temp_blks_written,epoch_break,pairs)
 SELECT CASE WHEN i=0 THEN 5 END,i,date_trunc('hour',now())-interval '1 hour',
  1,2,0,0,0,0,0,false,1 FROM generate_series(0,16385) i`)
	if err != nil {
		t.Fatal(err)
	}
	read := ep.historyTool()
	raw := json.RawMessage(`{"hours":24}`)
	if out, err := read(ctx, raw); err == nil || out.Evidence != nil || out.Text != "" {
		t.Fatalf("partial result escaped %+v %v", out, err)
	}
	var class string
	err = c.Pool.QueryRow(ctx, `SELECT output->>'error_class' FROM sage.review_stage_run
  WHERE run_id=$1 AND stage='history_1' AND state='failed'`, id).Scan(&class)
	if err != nil || class != "budget" {
		t.Fatalf("overflow class %q %v", class, err)
	}
	if _, err = c.Pool.Exec(ctx, "DELETE FROM sage.query_rollup_hourly WHERE queryid=1"); err != nil {
		t.Fatal(err)
	}
	out, err := read(ctx, raw)
	if err != nil || out.Evidence == nil {
		t.Fatalf("exact cap: %+v %v", out, err)
	}
	var doc struct {
		Calls int
		Mean  float64 `json:"mean_ms"`
	}
	err = json.Unmarshal([]byte(out.Text), &doc)
	if err != nil || doc.Calls != 16384 || doc.Mean != 2 {
		t.Fatalf("wrong summary %+v %v", doc, err)
	}
	ep.Config.Review.DeepReview.DiscoveryEnabled = false
	if out, err = read(ctx, raw); !errors.Is(err, agentloop.ErrInvalidArgs) || out.Evidence != nil {
		t.Fatalf("read continued after disable: %+v %v", out, err)
	}
}
