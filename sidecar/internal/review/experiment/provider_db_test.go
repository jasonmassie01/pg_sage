package experiment

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/clone"
)

// A local Database Lab endpoint moves the synthetic rows to an empty heap on
// the other server over PostgreSQL COPY. It removes that heap on DELETE.
// Neither the endpoint nor the adapter contacts a managed account.
func TestExperimentDatabaseLabCopiesMeasuresAndRemovesTheHeap(t *testing.T) {
	p := fixture(t)
	exec(t, p.isolated, "TRUNCATE public.events")
	server := httptest.NewServer(http.HandlerFunc(p.serveLab))
	defer server.Close()
	provider, err := clone.NewDLEProvider(clone.DLEConfig{
		Endpoint: server.URL, Token: t.Name(), HTTPClient: server.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	receipts, err := clone.NewReceiptingProvider(provider, clone.NewReceiptStore(p.control),
		clone.ReceiptingConfig{Adapter: "dle", Scope: server.URL, Purpose: clone.PurposeRehearsal,
			TTL: time.Hour, MaxCreatesPerHour: 100, Lifetime: t.Context(),
			Deployment: func(context.Context) (string, error) {
				return "00000000-0000-4000-8000-00000000e270", nil
			}})
	if err != nil {
		t.Fatal(err)
	}
	p.runner.Provider = receipts
	got := p.runner.Candidate(t.Context(), cliff(t))
	if got.Proposal == nil || got.After.Actual != 1200 || !got.Cleaned ||
		got.Cost.Kind != clone.KindThinClone || got.Cost.Priced {
		t.Fatalf("unpriced data clone: %+v", got)
	}
	var removed bool
	err = p.isolated.QueryRow(t.Context(), `SELECT to_regclass('public.events') IS NULL`).
		Scan(&removed)
	if err != nil || !removed {
		t.Fatalf("heap removed %v, %v", removed, err)
	}
	var status string
	err = p.control.QueryRow(t.Context(), `SELECT status FROM sage.clone_instances
  WHERE id=$1 AND adapter='dle'`, got.ReceiptID).Scan(&status)
	if err != nil || status != clone.StatusDestroyed {
		t.Fatalf("receipt %q, %v", status, err)
	}
	t.Logf("probe matched %d rows, baseline %d, control %d, treatment %d, receipt %d %s",
		got.After.Actual, got.Before.Estimate, got.Control.Estimate,
		got.After.Estimate, got.ReceiptID, status)
}

func (p *pair) serveLab(w http.ResponseWriter, r *http.Request) {
	switch r.Method + " " + r.URL.Path {
	case "GET /snapshots/latest":
		_ = json.NewEncoder(w).Encode(map[string]time.Time{"created_at": time.Now()})
	case "POST /clones":
		var spec clone.CloneSpec
		if err := json.NewDecoder(r.Body).Decode(&spec); err != nil ||
			!spec.IncludeData || !p.copyHeap(r.Context()) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(clone.Clone{ID: "heap", DSN: p.provider.dsn,
			CreatedFrom: time.Now()})
	case "DELETE /clones/heap":
		if _, err := p.isolated.Exec(r.Context(), "DROP TABLE public.events"); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (p *pair) copyHeap(ctx context.Context) bool {
	from, err := p.runner.Production.Acquire(ctx)
	if err != nil {
		return false
	}
	defer from.Release()
	to, err := p.isolated.Acquire(ctx)
	if err != nil {
		return false
	}
	defer to.Release()
	var b bytes.Buffer
	if _, err := from.Conn().PgConn().CopyTo(ctx, &b, "COPY public.events TO STDOUT"); err != nil {
		return false
	}
	// COPY directly to the heap preallocates 64 pages on PG17, while the
	// source INSERT uses 54. Reproduce the physical layout as well as the data.
	if _, err := to.Exec(ctx, "CREATE TEMP TABLE staging(status integer)"); err != nil {
		return false
	}
	if _, err := to.Conn().PgConn().CopyFrom(ctx, &b, "COPY staging FROM STDIN"); err != nil {
		return false
	}
	_, err = to.Exec(ctx, `INSERT INTO public.events SELECT * FROM staging;
  DROP TABLE staging; ANALYZE public.events(status)`)
	return err == nil
}
