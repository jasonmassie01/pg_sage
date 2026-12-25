package optimizer

import "strings"

// These model the former cutoffs used by old optimizer fixtures. Real
// admissions use observed daily savings and the exact predicate value.
func filterByMinCalls(queries []QueryInfo, minCalls int64) []QueryInfo {
	var filtered []QueryInfo
	for _, q := range queries {
		if q.Calls >= minCalls {
			filtered = append(filtered, q)
		}
	}
	return filtered
}

// lookupSelectivity returns the most common value frequency for a
// column from ColStat data. Returns 1.0 if not found.
func lookupSelectivity(colStats []ColStat, column string) float64 {
	for _, cs := range colStats {
		if strings.EqualFold(cs.Column, column) {
			if len(cs.MostCommonFreqs) > 0 {
				return cs.MostCommonFreqs[0]
			}
			return 1.0
		}
	}
	return 1.0
}
