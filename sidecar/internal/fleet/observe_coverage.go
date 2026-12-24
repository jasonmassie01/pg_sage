package fleet

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/pg-sage/sidecar/internal/store"
)

// ObserveReader has no member connection or write capability.
type ObserveReader interface {
	ObserveMembers(context.Context, int64, time.Time) ([]store.ObserveMember, error)
}

// SetObserveReader binds the control database when discovery routes are enabled.
// A scoped manager can never install or return a fleet-wide reader.
func (m *DatabaseManager) SetObserveReader(r ObserveReader) {
	if m == nil || m.readOnly {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.observeReader = r
}

func (m *DatabaseManager) ObserveReader() ObserveReader {
	if m == nil || m.readOnly {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.observeReader
}

type ObserveInventory struct {
	AsOf              time.Time       `json:"as_of"`
	IntervalSeconds   int             `json:"interval_seconds"`
	StaleAfterSeconds int             `json:"stale_after_seconds"`
	Truncated         bool            `json:"truncated"`
	Partial           bool            `json:"partial"`
	Members           []ObserveStatus `json:"members"`
}

type ObserveStatus struct {
	RegistrationID            string     `json:"registration_id"`
	Name                      string     `json:"name"`
	DBName                    string     `json:"dbname"`
	Tier                      string     `json:"tier"`
	Enabled                   bool       `json:"enabled"`
	DiscoveryID               string     `json:"discovery_id,omitempty"`
	DiscoveryStatus           string     `json:"discovery_status,omitempty"`
	Owner                     string     `json:"owner,omitempty"`
	Source                    string     `json:"source,omitempty"`
	Creator                   string     `json:"creator,omitempty"`
	SetName                   string     `json:"set_name,omitempty"`
	RegisteredAt              *time.Time `json:"registered_at,omitempty"`
	EnrolledAt                *time.Time `json:"enrolled_at,omitempty"`
	FirstGradedAt             *time.Time `json:"first_graded_at,omitempty"`
	BaselineAt                *time.Time `json:"baseline_at,omitempty"`
	Status                    string     `json:"status"`
	SweptAt                   *time.Time `json:"swept_at,omitempty"`
	SweepStatus               string     `json:"sweep_status,omitempty"`
	Overdue                   bool       `json:"overdue"`
	ExposureFindings          *int       `json:"exposure_findings"`
	LastKnownExposureFindings *int       `json:"last_known_exposure_findings,omitempty"`
	LastObservedAt            *time.Time `json:"last_observed_at,omitempty"`
	Limited                   bool       `json:"limited"`
	CoveragePct               *float64   `json:"coverage_pct,omitempty"`
	TTLState                  string     `json:"ttl_state"`
	ExpiresAt                 *time.Time `json:"expires_at,omitempty"`
	TTLReview                 bool       `json:"ttl_review"`
	Urgency                   string     `json:"urgency"`
	Reason                    string     `json:"reason"`
	NextAction                string     `json:"next_action"`
}

const staleVisit = 2 * DefaultObserveInterval

// ReadObserveCoverage reads a bounded projection, never visiting a member.
func ReadObserveCoverage(ctx context.Context, r ObserveReader, id int64, at time.Time) (
	ObserveInventory, error) {
	if r == nil {
		return ObserveInventory{}, errors.New("observe-only metadata is unavailable")
	}
	rows, err := r.ObserveMembers(ctx, id, at)
	if err != nil {
		return ObserveInventory{}, err
	}
	const limit = store.MaxFullMembers + store.MaxObserveOnlyMembers
	cut := len(rows) > limit
	res := ObserveInventory{AsOf: at.UTC(), IntervalSeconds: int(DefaultObserveInterval.Seconds()),
		StaleAfterSeconds: int(staleVisit.Seconds()), Truncated: cut, Partial: cut,
		Members: make([]ObserveStatus, 0, min(len(rows), limit))}
	for _, row := range rows[:min(len(rows), limit)] {
		c := assessObservation(row, at)
		res.Partial = res.Partial || c.Limited
		res.Members = append(res.Members, c)
	}
	return res, nil
}

// Metadata is supplied by operators and external discovery sources. Omit
// oversized or opaque fields, control characters, links and inline secrets.
func observationLabel(raw string) string {
	s := strings.TrimSpace(raw)
	if len(raw) > 256 || strings.Contains(raw, "://") {
		return ""
	}
	for _, r := range raw {
		if !unicode.IsLetter(r) && !unicode.IsNumber(r) && !strings.ContainsRune(" ._@-:+/", r) {
			return ""
		}
	}
	lower := strings.ToLower(s)
	for _, key := range []string{"bearer ", "password:", "passwd:", "token:", "secret:", "apikey:"} {
		if strings.Contains(lower, key) {
			return ""
		}
	}
	return s
}

func assessObservation(r store.ObserveMember, at time.Time) ObserveStatus {
	c := ObserveStatus{RegistrationID: strconv.FormatInt(r.ID, 10), Name: observationLabel(r.Name),
		DBName: observationLabel(r.DBName), Enabled: r.Enabled, Tier: r.Tier,
		Source: observationLabel(r.Source), Owner: observationLabel(r.Owner), TTLState: "none",
		Urgency: "none", NextAction: "none"}
	if c.Name == "" {
		c.Name = "Registration " + c.RegistrationID
	}
	if !r.RegisteredAt.IsZero() {
		c.RegisteredAt = &r.RegisteredAt
	}
	if !r.Enabled {
		c.Status, c.Reason = "disabled", "This registration is disabled."
		return c
	}
	if !r.IdentityOK {
		c.Status, c.Limited = "identity_mismatch", true
		c.Urgency, c.NextAction = "review", "verify_identity"
		c.Reason = "Verify the registration before using a previous result or changing the expiry."
		return c
	}
	if r.DiscoveryID > 0 {
		c.DiscoveryID, c.DiscoveryStatus = strconv.FormatInt(r.DiscoveryID, 10), r.DiscoveryStatus
		c.Creator, c.SetName = observationLabel(r.Creator), observationLabel(r.SetName)
		c.EnrolledAt, c.FirstGradedAt, c.BaselineAt = r.EnrolledAt, r.FirstGradedAt, r.BaselineAt
	}
	if r.Tier == store.TierFull {
		c.Status, c.NextAction = "full", "open_runtime"
		c.Reason = "Check the full runtime for current health."
		return c
	}
	c.expiry(r, at)
	c.visit(r, at)
	c.advise()
	return c
}

func (c *ObserveStatus) expiry(r store.ObserveMember, at time.Time) {
	if r.AdoptedAt != nil {
		c.TTLState = "adopted"
		return
	}
	if r.DiscoveryID <= 0 || r.DiscoveryStatus != store.DiscoveryEnrolled {
		return
	}
	c.TTLReview = r.CensusTTL
	c.ExpiresAt = r.ExpiresAt
	switch {
	case c.ExpiresAt == nil:
	case !c.ExpiresAt.After(at):
		c.TTLState, c.TTLReview = "expired", true
	case !c.ExpiresAt.After(at.Add(24 * time.Hour)):
		c.TTLState, c.TTLReview = "due", true
	default:
		c.TTLState = "active"
	}
}

func (c *ObserveStatus) visit(r store.ObserveMember, at time.Time) {
	c.Limited = true
	c.Status = "unknown"
	// An old, unstamped visit can predate a legitimate expiry, owner or
	// adoption edit. Preserve the verified link but withhold its old reading.
	if r.UnverifiedVisit {
		return
	}
	if r.SweptAt == nil {
		c.Status = "never"
		c.Overdue = !r.RegisteredAt.IsZero() && at.Sub(r.RegisteredAt) >= staleVisit
		return
	}
	if r.SweptAt.After(at) || r.SweptAt.Before(r.RegisteredAt) {
		return
	}
	c.SweptAt, c.SweepStatus = r.SweptAt, r.SweepStatus
	c.Overdue = at.Sub(*c.SweptAt) >= staleVisit
	if r.LastCount != nil && *r.LastCount >= 0 && r.LastAt != nil &&
		!r.LastAt.Before(r.RegisteredAt) && !r.LastAt.After(*r.SweptAt) {
		c.LastObservedAt, c.LastKnownExposureFindings = r.LastAt, r.LastCount
	}
	switch r.SweepStatus {
	case store.ObserveUnreachable, store.ObserveFailed:
		c.Status = r.SweepStatus
		return
	case store.ObserveOK:
		c.measure(r)
	default:
		c.SweepStatus = ""
	}
}

func (c *ObserveStatus) measure(r store.ObserveMember) {
	if r.Count == nil || *r.Count < 0 {
		return
	}
	complete := false
	if r.Total != nil && r.Complete != nil && *r.Total > 0 && *r.Complete >= 0 &&
		*r.Complete <= *r.Total {
		pct := 100 * float64(*r.Complete) / float64(*r.Total)
		c.CoveragePct = &pct
		complete = *r.Complete == *r.Total
	}
	if *r.Count == 0 && !complete {
		return
	}
	if c.Overdue {
		c.Status = "stale"
		c.LastObservedAt, c.LastKnownExposureFindings = r.SweptAt, r.Count
		return
	}
	c.Status, c.ExposureFindings, c.Limited = store.ObserveOK, r.Count, !complete
	c.LastObservedAt, c.LastKnownExposureFindings = nil, nil
}

func (c *ObserveStatus) advise() {
	c.Urgency = "review"
	switch {
	case c.ExposureFindings != nil && *c.ExposureFindings > 0:
		c.Urgency, c.NextAction = "high", "review_exposure"
		c.Reason = "Exposure checks found access to review. Verify the grants with the owner."
	case c.LastKnownExposureFindings != nil && *c.LastKnownExposureFindings > 0:
		c.Urgency, c.NextAction = "high", "review_exposure"
		c.Reason = "An earlier visit found exposed access. Check access and confirm a fresh visit."
	case c.TTLReview:
		c.NextAction = "review_ttl"
		c.Reason = "Confirm with the current owner whether to retain this database."
	case c.Status == store.ObserveUnreachable:
		c.NextAction = "restore_access"
		c.Reason = "Verify the member is reachable and the read-only account can connect."
	case c.Status == store.ObserveFailed || c.Overdue:
		c.NextAction = "inspect_sweep"
		c.Reason = "Check the sweeper and confirm the next visit completes."
	case c.Status == "never" && c.RegisteredAt != nil:
		c.Urgency, c.NextAction = "none", "await_sweep"
		c.Reason = "The first read-only visit is pending."
	case c.Limited:
		c.NextAction = "check_coverage"
		c.Reason = "Verify access to the catalogs and check the next exposure results."
	default:
		c.Urgency = "none"
		c.Reason = "The latest exposure checks completed without findings."
	}
}
