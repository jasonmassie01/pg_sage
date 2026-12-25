package grants

import (
	"sync"
	"testing"

	"github.com/pg-sage/sidecar/internal/agentguard/asklimit"
)

func TestAgentAsksShareOneSlotAndRepeatWithoutPressure(t *testing.T) {
	f, _ := unprovisionedGrantFixture(t)
	ctx := asklimit.Bind(t.Context(), f.p.ID, "mcp:orders")
	var wg sync.WaitGroup
	ids := make([]int64, 6)
	for i := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// The fake decider records calls, so each requester owns a separate one.
			result, err := f.service(allow()).RequestCapability(ctx, f.p.ID, f.capability("id"))
			if err != nil || result.RequestID < 1 {
				t.Errorf("request %d: %+v %v", i, result, err)
			}
			ids[i] = result.RequestID
		}()
	}
	wg.Wait()
	for _, id := range ids {
		if id != ids[0] {
			t.Fatalf("split requests: %v", ids)
		}
	}
	for i := 1; i < 10; i++ {
		req := f.capability("id")
		req.DurationMinutes += i
		r, err := f.service(allow()).RequestCapability(ctx, f.p.ID, req)
		if err != nil || r.RequestID < 1 || r.RequestID == ids[0] {
			t.Fatal(r, err)
		}
	}
	last, err := f.service(allow()).RequestCapability(ctx, f.p.ID, f.capability("id"))
	if err != nil || last.RequestID != ids[0] {
		t.Fatal("repeated ask at limit", last, err)
	}
	r, err := f.service(allow()).RequestCapability(ctx, f.p.ID, f.capability("code"))
	if err != nil || r.RequestID != 0 || r.ReasonCode != "too_many_requests" {
		t.Fatal(r, err)
	}
	count, err := CountPendingRequests(ctx, f.target.Pool, f.p.ID)
	if err != nil || count != 10 {
		t.Fatal(count, err)
	}
}
