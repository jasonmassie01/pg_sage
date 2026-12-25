package workpack

import (
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/histstore"
	"github.com/pg-sage/sidecar/internal/testsupport/histfixture"
)

// Only the freshly captured local pack can authenticate a later current read.
// Saving, decoding, deriving a model tier or rebinding the source loses proof.
func TestVacuumProofEpochStaysWithTheFreshPack(t *testing.T) {
	ctx := t.Context()
	p := histfixture.NewPair(t)
	var prior *Pack
	want := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	for _, mode := range histfixture.Modes() {
		p.Switch(t, mode)
		if prior != nil && !prior.RelationEpochFor(p.Monitored).IsZero() {
			t.Fatal("old placement remained comparable")
		}
		seedFixture(t, p.Monitored)
		seedMaintenance(t, p.Monitored)
		if mode == histstore.ModeMeta {
			_, err := p.Meta.Exec(ctx, `INSERT INTO sage.snapshots
                (category,collected_at,data,database_id) VALUES
                ('system',$1,'{"relation_stats_epoch":"2024-05-01T00:00:00Z"}',500031)`,
				fixFrom.Add(24*time.Hour))
			if err != nil {
				t.Fatal(err)
			}
		}
		pack, err := Build(ctx, p.Monitored, sectionRequest())
		if err != nil {
			t.Fatal(err)
		}
		if !pack.RelationEpochFor(p.Monitored).Equal(want) ||
			!pack.RelationEpochFor(p.Meta).IsZero() || !pack.RelationEpochFor(nil).IsZero() {
			t.Fatalf("wrong fresh origin %s %v", mode, pack.RelationEpochFor(p.Monitored))
		}
		stored, err := Decode(pack.Body, pack.Manifest)
		if err != nil || stored.ContentSHA256 != pack.ContentSHA256 ||
			!stored.RelationEpochFor(p.Monitored).IsZero() {
			t.Fatalf("replayed receipt %s %v", mode, err)
		}
		model, err := ForModel(pack, ModelOptions{})
		if err != nil || !model.RelationEpochFor(p.Monitored).IsZero() {
			t.Fatalf("model pack gained authority %v", err)
		}
		prior = pack
	}
}

func TestVacuumProofEpochRequiresKnownConsistentHistory(t *testing.T) {
	p := histfixture.NewPair(t)
	seedFixture(t, p.Monitored)
	seedMaintenance(t, p.Monitored)
	for _, doc := range []string{`{"relation_stats_epoch":"2025-01-01T00:00:00Z"}`,
		`{}`, `{"relation_stats_epoch":"PRIVATE"}`} {
		execHist(t, p.Monitored, `UPDATE sage.snapshots s SET data=$1::jsonb
            WHERE {db:s} AND category='system' AND collected_at>$2`,
			doc, fixFrom.Add(3*24*time.Hour))
		pack, err := Build(t.Context(), p.Monitored, sectionRequest())
		if err == nil && !pack.RelationEpochFor(p.Monitored).IsZero() {
			t.Fatal("unknown or inconsistent statistics epoch became comparable")
		}
		if err != nil && doc != `{"relation_stats_epoch":"PRIVATE"}` {
			t.Fatal(err)
		}
	}
}
