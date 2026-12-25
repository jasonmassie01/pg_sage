//go:build !cgo

package coordinator

import "github.com/pg-sage/sidecar/internal/sqlast"

func parseHistorySQL(string) (historyQuery, error) {
	return historyQuery{}, sqlast.ErrUnavailable
}
