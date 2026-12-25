package main

import (
	"context"
	"errors"
	"time"

	prov "github.com/pg-sage/sidecar/internal/provider"
)

const (
	// providerUnknown is the answer when a probe errored: it matches no
	// action's provider support list and is not a managed service, so
	// provider-gated actions wait for a probe that succeeds.
	providerUnknown     = "unknown"
	providerSelfManaged = "self-managed"
	// providerProbeTimeout bounds each probe statement on its own.
	providerProbeTimeout = prov.ProbeTimeout
)

// providerStartupBackoff is the wait before each startup retry.
var providerStartupBackoff = []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}

type providerQuerier = prov.ProbeQuerier

// providerDetector runs the provider probes, with startup retries.
type providerDetector struct {
	query   prov.ProbeQuerier
	timeout time.Duration
	backoff []time.Duration
	sleep   func(context.Context, time.Duration) error
}

func newProviderDetector(q providerQuerier) providerDetector {
	return providerDetector{query: q, timeout: providerProbeTimeout,
		backoff: providerStartupBackoff, sleep: sleepContext}
}

// detect probes, retrying after each backoff step, and settles on unknown
// (with the last error) when every attempt errored.
func (d providerDetector) detect(ctx context.Context) (string, error) {
	provider, err := d.probeOnce(ctx)
	for _, wait := range d.backoff {
		if err == nil {
			return provider, nil
		}
		if sleepErr := d.sleep(ctx, wait); sleepErr != nil {
			return providerUnknown, errors.Join(err, sleepErr)
		}
		provider, err = d.probeOnce(ctx)
	}
	return provider, err
}

// probeOnce runs every probe in order. The first positive answer names the
// provider; no positive answer is self-managed; any probe error is unknown.
func (d providerDetector) probeOnce(ctx context.Context) (string, error) {
	return prov.ProbeOnce(ctx, d.query, d.timeout)
}

// sleepContext waits for d or until ctx ends.
func sleepContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
