package words

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"testing"
	"time"
)

type example struct {
	Op, Want, Now, Zone string
	Value               any
}

func TestSharedDisplayContract(t *testing.T) {
	raw, err := os.ReadFile("testdata/format.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []example
	if err := json.Unmarshal(raw, &cases); err != nil || len(cases) < 60 {
		t.Fatalf("contract cases %d: %v", len(cases), err)
	}
	for i, tc := range cases {
		t.Run(fmt.Sprintf("%d/%s", i, tc.Op), func(t *testing.T) {
			t.Parallel()
			if got := render(t, tc); got != tc.Want {
				t.Fatalf("%s(%v) got %q want %q", tc.Op, tc.Value, got, tc.Want)
			}
		})
	}
}

func render(t *testing.T, tc example) string {
	t.Helper()
	n, _ := tc.Value.(float64)
	switch tc.Value {
	case "Infinity":
		n = math.Inf(1)
	case "NaN":
		n = math.NaN()
	}
	switch tc.Op {
	case "count":
		return Count(n)
	case "countOf":
		return CountOf(n, "session", "sessions")
	case "percent":
		return Percent(n)
	case "slower":
		return Slower(n)
	case "size":
		return Size(n)
	case "duration":
		return Seconds(n)
	}
	at, err := time.Parse(time.RFC3339, tc.Value.(string))
	if err != nil {
		t.Fatal(err)
	}
	if tc.Op == "day" {
		return Day(at, tc.Zone)
	}
	now, err := time.Parse(time.RFC3339, tc.Now)
	if err != nil || tc.Op != "clock" {
		t.Fatalf("clock %s: %v", tc.Op, err)
	}
	return Clock(at, now, tc.Zone)
}

func TestDetailsAndZoneFallback(t *testing.T) {
	for n, want := range map[int64]string{
		0: "0 bytes", 1: "1 byte", 512: "512 bytes", 1023: "1,023 bytes",
		1024: "1,024 bytes", 1536: "1,536 bytes", 1048576: "1.0 MB (1,048,576 bytes)",
		1 << 30: "1.0 GB (1,073,741,824 bytes)", 1 << 40: "1.0 TB (1,099,511,627,776 bytes)",
		-1: "",
	} {
		if got := SizeExact(n); got != want {
			t.Errorf("exact %d = %q", n, got)
		}
	}
	at := time.Date(2027, 3, 14, 8, 0, 0, 0, time.UTC)
	if AlertTime(at, "invalid-zone") != "14 Mar 08:00 UTC" ||
		AlertTime(at, "America/Chicago") != "14 Mar 03:00 CDT" ||
		Clock(time.Time{}, at, "UTC") != "" || Duration(-time.Second) != "" {
		t.Fatal("missing time, invalid duration or zone handling")
	}
}
