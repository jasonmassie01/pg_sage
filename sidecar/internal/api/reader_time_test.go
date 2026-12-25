package api

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/cases"
	"github.com/pg-sage/sidecar/internal/notify"
	"github.com/pg-sage/sidecar/internal/recommendation"
)

func TestRetryDateAndChatZones(t *testing.T) {
	now := time.Date(2026, 12, 22, 4, 25, 0, 0, time.UTC)
	next := now.Add(2 * time.Hour)
	r := httptest.NewRequest("GET", "/api/v1/cases?tz=America/Chicago", nil)
	ctx := withReaderZone(r, nil)
	c := cases.Case{}
	cases.AttachRecommendation(&c, recommendation.FindingHead{
		Recommendation: recommendation.Recommendation{
			State: recommendation.StateFailed, NextAttemptAt: &next},
	}, "", readerTime(ctx, now))
	if c.Recommendation == nil || c.Recommendation.NextStep != "Retrying after 22 Dec 00:25 CST" {
		t.Fatalf("lost the reader's day: %+v", c.Recommendation)
	}
	r = httptest.NewRequest("GET", "/api/v1/issues?tz=Bad/Location", nil)
	if readerTime(withReaderZone(r, nil), now).Location() != time.UTC {
		t.Fatal("invalid location must default to UTC without install config")
	}
	ch := notify.Channel{Type: "telegram", QuietTZ: "America/Chicago"}
	if got := chatTime(ch, now); got != "21 Dec 22:25 CST" {
		t.Errorf("chat time %q", got)
	}
	ch.Type = "slack"
	if got := chatTime(ch, now); !strings.HasPrefix(got, "<!date^") || !strings.HasSuffix(got, "UTC>") {
		t.Errorf("Slack fallback %q", got)
	}
}
