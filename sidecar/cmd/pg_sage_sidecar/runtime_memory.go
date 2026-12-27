package main

import (
	"math"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
)

const (
	// defaultGCPercent lets the heap grow to three times what is in use
	// before a collection, where Go's default is twice. A collector cycle
	// on a large database allocates more than it keeps, so at 100 it was
	// collected twice per cycle, about a quarter of the sidecar's CPU.
	defaultGCPercent = 200
	// containerMemoryShare is the part of a container's memory limit the
	// Go heap may use before it is collected more often instead of
	// growing. The rest is for memory Go does not count (the SQL parser).
	containerMemoryShare = 0.8
)

// cgroupMemoryLimits are the files a container's memory limit is in,
// cgroup v2 first. Outside a container neither is there.
var cgroupMemoryLimits = []string{
	"/sys/fs/cgroup/memory.max", "/sys/fs/cgroup/memory/memory.limit_in_bytes",
}

// memoryPlan is the garbage collector's growth percent and soft memory
// limit in bytes; 0 leaves Go's own setting.
type memoryPlan struct {
	gcPercent int
	softLimit int64
}

// tuneRuntimeMemory trades memory for CPU within the container's memory
// limit. GOGC and GOMEMLIMIT, Go's own variables, win when set.
func tuneRuntimeMemory() {
	plan := planRuntimeMemory(os.Getenv, os.ReadFile)
	if plan.gcPercent > 0 {
		debug.SetGCPercent(plan.gcPercent)
	}
	if plan.softLimit > 0 {
		debug.SetMemoryLimit(plan.softLimit)
	}
}

func planRuntimeMemory(getenv func(string) string,
	readFile func(string) ([]byte, error)) memoryPlan {
	var plan memoryPlan
	if getenv("GOGC") == "" {
		plan.gcPercent = defaultGCPercent
	}
	if getenv("GOMEMLIMIT") == "" {
		plan.softLimit = int64(float64(containerMemoryLimit(readFile)) * containerMemoryShare)
	}
	return plan
}

// containerMemoryLimit is the container's memory limit in bytes, 0 when
// there is none ("max", or cgroup v1's near-MaxInt64) or it is unreadable.
func containerMemoryLimit(readFile func(string) ([]byte, error)) int64 {
	for _, path := range cgroupMemoryLimits {
		raw, err := readFile(path)
		if err != nil {
			continue // the other cgroup version, or no container
		}
		limit, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
		if err != nil || limit <= 0 || limit > math.MaxInt64/2 {
			return 0
		}
		return limit
	}
	return 0
}
