package inbox

import (
	"context"
	"errors"
	"strconv"

	"github.com/pg-sage/sidecar/internal/fleet"
)

// Attention identifies a human task, without conferring authority. Its
// identifiers are scoped to Item.Database and stay decimal strings, including
// across JSON clients with a 53-bit limit. No SQL or model text belongs here.
type Attention struct {
	Category         string `json:"category"`
	Owner            string `json:"owner"`
	Task             string `json:"task"`
	Change           string `json:"change"`
	State            string `json:"state,omitempty"`
	RunID            string `json:"run_id,omitempty"`
	ReceiptID        string `json:"receipt_id,omitempty"`
	PlanID           string `json:"plan_id,omitempty"`
	ActionID         string `json:"action_id,omitempty"`
	AttemptID        string `json:"attempt_id,omitempty"`
	SourceActionID   string `json:"source_action_id,omitempty"`
	FindingID        string `json:"finding_id,omitempty"`
	RecommendationID string `json:"recommendation_id,omitempty"`
	EffectKind       string `json:"effect_kind,omitempty"`
	RegistrationID   string `json:"registration_id,omitempty"`
}

const (
	attentionCap       = 200
	uncertainExecution = "execution_uncertain"
	cloneCleanup       = "clone_cleanup"
)

func attentionID(id int64) string {
	if id <= 0 {
		return ""
	}
	return strconv.FormatInt(id, 10)
}

// A draining or newly adopted member can appear in both inventories. Never
// present a second TTL decision based only on a name. An unresolved identity
// makes the count incomplete even if the fleet source returned a useful task.
func reconcileAdvice(res *Result) {
	observed := map[string]bool{}
	for _, it := range res.Items {
		a := it.Attention
		if a == nil || a.Category != "observe_only" || observed[it.Database] {
			continue
		}
		observed[it.Database] = true
		if a.State == "identity_mismatch" {
			res.Errors = append(res.Errors, SourceError{Database: it.Database, Source: string(KindAdvice),
				Error: "could not confirm the current database registration"})
		}
	}
	if len(observed) == 0 {
		return
	}
	out := res.Items[:0]
	for _, it := range res.Items {
		if it.Kind == KindAdvice && it.Attention == nil && it.Source == "sage.sprawl_census" &&
			observed[it.Database] {
			continue
		}
		out = append(out, it)
	}
	res.Items = out
}

// Keep the ordinary plan recovery under its own identity and ahead of
// everything else, including cleanup work on a linked investigation.
func (i Item) priority() int {
	a := i.Attention
	switch {
	case i.urgentRecovery():
		return 0
	case a == nil:
		return 5
	case a.Task == "recover" && a.Category == cloneCleanup:
		return 1
	case a.Category == uncertainExecution && a.State == "executed_but_unrecorded":
		return 1
	case a.Category == uncertainExecution || a.Category == cloneCleanup:
		return 2
	case i.Risk == RiskHigh:
		return 3
	default:
		return 4
	}
}

type attentionRead func(context.Context, *fleet.DatabaseInstance) ([]Item, error)

var (
	errAttemptsUnread = errors.New("could not check unsettled executions")
	errReviewsUnread  = errors.New("could not check Senior DBA investigations")
)

// AttentionSources reads the authorized view only. The live manager is used
// solely to reject a removed or replaced member, including during the read.
// Each source owns its timeout, cap and failure independently of the census.
func AttentionSources(visible, current Instances) []Source {
	wrap := func(read attentionRead, unavailable error) Source {
		return SourceFunc(func(ctx context.Context, db string) ([]Item, error) {
			i, err := instanceOf(visible, db)
			if err != nil || current == nil || i.Name != db || current.GetInstance(db) != i {
				return nil, ErrNotConnected
			}
			items, err := read(ctx, i)
			if current.GetInstance(db) != i {
				return nil, ErrNotConnected
			}
			if err != nil && !errors.Is(err, errSourceLimited) {
				// A decode or SQL diagnostic can include a private operation or model text.
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				return nil, unavailable
			}
			return items, err
		})
	}
	return []Source{wrap(executionAttention, errAttemptsUnread),
		wrap(investigationAttention, errReviewsUnread)}
}
