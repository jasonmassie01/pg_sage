//go:build reviewbench

package coordinator

import (
	"encoding/json"
	"errors"
	"fmt"
)

// A legacy recording can lack both block columns in both reference rows.
// Never discard a partial record or infer telemetry from an absent field.
type blockPair struct {
	PriorReads, PriorTemp, RecentReads, RecentTemp int64
}

func referenceBlocks(facts map[string]json.RawMessage) (*blockPair, error) {
	var obs struct{ Hourly []map[string]json.RawMessage }
	if err := json.Unmarshal(facts["observations"], &obs); err != nil {
		return nil, fmt.Errorf("decode block observations: %w", err)
	}
	if len(obs.Hourly) != 2 {
		return nil, errors.New("expected exactly two hours of observations")
	}
	var fields [4]int64
	count := 0
	for i, row := range obs.Hourly {
		for j, key := range []string{"shared_blks_read", "temp_blks_written"} {
			raw, ok := row[key]
			if !ok {
				continue
			}
			var val *int64
			if err := json.Unmarshal(raw, &val); err != nil || val == nil || *val < 0 {
				return nil, fmt.Errorf("invalid %s in hour %d", key, i)
			}
			fields[2*i+j] = *val
			count++
		}
	}
	if count == 0 {
		return nil, nil
	}
	if count != len(fields) {
		return nil, errors.New("partial block evidence")
	}
	return &blockPair{fields[0], fields[1], fields[2], fields[3]}, nil
}

func verifyReplayIO(prior, current benchTrial) (bool, error) {
	saved, err := referenceBlocks(prior.Facts)
	if err != nil {
		return false, err
	}
	live, err := referenceBlocks(current.Facts)
	if err != nil {
		return false, err
	}
	if live == nil {
		return false, errors.New("missing replay block observations")
	}
	if saved != nil && *saved != *live {
		return false, errors.New("source and replay block counters differ")
	}
	for _, trial := range []benchTrial{prior, current} {
		c := trial.Discovery.Contrast
		if c == nil {
			if trial.Discovery.QueryID != "" {
				return false, errors.New("missing measured contrast")
			}
			continue
		}
		observed := blockPair{c.PriorReads, c.PriorTemp, c.RecentReads, c.RecentTemp}
		if observed != *live {
			return false, errors.New("block contrast differs from replay rows")
		}
	}
	return saved == nil, nil
}

func matchingPromptCount(prior, current benchTrial) int {
	if prior.Request == nil || current.Request == nil {
		return 0
	}
	matches := 0
	for i, h := range prior.Request.Hashes {
		if i < len(current.Request.Hashes) && h == current.Request.Hashes[i] {
			matches++
		}
	}
	return matches
}
