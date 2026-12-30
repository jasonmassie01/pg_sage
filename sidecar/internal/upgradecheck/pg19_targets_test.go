package upgradecheck

import (
	"errors"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/pgversion"
)

func TestPG19UpgradeTargets(t *testing.T) {
	t.Parallel()
	m := NewMonitor(nil, MonitorOptions{})
	if m.opts.TargetMajor != 19 || !m.opts.Due(14, at("2026-12-28")) ||
		m.opts.Due(19, at("2026-12-28")) {
		t.Errorf("unexpected target or support window for the daily PG19 check: %d",
			m.opts.TargetMajor)
	}
	if got := NewMonitor(nil, MonitorOptions{TargetMajor: 17}).opts.TargetMajor; got != 17 {
		t.Errorf("explicit monitor target became %d, want 17", got)
	}
	if _, err := m.Detect(t.Context()); !errors.Is(err, ErrNoPool) {
		t.Errorf("unwired monitor error = %v", err)
	}
	for offered, want := range map[int]int{0: 19, 17: 17, 18: 18, 19: 19, 20: 19, -1: 19} {
		if got := DefaultTargetMajor(offered); got != want {
			t.Errorf("offer %d became %d, want %d", offered, got, want)
		}
	}
	for _, method := range []string{PGUpgrade, Logical, BlueGreen} {
		target := Target{Major: 19, Method: method}
		for src := 14; src < 19; src++ {
			if err := target.Validate(src); err != nil {
				t.Errorf("PG%d to 19 via %s: %v", src, method, err)
			}
		}
		if err := target.Validate(19); !errors.Is(err, ErrInvalidTarget) ||
			!strings.Contains(err.Error(), "must be above") {
			t.Errorf("same major via %s: %v", method, err)
		}
	}
	err := Target{Major: 20}.Validate(18)
	if !errors.Is(err, ErrInvalidTarget) || !strings.Contains(err.Error(), "up to 19") {
		t.Errorf("future target error must identify supported ceiling: %v", err)
	}
}

func TestPG19UpgradePublishedSupportOnly(t *testing.T) {
	t.Parallel()
	in := input{src: source{major: 18}, target: Target{Major: 19, Provider: pgversion.Community}}
	for _, tc := range []struct {
		date   string
		status Status
	}{
		{"2026-12-28", Pass},
		{"2030-11-19", Warn},
		{"2031-11-19", Warn},
		{"2031-11-20", Block},
	} {
		in.now = at(tc.date)
		got, err := checkSupport(t.Context(), nil, in)
		if err != nil || got.Status != tc.status || got.Total != 2 || len(got.Rows) != 2 ||
			got.Rows[1]["support_ends"] != "2031-11-19" || got.Rows[1]["side"] != "target" {
			t.Errorf("community %s got %+v, err %v", tc.date, got, err)
		}
	}
	in.now = at("2026-12-28")
	for _, provider := range []string{"rds", "aurora", "azure", "cloud-sql", "neon", ""} {
		in.target.Provider = provider
		got, err := checkSupport(t.Context(), nil, in)
		if err != nil || got.Status != Unknown || !strings.Contains(got.Reason, "19") {
			t.Errorf("%s provider support must be unknown, got %+v, err %v", provider, got, err)
		}
		for _, r := range got.Rows {
			if r["side"] != "source" || r["provider"] != provider {
				t.Errorf("unverified PG19 provider date for %q: %+v", provider, r)
			}
		}
	}
}
