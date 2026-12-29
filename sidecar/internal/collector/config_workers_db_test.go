package collector

import (
	"context"
	"maps"
	"testing"
)

// No shared state or concurrent writers. A setting a server does not
// implement must be absent. work_mem keeps the older controls nonempty.
func TestIOWorkerSettingsMatchCatalog(t *testing.T) {
	ctx := context.Background()
	pool := testPool(t)
	choose := map[string]bool{
		"io_workers": true, "io_min_workers": true, "io_max_workers": true, "work_mem": true,
	}
	var snapshot ConfigSnapshot
	if err := readConfigSettings(ctx, pool, &snapshot); err != nil {
		t.Fatalf("collect I/O settings: %v", err)
	}
	got := map[string]PGSetting{}
	for _, row := range snapshot.PGSettings {
		if !choose[row.Name] {
			continue
		}
		if _, ok := got[row.Name]; ok {
			t.Fatalf("duplicate collected setting: %s", row.Name)
		}
		got[row.Name] = row
	}
	rows, err := pool.Query(ctx, `
		SELECT name, setting, context, source, COALESCE(unit,''), pending_restart
		FROM pg_catalog.pg_settings
		WHERE name IN ('io_workers','io_min_workers','io_max_workers','work_mem')`)
	if err != nil {
		t.Fatalf("read original server values: %v", err)
	}
	defer rows.Close()
	want := map[string]PGSetting{}
	for rows.Next() {
		var row PGSetting
		if err := rows.Scan(&row.Name, &row.Setting, &row.Context, &row.Source,
			&row.Unit, &row.PendingRestart); err != nil {
			t.Fatalf("scan server settings: %v", err)
		}
		want[row.Name] = row
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("finish reading original server values: %v", err)
	}
	if want["work_mem"].Setting == "" || !maps.Equal(got, want) {
		t.Errorf("collected I/O settings = %+v, catalog = %+v", got, want)
	}
}
