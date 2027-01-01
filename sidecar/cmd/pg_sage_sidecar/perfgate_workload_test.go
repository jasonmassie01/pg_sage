//go:build perfgate

package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	osexec "os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/testsupport/perfgate"
)

// The application workload runs in a process of its own, as a customer's
// application does: gate G charges the sidecar's CPU, and in this process
// the workload's own statements were 9 percent of it (2026-12-27).
const (
	perfWorkloadDSNEnv    = "PG_SAGE_PERF_WORKLOAD_DSN"
	perfWorkloadTablesEnv = "PG_SAGE_PERF_WORKLOAD_TABLES"
)

func init() {
	if dsn := os.Getenv(perfWorkloadDSNEnv); dsn != "" {
		os.Exit(perfWorkloadProcess(dsn, strings.Split(os.Getenv(perfWorkloadTablesEnv), ",")))
	}
}

// perfWorkloadProcess sends statements until its standard input closes,
// then prints how many it sent.
func perfWorkloadProcess(dsn string, hot []string) int {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		cancel()
	}()
	sent, err := runPerfWorkload(ctx, dsn, hot)
	if err != nil {
		fmt.Fprintf(os.Stderr, "perf workload after %d statements: %v\n", sent, err)
		return 1
	}
	fmt.Println(sent)
	return 0
}

// runPerfWorkload runs a light application workload on the hot tables so
// the collector, query store and analyzer have live statements to process.
// Its statements carry perfgate.WorkloadTag and are excluded.
func runPerfWorkload(ctx context.Context, dsn string, hot []string) (int, error) {
	pc, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return 0, fmt.Errorf("workload dsn: %w", err)
	}
	pc.MaxConns = 2
	pc.ConnConfig.RuntimeParams["application_name"] = "perfgate_workload"
	wp, err := pgxpool.NewWithConfig(ctx, pc)
	if err != nil {
		return 0, fmt.Errorf("workload pool: %w", err)
	}
	defer wp.Close()
	tag := "/* " + perfgate.WorkloadTag + " */ "
	shapes := []string{
		tag + "SELECT count(*) FROM %s WHERE tenant_id = $1",
		tag + "SELECT id, payload FROM %s WHERE created_at > now() - interval '1 hour' " +
			"AND tenant_id = $1 ORDER BY created_at DESC LIMIT 10",
		tag + "UPDATE %s SET payload = md5(random()::text) WHERE id = $1",
		tag + "INSERT INTO %s (tenant_id, payload) VALUES ($1, 'w')",
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for sent := 0; ; sent++ {
		select {
		case <-ctx.Done():
			return sent, nil
		case <-ticker.C:
		}
		table := hot[rand.IntN(len(hot))]
		shape := shapes[rand.IntN(len(shapes))]
		_, err := wp.Exec(ctx, fmt.Sprintf(shape, table), rand.IntN(100)+1)
		if err != nil {
			if ctx.Err() != nil {
				return sent, nil
			}
			return sent, fmt.Errorf("statement on %s: %w", table, err)
		}
	}
}

// startPerfWorkload starts the workload process and returns the function
// that stops it. A workload that failed or sent nothing fails the test:
// the gate would have measured an idle database.
func startPerfWorkload(t *testing.T, dsn string, hot []string) func() {
	t.Helper()
	cmd := osexec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), perfWorkloadDSNEnv+"="+dsn,
		perfWorkloadTablesEnv+"="+strings.Join(hot, ","))
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("workload input: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start workload: %v", err)
	}
	var once sync.Once
	stop := func() {
		once.Do(func() {
			_ = stdin.Close()
			err := cmd.Wait()
			sent, parseErr := strconv.Atoi(strings.TrimSpace(stdout.String()))
			if err != nil || parseErr != nil || sent == 0 {
				t.Errorf("workload process: %v, sent %q: %s", err, stdout.String(),
					stderr.String())
				return
			}
			t.Logf("workload: %d statements from its own process", sent)
		})
	}
	t.Cleanup(stop)
	return stop
}
