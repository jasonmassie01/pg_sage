package rolework

import "testing"

// Pure sizing and rendering. Transactions and races use the executor's
// role-budget integration coverage.
func TestRoleCeiling(t *testing.T) {
	for _, tc := range []struct {
		ram                int64
		slots, limit, want int
	}{
		{16, 100, 512, 40}, {16, 100, 0, 40}, {16, 100, 24, 24},
		{1, 1, 0, 51}, {100, 1, 0, 512}, {0, 100, 512, 0}, {16, 0, 512, 0}, {1, 400, 512, 0},
	} {
		if got := Ceiling(tc.ram<<30, tc.slots, tc.limit); got != tc.want {
			t.Errorf("%+v got %d", tc, got)
		}
	}
}
func TestDailySpillEvidence(t *testing.T) {
	baseline := Sample{Database: "shop", Role: "A\"db", OID: 6, Connections: 100,
		PriorKB: 20 * 1024, Calls: 3, Bytes: 10 << 30, Queries: []int64{8}, Epoch: 29}
	p, ok := Offer(baseline, 16<<30, 512)
	if !ok || p.MB != 40 || p.Statement() != `ALTER ROLE "A""db" IN DATABASE "shop" SET work_mem = '40MB'` ||
		p.Undo() != `ALTER ROLE "A""db" IN DATABASE "shop" RESET work_mem` {
		t.Fatalf("offer: %+v", p)
	}
	prior := "20MB"
	baseline.Prior = &prior
	if p, ok := Offer(baseline, 16<<30, 512); !ok || p.Undo() !=
		`ALTER ROLE "A""db" IN DATABASE "shop" SET work_mem = '20MB'` {
		t.Fatalf("prior: %+v", p)
	}
	for _, bad := range []func(*Sample){
		func(s *Sample) { s.Calls = 0 }, func(s *Sample) { s.Bytes-- },
		func(s *Sample) { s.PriorKB++ }, func(s *Sample) { s.PriorKB = 0 },
		func(s *Sample) { s.Role = "postgres" }, func(s *Sample) { s.OID = 0 },
		func(s *Sample) { s.Queries = nil }, func(s *Sample) { s.Role = "pg_monitor" },
		func(s *Sample) { s.Epoch = 0 }, func(s *Sample) { s.Database = "" },
		func(s *Sample) { s.Role = "rds_superuser" },
		func(s *Sample) { x := "1MB'; reset role"; s.Prior = &x },
	} {
		x := baseline
		bad(&x)
		if _, ok := Offer(x, 16<<30, 512); ok {
			t.Errorf("offered %+v", x)
		}
	}
}
