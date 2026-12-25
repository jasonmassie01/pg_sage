package executor

import (
	"errors"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/pg-sage/sidecar/internal/policy"
)

// ProcessChanges covers all executors including new fleet members. A per-
// database snapshot would race a new Apply between checking and shutting down.
var ProcessChanges ChangeDrain

// Lets a waiting client distinguish cancellation from a fast restart.
var drainInstance = time.Now().UnixMilli()

// ChangeDrain closes admission and schedules one restart at the last exit.
// It is independent of the emergency stop, which remains in force on cancel.
type ChangeDrain struct {
	mu        sync.Mutex
	active    map[uint64]string
	revision  uint64
	restart   func()
	committed bool
}

type DrainStatus struct {
	Instance int64    `json:"instance"`
	Status   string   `json:"status"`
	For      []string `json:"for"`
	Revision uint64   `json:"revision"`
}

// Enter either joins the set of work a restart waits for or refuses to
// start. The returned function is safe to call more than once.
func (d *ChangeDrain) Enter(label string) (func(), error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.committed || d.restart != nil {
		return nil, errors.New("pg_sage is restarting. Try this change again after it returns")
	}
	if d.active == nil {
		d.active = make(map[uint64]string)
		d.revision = uint64(time.Now().UnixMilli())
	}
	d.revision++
	id := d.revision
	d.active[id] = label
	return func() { d.leave(id) }, nil
}

func (d *ChangeDrain) leave(id uint64) {
	d.mu.Lock()
	if _, ok := d.active[id]; !ok {
		d.mu.Unlock()
		return
	}
	delete(d.active, id)
	d.revision++
	var start func()
	if len(d.active) == 0 && d.restart != nil {
		start, d.restart, d.committed = d.restart, nil, true
	}
	d.mu.Unlock()
	if start != nil {
		start()
	}
}

// Request binds immediate confirmation to the exact active set the person
// reviewed. A change finishing and another beginning invalidates it even
// if both have the same label.
func (d *ChangeDrain) Request(force bool, confirmed uint64, start func()) (DrainStatus, bool) {
	d.mu.Lock()
	if start == nil || d.committed || (force && len(d.active) > 0 && confirmed != d.revision) {
		status := d.statusLocked()
		d.mu.Unlock()
		return status, false
	}
	immediate := force || len(d.active) == 0
	if immediate {
		d.committed = true
		d.restart = nil
	} else {
		d.restart = start
	}
	status := d.statusLocked()
	d.mu.Unlock()
	if immediate {
		start()
	}
	return status, true
}

func (d *ChangeDrain) Cancel() (DrainStatus, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.restart == nil {
		return d.statusLocked(), false
	}
	d.restart = nil
	return d.statusLocked(), true
}

func (d *ChangeDrain) Status() DrainStatus {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.statusLocked()
}

func (d *ChangeDrain) statusLocked() DrainStatus {
	s := DrainStatus{Status: "idle", Instance: drainInstance,
		Revision: d.revision, For: make([]string, 0, len(d.active))}
	if d.committed {
		s.Status = "restarting"
	} else if d.restart != nil {
		s.Status = "waiting"
	}
	for _, name := range d.active {
		s.For = append(s.For, name)
	}
	sort.Strings(s.For)
	return s
}

var safeRestartName = regexp.MustCompile(`^[A-Za-z0-9_.$-]{1,128}$`)

// Never put SQL, connection strings or free-form request text on this route.
func (e *Executor) restartLabel(req policy.ActionRequest) string {
	label := "Database change"
	if req.Contract != nil {
		switch key := req.Contract.ActionType; key {
		case "create_index_concurrently":
			label = "Add an index"
		case "reindex_concurrently":
			label = "Rebuild an index"
		case policy.ActionRestoreDroppedIndex:
			label = "Restore an index"
		default:
			if safeRestartName.MatchString(key) {
				label = strings.ReplaceAll(key, "_", " ")
			}
		}
	}
	if len(req.TargetObjs) > 0 {
		target, _, _ := strings.Cut(req.TargetObjs[0], "|")
		if safeRestartName.MatchString(target) {
			label += " on " + target
		}
	}
	if safeRestartName.MatchString(e.databaseName) {
		label += " (" + e.databaseName + ")"
	}
	return label
}
