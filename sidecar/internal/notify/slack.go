package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/pg-sage/sidecar/internal/words"
)

// Slack Block Kit limits: header plain_text 150 chars, section text
// 3000 chars (G7-B15).
const (
	slackHeaderMax  = 150
	slackSectionMax = 3000
)

// SlackSender delivers notifications via Slack incoming webhooks.
type SlackSender struct {
	client *http.Client
	policy TargetPolicy
}

// NewSlackSender creates a SlackSender that refuses internal targets.
func NewSlackSender() *SlackSender {
	return NewSlackSenderWithPolicy(TargetPolicy{})
}

// NewSlackSenderWithPolicy creates a SlackSender with an explicit
// target policy (AllowPrivate for on-prem relays and tests).
func NewSlackSenderWithPolicy(policy TargetPolicy) *SlackSender {
	return &SlackSender{
		client: policy.HTTPClient(10 * time.Second),
		policy: policy,
	}
}

// Type returns the channel type identifier.
func (s *SlackSender) Type() string { return "slack" }

// Send posts a rich message to the Slack webhook URL.
func (s *SlackSender) Send(
	ctx context.Context, ch Channel, evt Event,
) error {
	webhookURL := ch.Config["webhook_url"]
	if webhookURL == "" {
		return fmt.Errorf("slack channel %q: missing webhook_url",
			ch.Name)
	}

	if err := s.policy.ValidateURL(webhookURL); err != nil {
		return fmt.Errorf("slack channel %q: %w", ch.Name, err)
	}
	payload, err := buildSlackPayload(evt)
	if err != nil {
		return fmt.Errorf("build slack payload: %w", err)
	}
	switch {
	case planToken(evt) != "" && CardInteractive(ch):
		if payload, err = withPlanButtons(payload, evt); err != nil {
			return fmt.Errorf("build slack payload: %w", err)
		}
	case factToken(evt) != "" && CardInteractive(ch):
		if payload, err = withFactButtons(payload, factToken(evt)); err != nil {
			return fmt.Errorf("build slack payload: %w", err)
		}
	case cardToken(evt) != "" && CardInteractive(ch):
		payload, err = withCardButtons(payload, evt)
		if err != nil {
			return fmt.Errorf("build slack payload: %w", err)
		}
	}

	return RedactError(postSlackWebhook(ctx, s.client, webhookURL, payload))
}

func buildSlackPayload(evt Event) ([]byte, error) {
	emoji := notifySeverityEmoji(evt.Severity)
	header := TruncateRunes(fmt.Sprintf("%s %s", emoji, evt.Subject),
		slackHeaderMax)

	blocks := []map[string]any{
		{
			"type": "header",
			"text": map[string]any{
				"type": "plain_text",
				"text": header,
			},
		},
	}

	if evt.Body != "" {
		blocks = append(blocks, map[string]any{
			"type": "section",
			"text": map[string]any{
				"type": "mrkdwn",
				"text": TruncateRunes(EscapeMrkdwn(evt.Body), slackSectionMax),
			},
		})
	}

	ts := words.SlackTime(evt.deliveryTime())
	blocks = append(blocks, map[string]any{
		"type": "context",
		"elements": []map[string]any{
			{
				"type": "mrkdwn",
				"text": fmt.Sprintf(
					"*Event:* %s | *Severity:* %s | %s",
					EscapeMrkdwn(evt.Type), EscapeMrkdwn(evt.Severity), ts),
			},
		},
	})

	return json.Marshal(map[string]any{"text": header, "blocks": blocks})
}

func postSlackWebhook(
	ctx context.Context, client *http.Client,
	url string, payload []byte,
) error {
	req, err := http.NewRequestWithContext(
		ctx, http.MethodPost, url,
		bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("create slack request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("slack http post: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)

	if resp.StatusCode != http.StatusOK {
		return &HTTPStatusError{Service: "slack", Code: resp.StatusCode}
	}
	return nil
}

func notifySeverityEmoji(sev string) string {
	switch sev {
	case "critical":
		return "\xf0\x9f\x94\xb4" // red circle
	case "warning":
		return "\xe2\x9a\xa0\xef\xb8\x8f" // warning sign
	default:
		return "\xe2\x84\xb9\xef\xb8\x8f" // info
	}
}
