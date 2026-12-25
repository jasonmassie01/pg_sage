package urgency_test

import (
	"slices"
	"testing"
	"time"

	u "github.com/pg-sage/sidecar/internal/urgency"
)

func TestCompare(t *testing.T) {
	soon, late := at.Add(day), at.Add(30*day)
	want := []u.Item{
		{Urgency: u.Now, By: &soon}, {Urgency: u.Now}, {Urgency: u.Plan, By: &soon},
		{Urgency: u.Plan, By: &late},
		{Urgency: u.Plan, Horizon: u.ThisWeek, SavedPerDay: time.Minute},
		{Urgency: u.Plan, Horizon: u.ThisMonth, SavedPerDay: 3 * time.Hour},
		{Urgency: u.Plan, Horizon: u.ThisMonth}, {Urgency: u.Plan},
		{Urgency: u.Tidy, SavedPerDay: 3 * time.Hour}, {Urgency: u.Tidy, SavedPerDay: time.Minute},
		{Urgency: u.Tidy},
	}
	got := slices.Clone(want)
	slices.Reverse(got)
	slices.SortStableFunc(got, u.Compare)
	if !slices.Equal(got, want) {
		t.Errorf("order %+v", got)
	}
	for i, a := range want {
		for j, b := range want {
			if sign := u.Compare(a, b); (sign < 0) != (i < j) || (sign == 0) != (i == j) {
				t.Errorf("items %d and %d compare as %d", i, j, sign)
			}
		}
	}
}
