package main

import (
	"io/fs"
	"math"
	"os"
	"runtime/debug"
	"testing"
)

// No concurrent access tests: the plan is made once, before any worker
// starts, from arguments it does not share. No LLM or SQL is involved.

const (
	oneGiB = int64(1) << 30
	// oneGiBShare is 80% of 1 GiB.
	oneGiBShare = int64(858993459)
)

func fakeEnv(kv map[string]string) func(string) string {
	return func(k string) string { return kv[k] }
}

func fakeFiles(files map[string]string) func(string) ([]byte, error) {
	return func(p string) ([]byte, error) {
		if s, ok := files[p]; ok {
			return []byte(s), nil
		}
		return nil, fs.ErrNotExist
	}
}

func TestContainerMemoryLimit(t *testing.T) {
	v2, v1 := cgroupMemoryLimits[0], cgroupMemoryLimits[1]
	for name, tc := range map[string]struct {
		files map[string]string
		want  int64
	}{
		"no container":        {nil, 0},
		"v2 limit":            {map[string]string{v2: "1073741824\n"}, oneGiB},
		"v2 unlimited":        {map[string]string{v2: "max\n"}, 0},
		"v1 limit":            {map[string]string{v1: "536870912\n"}, oneGiB / 2},
		"v1 unlimited":        {map[string]string{v1: "9223372036854771712\n"}, 0},
		"v2 wins over v1":     {map[string]string{v2: "max", v1: "536870912"}, 0},
		"empty file":          {map[string]string{v2: ""}, 0},
		"zero":                {map[string]string{v2: "0"}, 0},
		"negative":            {map[string]string{v2: "-1"}, 0},
		"more than 64 bits":   {map[string]string{v2: "99999999999999999999"}, 0},
		"not a number at all": {map[string]string{v2: "1Gi"}, 0},
	} {
		if got := containerMemoryLimit(fakeFiles(tc.files)); got != tc.want {
			t.Errorf("%s: limit %d, want %d", name, got, tc.want)
		}
	}
}

// Go's own variables win, each on its own; the default is one notch above
// Go's, never "off".
func TestPlanRuntimeMemory(t *testing.T) {
	limited := map[string]string{cgroupMemoryLimits[0]: "1073741824"}
	limit := oneGiBShare
	for name, tc := range map[string]struct {
		env   map[string]string
		files map[string]string
		want  memoryPlan
	}{
		"no container":   {nil, nil, memoryPlan{gcPercent: 200}},
		"container":      {nil, limited, memoryPlan{gcPercent: 200, softLimit: limit}},
		"GOGC set":       {map[string]string{"GOGC": "100"}, limited, memoryPlan{softLimit: limit}},
		"GOGC off":       {map[string]string{"GOGC": "off"}, nil, memoryPlan{}},
		"GOMEMLIMIT set": {map[string]string{"GOMEMLIMIT": "300MiB"}, limited,
			memoryPlan{gcPercent: 200}},
		"both set": {map[string]string{"GOGC": "50", "GOMEMLIMIT": "1GiB"}, limited,
			memoryPlan{}},
	} {
		if got := planRuntimeMemory(fakeEnv(tc.env), fakeFiles(tc.files)); got != tc.want {
			t.Errorf("%s: plan %+v, want %+v", name, got, tc.want)
		}
	}
}

// State: the plan reaches the Go runtime, and a value the operator set
// stays.
func TestTuneRuntimeMemoryAppliesThePlan(t *testing.T) {
	oldPercent := debug.SetGCPercent(100)
	oldLimit := debug.SetMemoryLimit(math.MaxInt64)
	t.Cleanup(func() { debug.SetGCPercent(oldPercent); debug.SetMemoryLimit(oldLimit) })
	oldFiles := cgroupMemoryLimits
	t.Cleanup(func() { cgroupMemoryLimits = oldFiles })
	file := t.TempDir() + "/memory.max"
	if err := os.WriteFile(file, []byte("1073741824\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cgroupMemoryLimits = []string{file}

	t.Setenv("GOGC", "150")
	t.Setenv("GOMEMLIMIT", "1GiB")
	tuneRuntimeMemory()
	if p, l := debug.SetGCPercent(100), debug.SetMemoryLimit(-1); p != 100 || l != math.MaxInt64 {
		t.Fatalf("operator's settings replaced: percent %d limit %d", p, l)
	}
	t.Setenv("GOGC", "")
	t.Setenv("GOMEMLIMIT", "")
	tuneRuntimeMemory()
	if p := debug.SetGCPercent(100); p != defaultGCPercent {
		t.Errorf("GC percent %d, want %d", p, defaultGCPercent)
	}
	if l := debug.SetMemoryLimit(-1); l != oneGiBShare {
		t.Errorf("soft limit %d, want 80%% of 1 GiB", l)
	}
}
