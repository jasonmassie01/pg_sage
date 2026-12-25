package optimizer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/sanitize"
)

type plannerCosts struct {
	randomPage, tuple, indexTuple float64
	shared                        int64
}

func estimateGain(rows, pages int64, sel, total, node float64, c plannerCosts) float64 {
	if rows <= 0 || pages <= 0 || !(sel > 0 && sel <= 1) || !(total > 0 && node > 0 && node <= total) ||
		!(c.randomPage > 0 && c.tuple >= 0 && c.indexTuple >= 0) || math.IsInf(total, 0) {
		return 0
	}
	n := float64(rows) * sel
	heap := -float64(pages) * math.Expm1(-n/float64(pages))
	cost := (3+heap)*c.randomPage + n*(c.tuple+c.indexTuple)
	return min(.95, max(0, (node-cost)/total))
}

type costNode struct {
	Kind     string     `json:"Node Type"`
	Relation string     `json:"Relation Name"`
	Total    float64    `json:"Total Cost"`
	Plans    []costNode `json:"Plans"`
}

func (n costNode) scanCost(table string) float64 {
	if n.Relation == table && (n.Kind == "Seq Scan" || n.Kind == "Parallel Seq Scan") {
		return n.Total
	}
	var best float64
	for _, p := range n.Plans {
		best = max(best, p.scanCost(table))
	}
	return best
}

func estimateRead(plan []byte, q QueryInfo, tc TableContext, keys []string, c plannerCosts) readCost {
	var roots []struct{ Plan costNode }
	if json.Unmarshal(plan, &roots) != nil || len(roots) != 1 {
		return readCost{}
	}
	n := roots[0].Plan
	scan := n.scanCost(tc.Table)
	f, ok := parseFloorFilters(q.Text, tc.Table)
	if !ok || scan <= 0 {
		return readCost{}
	}
	sel := 1.0
	for _, column := range keys {
		if !slices.Contains(f.eq, column) {
			break
		}
		fraction, ok := floorSelectivity(tc, column)
		if !ok || !(fraction > 0 && fraction <= 1) {
			return readCost{}
		}
		sel *= fraction
	}
	if sel >= 1 {
		return readCost{}
	}
	gain := estimateGain(tc.LiveTuples, tc.RelPages, sel, n.Total, scan, c)
	return readCost{q.QueryID, n.Total, n.Total * (1 - gain)}
}

// Use the same bounded, version-aware plan reader as the hypothetical
// path. No extension is installed. Every statement must be a single read.
func (o *Optimizer) estimate(ctx context.Context, tc TableContext, keys []string,
	queries []QueryInfo, c plannerCosts) (res WhatIfResult, err error) {
	tx, err := o.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return res, fmt.Errorf("begin estimate: %w", err)
	}
	defer func() {
		rb := tx.Rollback(context.WithoutCancel(ctx))
		if rb != nil && !errors.Is(rb, pgx.ErrTxClosed) {
			err = errors.Join(err, rb)
		}
	}()
	if err := boundSession(ctx, tx, o.catalogTimeouts.Lock); err != nil {
		return res, err
	}
	session := hypopgSession{tx: tx, version: tc.PGMajor * 10000}
	for _, q := range queries {
		if sanitize.RejectMultiStatement(q.Text) != nil {
			res.UnplannedQueryIDs = append(res.UnplannedQueryIDs, q.QueryID)
			continue
		}
		plan, e := session.planSearch(ctx, q)
		if e != nil {
			if ctx.Err() != nil || errors.Is(e, errSessionBroken) || isLockTimeout(e) {
				return res, fmt.Errorf("plan estimate: %w", e)
			}
			res.UnplannedQueryIDs = append(res.UnplannedQueryIDs, q.QueryID)
			continue
		}
		cost := estimateRead(plan, q, tc, keys, c)
		if cost.before > 0 {
			res.costs = append(res.costs, cost)
		}
	}
	return res, nil
}
