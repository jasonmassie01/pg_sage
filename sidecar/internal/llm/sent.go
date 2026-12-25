package llm

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"time"
)

// Record only the size and shape of outbound model calls. Keeping full
// prompts would expose private questions to other users on the installation.
type Send struct {
	At       time.Time `json:"at"`
	Purpose  string    `json:"purpose"`
	Bytes    int       `json:"bytes"`
	Messages int       `json:"messages"`
	Tools    int       `json:"tools"`
}
type History struct {
	Started time.Time `json:"started"`
	Calls   []Send    `json:"calls"`
}
type sendLog struct {
	mu      sync.Mutex
	started time.Time
	calls   []Send
}

var dispatches = sendLog{started: time.Now().UTC()}

func (l *sendLog) record(ctx context.Context, body []byte) {
	var shape struct {
		Messages []json.RawMessage `json:"messages"`
		Tools    []json.RawMessage `json:"tools"`
	}
	if json.Unmarshal(body, &shape) != nil {
		return
	}
	row := Send{At: time.Now().UTC(), Purpose: PurposeOf(ctx), Bytes: len(body),
		Messages: len(shape.Messages), Tools: len(shape.Tools)}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.calls) == 50 {
		l.calls = l.calls[:copy(l.calls, l.calls[1:])]
	}
	l.calls = append(l.calls, row)
}

func (l *sendLog) snapshot() History {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := History{Started: l.started, Calls: slices.Clone(l.calls)}
	slices.Reverse(out.Calls)
	return out
}

func Sent() History { return dispatches.snapshot() }
