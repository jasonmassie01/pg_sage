package inbox

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"
)

func observationNotice(n int) ObserveNotice {
	return ObserveNotice{
		RegistrationID: strconv.Itoa(n), Database: "dev-" + strconv.Itoa(n), State: "failed",
		Task: "inspect_sweep", Reason: "Check the failed visit.", Urgency: "review",
		At: time.Unix(int64(n), 0).UTC(),
	}
}

func TestObserveAttentionPreservesPriorityAndExactHref(t *testing.T) {
	rows := make([]ObserveNotice, attentionCap+1)
	for i := range rows {
		rows[i] = observationNotice(i + 1)
	}
	last := &rows[attentionCap]
	last.RegistrationID = "9007199254740993"
	last.State, last.Task, last.Urgency = "ok", "review_exposure", "high"
	last.Reason = "Review the exposed access."
	due := last.At.Add(time.Hour)
	last.DueAt = &due
	calls := 0
	src := ObserveAttention(func(context.Context) ([]ObserveNotice, bool, error) {
		calls++
		return rows, false, nil
	})
	if _, ok := src.(fleetWide); !ok {
		t.Fatal("expected one fleet-wide read")
	}
	items, err := src.List(t.Context(), "")
	if calls != 1 || len(items) != attentionCap || !errors.Is(err, errSourceLimited) {
		t.Fatalf("bounded source calls %d rows %d, err %v", calls, len(items), err)
	}
	i := items[0]
	want := "#/manage-databases?tab=discovered&registration_id=9007199254740993"
	if i.Href != want || i.Attention == nil || i.Attention.RegistrationID != last.RegistrationID ||
		i.Attention.Owner != "admin" || i.Attention.Task != last.Task ||
		i.Attention.State != "ok" || i.Risk != RiskHigh || i.Actionable || i.Database != last.Database ||
		i.Kind != KindAdvice || !i.CreatedAt.Equal(last.At) || i.DueAt == nil || !i.DueAt.Equal(due) {
		t.Fatalf("invalid advice: %+v", i)
	}
}

func TestObserveAttentionPartialMalformedAndUnavailable(t *testing.T) {
	for _, id := range []string{"0", "", "-1", "1#escape", "05", "99999999999999999999"} {
		row := observationNotice(1)
		row.RegistrationID = id
		src := ObserveAttention(func(context.Context) ([]ObserveNotice, bool, error) {
			return []ObserveNotice{observationNotice(2), row}, false, nil
		})
		items, err := src.List(t.Context(), "")
		if len(items) != 1 || items[0].Database != "dev-2" || !errors.Is(err, errSourceLimited) {
			t.Errorf("malformed identity %q: %d items %v", id, len(items), err)
		}
	}
	src := ObserveAttention(func(context.Context) ([]ObserveNotice, bool, error) {
		return nil, true, nil
	})
	if items, err := src.List(t.Context(), ""); len(items) > 0 || !errors.Is(err, errSourceLimited) {
		t.Fatal("incomplete read produced clean count")
	}
	src = ObserveAttention(func(context.Context) ([]ObserveNotice, bool, error) {
		return []ObserveNotice{observationNotice(2)}, false, errors.New("PRIVATE DATABASE ERROR")
	})
	items, err := src.List(t.Context(), "")
	if len(items) != 0 || err == nil || strings.Contains(err.Error(), "PRIVATE") {
		t.Fatalf("unsafe read failure: %d items %v", len(items), err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := src.List(ctx, ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("failed read hid cancellation: %v", err)
	}
}
