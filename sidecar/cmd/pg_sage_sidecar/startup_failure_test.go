package main

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pg-sage/sidecar/internal/databricksauth"
)

func TestRetryableStartup(t *testing.T) {
	for _, tc := range []struct {
		err   error
		retry bool
	}{
		{nil, false}, {context.Canceled, false}, {context.DeadlineExceeded, true},
		{errors.New("invalid DSN"), false},
		{fmt.Errorf("lookup: %w", databricksauth.ErrEndpointPermanent), false},
		{&pgconn.PgError{Code: "28P01"}, false},
		{fmt.Errorf("busy: %w", &pgconn.PgError{Code: "53300"}), true},
		{&pgconn.PgError{Code: "57P03"}, true}, {&pgconn.PgError{Code: "08006"}, true},
	} {
		if got := retryableStartup(tc.err); got != tc.retry {
			t.Fatalf("error %v, retry=%t, want %t", tc.err, got, tc.retry)
		}
	}
}
