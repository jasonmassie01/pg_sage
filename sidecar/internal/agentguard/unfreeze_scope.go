package agentguard

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"sort"
)

// ReleaseRegistration is the publication identity of one monitored member.
// Availability gates the review but is not part of the stored identity.
type ReleaseRegistration struct {
	Name      string
	Key       string
	Available bool
}

// ReleaseRoster holds the fleet lifecycle reservation through the callback.
// Its context bounds acquisition. The callback uses the caller's own context.
type ReleaseRoster func(context.Context, func([]ReleaseRegistration) error) error

// Roster acquisition may carry private connection details. Keep the cause for
// errors.Is without reflecting the diagnostic through the service response.
type releaseRosterError struct{ cause error }

func (releaseRosterError) Error() string {
	return "Cannot verify the release roster. Keep the freeze and retry the review."
}

func (e releaseRosterError) Unwrap() error   { return e.cause }
func (releaseRosterError) Is(err error) bool { return err == ErrUnavailable }

// The switch without a fleet manager is used with a fixed set of targets.
// Use only stable identifiers. Never persist pool addresses, health or DSNs.
func (s *Switch) fixedRoster(ctx context.Context, fn func([]ReleaseRegistration) error) error {
	targets, err := s.targets(ctx)
	if err != nil {
		return err
	}
	members := make([]ReleaseRegistration, 0, len(targets))
	for _, t := range targets {
		key := ""
		if t.DatabaseID != "" || t.ClusterKey != "" {
			key = fmt.Sprintf("%q/%q", t.DatabaseID, t.ClusterKey)
		}
		members = append(members, ReleaseRegistration{Name: t.Name, Key: key, Available: t.Pool != nil})
	}
	return fn(members)
}

func (s *Switch) withRoster(ctx context.Context, run func([]ReleaseRegistration) error) error {
	if s.store.Pool() == nil {
		return ErrUnavailable
	}
	reserve := s.reserve
	if reserve == nil {
		reserve = s.fixedRoster
	}
	bounded, cancel := context.WithTimeout(ctx, s.cfg.LockTimeout)
	defer cancel()
	acquired := false
	err := reserve(bounded, func(members []ReleaseRegistration) error {
		if err := bounded.Err(); err != nil {
			return err
		}
		acquired = true
		return run(members)
	})
	if !acquired {
		return releaseRosterError{cause: err}
	}
	return err
}

func (s *Switch) withReleaseScope(ctx context.Context, scope, target string,
	apply func([]byte) (UnfreezeResult, error)) (UnfreezeResult, error) {
	var out UnfreezeResult
	err := s.withRoster(ctx, func(members []ReleaseRegistration) error {
		key, err := releaseIdentity(scope, target, members)
		if err != nil {
			return err
		}
		out, err = apply(key)
		return err
	})
	return out, err
}

// Canonicalize names and publication keys, never transient readiness. A
// temporarily inaccessible member withholds release until it can be checked.
// A database flag is independent of the rest of the fleet. A principal may
// operate across databases and therefore requires the full published set.
func releaseIdentity(scope, target string, members []ReleaseRegistration) ([]byte, error) {
	var included [][2]string
	seen := map[string]bool{}
	for _, m := range members {
		if scope == "database" && m.Name != target {
			continue
		}
		if !m.Available || m.Name == "" || m.Key == "" || seen[m.Name] {
			return nil, fmt.Errorf("%w: a release target is unavailable or ambiguous", ErrUnavailable)
		}
		seen[m.Name] = true
		included = append(included, [2]string{m.Name, m.Key})
	}
	if len(included) == 0 {
		return nil, fmt.Errorf("%w: no matching registered release target", ErrUnavailable)
	}
	sort.Slice(included, func(i, j int) bool { return included[i][0] < included[j][0] })
	wire, err := json.Marshal(struct {
		Scope   string
		Target  string
		Members [][2]string
	}{scope, target, included})
	if err != nil {
		return nil, fmt.Errorf("agentguard: encode release scope: %w", err)
	}
	sum := sha256.Sum256(wire)
	return sum[:], nil
}
