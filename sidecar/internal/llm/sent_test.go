package llm

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestDispatchHistoryStoresMetadataOnly(t *testing.T) {
	log := &sendLog{started: time.Now()}
	var wg sync.WaitGroup
	for i := range 70 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			log.record(WithPurpose(t.Context(), "ask"), []byte(fmt.Sprintf(
				`{"messages":[{"content":"private-question-%d"}],"tools":[]}`, i)))
		}()
	}
	wg.Wait()
	data := log.snapshot()
	raw, err := json.Marshal(data)
	if err != nil || len(data.Calls) != 50 || strings.Contains(string(raw), "private-question") ||
		data.Calls[0].Messages != 1 || data.Calls[0].Purpose != "ask" {
		t.Fatalf("unsafe history: %v", err)
	}
	data.Calls[0].Purpose = "mutated"
	if log.snapshot().Calls[0].Purpose != "ask" {
		t.Fatal("history shares mutable slice")
	}
}
