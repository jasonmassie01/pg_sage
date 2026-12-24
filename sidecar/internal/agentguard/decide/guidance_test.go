package decide

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/pg-sage/sidecar/internal/agentguard"
	"github.com/pg-sage/sidecar/internal/agentguard/envbind"
)

type guidanceSource struct {
	value envbind.Binding
	err   error
}

func (s guidanceSource) Environment(context.Context, string) (envbind.Binding, error) {
	return s.value, s.err
}

func guidanceProd(reasons ...string) guidanceSource {
	id := envbind.Identity{Target: "private.internal", ProviderRef: "private-resource"}
	return guidanceSource{value: envbind.Binding{Env: envbind.EnvProd,
		Evidence: envbind.Evidence{Effective: envbind.EnvProd, Reasons: reasons,
			Live: id, Snapshot: &id, SetBy: "private-admin", DatabaseID: "private-db"}}}
}

func checkGuidance(t *testing.T, v Verdict, cause, action string) {
	t.Helper()
	wantDenied(t, v, ReasonEnvCeiling, "D3")
	detail, fix := strings.ToLower(v.Detail), strings.ToLower(v.Fix)
	if v.Env != envbind.EnvProd || v.MaxLevel != 0 || !strings.Contains(detail, "prod") ||
		!strings.Contains(detail, "profile") || !strings.Contains(detail, "stage") ||
		!strings.Contains(detail, cause) || !strings.Contains(fix, action) {
		t.Errorf("need %q and %q in denial, got %q and %q", cause, action, detail, fix)
	}
	for _, unsafe := range []string{"private", "raise", "env_ceiling", "grant execute",
		"label it dev", "two admins", "set its label", "://", "enable access"} {
		if strings.Contains(detail+" "+fix, unsafe) {
			t.Errorf("agent denial exposes private inputs or suggests %q", unsafe)
		}
	}
}

func TestGuidanceD3Evidence(t *testing.T) {
	for _, tc := range []struct{ code, cause, action string }{
		{envbind.ReasonReceiptMissing, "no active", "owner"},
		{envbind.ReasonReceiptMismatch, "different resource", "owner"},
		{envbind.ReasonTwoLabels, "conflicting", "owner"},
		{envbind.ReasonUnverifiable, "connection target", "operator"},
		{envbind.ReasonBindingChanged, "identity changed", "owner"},
		{envbind.ReasonLabelUnverified, "unverified", "owner"},
		{envbind.ReasonIdentityUnreadable, "could not", "operator"},
		{envbind.ReasonNoControl, "control database", "operator"},
		{envbind.ReasonUnbound, "registration", "operator"},
		{envbind.ReasonDefaultProd, "no environment label", "verified"},
		{envbind.ReasonLabelProd, "production", "verified"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			cfg, _ := fullConfig(activePrincipal())
			cfg.Environments = guidanceProd(tc.code, "private-untrusted-reason")
			checkGuidance(t, decideWith(t, cfg, proposeMigration()), tc.cause, tc.action)
		})
	}
}

func TestGuidanceD3FailureAndConflictPriority(t *testing.T) {
	cfg, _ := fullConfig(activePrincipal())
	cfg.Environments = nil
	checkGuidance(t, decideWith(t, cfg, proposeMigration()), "unavailable", "operator")
	s := guidanceProd(envbind.ReasonReceiptMissing)
	s.value.Env, s.err = envbind.EnvDev, errors.New("private read failed")
	cfg.Environments = s
	checkGuidance(t, decideWith(t, cfg, proposeMigration()), "could not", "operator")
	s.err, s.value.Env = nil, "private-invalid"
	cfg.Environments = s
	checkGuidance(t, decideWith(t, cfg, proposeMigration()), "could not", "operator")
	cfg.Environments = guidanceProd(envbind.ReasonBindingChanged, envbind.ReasonReceiptMissing)
	checkGuidance(t, decideWith(t, cfg, proposeMigration()), "no active", "owner")
	cfg.Environments = guidanceProd(envbind.ReasonDefaultProd, envbind.ReasonTwoLabels)
	checkGuidance(t, decideWith(t, cfg, proposeMigration()), "conflicting", "owner")
}

func TestGuidanceD3DecisionMatrix(t *testing.T) {
	// The independent oracle treats unknown environments as production,
	// unknown ceilings as branch, and a missing profile limit as unrestricted.
	envs := []envbind.Env{"branch", "dev", "stage", "prod", "private-invalid"}
	for i, target := range envs {
		for j, ceiling := range envs {
			for k, profile := range []envbind.Env{"branch", "dev", "stage", "prod", "x", ""} {
				p := activePrincipal()
				p.EnvCeiling = agentguard.Env(ceiling)
				cfg, _ := fullConfig(p)
				cfg.Profiles = fakeProfiles{p.Profile: {EnvCeiling: profile}}
				cfg.Environments = fakeEnvs{env: target}
				v := decideWith(t, cfg, proposeMigration())
				principalRank, profileRank := j%4, k%4
				if k == 5 {
					profileRank = 3
				}
				if v.Env != envs[min(i, 3)] {
					t.Fatalf("environment %d became %s", i, v.Env)
				}
				if min(i, 3) <= min(principalRank, profileRank) {
					wantAllowed(t, v, 2)
					continue
				}
				wantDenied(t, v, ReasonEnvCeiling, "D3")
				d := strings.ToLower(v.Detail)
				if strings.Contains(d, "principal") != (principalRank <= profileRank) ||
					strings.Contains(d, "profile") != (profileRank <= principalRank) ||
					!strings.Contains(strings.ToLower(v.Fix), "verified") {
					t.Errorf("wrong limiting policy for (%d,%d,%d)", i, j, k)
				}
			}
		}
	}
}

func TestGuidanceD3Concurrent(t *testing.T) {
	cfg, _ := fullConfig(activePrincipal())
	cfg.Environments = guidanceProd(envbind.ReasonReceiptMismatch)
	d := New(cfg)
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			v := d.Decide(t.Context(), proposeMigration())
			if v.Allowed || v.Step != "D3" || !strings.Contains(v.Detail, "different resource") {
				t.Error("missing stable denial during concurrent reads")
			}
		})
	}
	wg.Wait()
}
