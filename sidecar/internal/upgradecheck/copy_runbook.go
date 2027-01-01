package upgradecheck

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Runbook describes an operator's next rehearsal. No target has been started.
// ScanMS is elapsed time for this source survey only.
type Runbook struct {
	Local    CopyReport     `json:"local"`
	Shared   []Check        `json:"shared"`
	Text     []DatabaseText `json:"text"`
	Complete bool           `json:"complete"`
	Status   Status         `json:"status"`
	Summary  string         `json:"summary"`
	Scope    string         `json:"scope"`
	Steps    []string       `json:"steps"`
	ScanMS   int64          `json:"scan_ms"`
}

type DatabaseText struct {
	Name  string `json:"name"`
	OID   uint32 `json:"oid"`
	Check Check  `json:"check"`
}

// ScanRunbook reads additional evidence in the same bounded snapshots as
// ScanCopy. The closing inventory is still an independent final observation.
func ScanRunbook(ctx context.Context, o CopyOptions) Runbook {
	if ctx == nil || o.Validate() != nil || ctx.Err() != nil {
		return buildRunbook(ctx, o, nil)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	return buildRunbook(ctx, o, o.read)
}

func buildRunbook(ctx context.Context, o CopyOptions, read readSnapshot) Runbook {
	start := time.Now()
	r := Runbook{Shared: []Check{}, Text: []DatabaseText{}}
	text := make(map[uint32]Check)
	var observe readSnapshot
	if read != nil {
		observe = func(ctx context.Context, q copyRequest) (copySnapshot, error) {
			q.Runbook = true
			s, err := read(ctx, q)
			switch {
			case q.Inventory && q.Expected == (copyServer{}) && s.validIdentity(o):
				r.Shared = append(r.Shared, s.Shared...)
				for _, c := range s.Shared {
					if c.interrupted || c.SQLState == "57014" {
						return s, errors.Join(err, context.Canceled)
					}
				}
			case !q.Inventory && q.Expected == s.ID && q.DB == s.DB && s.Text != nil:
				text[q.DB.OID] = *s.Text
			}
			return s, err
		}
	}
	r.Local = surveyCopy(ctx, o, observe)
	r.ScanMS = time.Since(start).Milliseconds()
	for _, db := range r.Local.Databases {
		c, ok := text[db.OID]
		if !ok || c.ID != "U5" {
			c = missingText()
		}
		r.Text = append(r.Text, DatabaseText{Name: db.Name, OID: db.OID, Check: c})
	}
	r.evaluate()
	return r
}

func missingText() Check {
	return Check{ID: "U5", Title: "Collation and text dependencies",
		Status: Unknown, Incomplete: true, Rows: []Row{},
		Reason: "Text checks are incomplete. Check this database on a stable copy."}
}

func readCopyText(ctx context.Context, tx pgx.Tx, db copyDB, id copyServer) (*Check, error) {
	c := missingText()
	src, err := readSource(ctx, tx)
	if err != nil || !catalogTextOK(tx, src.database, src.locProvider) ||
		src.database != db.Name || src.versionNum != id.Version {
		c.SQLState = sqlState(err)
		return &c, copyInterruption(err)
	}
	in := input{src: src, target: Target{Major: 19, Method: PGUpgrade, Provider: "self-managed"}}
	// Each text read already owns a savepoint. A second release after a
	// cancellation would discard the findings from earlier, successful reads.
	found, err := readTextEvidence(ctx, tx, in, true)
	found.ID, found.Title = c.ID, c.Title
	if err != nil {
		return &found, err
	}
	return &found, ctx.Err()
}

const planScope = "Source copy only. Check role defaults, access, extensions, replication, " +
	"external settings and application behavior separately. " + textScope +
	" No target or switchover was run."

func (r *Runbook) evaluate() {
	r.Scope = planScope
	r.Status = r.Local.Status
	r.Complete = r.Local.Complete && len(r.Shared) == 3
	for _, d := range r.Local.Databases {
		for _, c := range d.Checks {
			if c.Total != len(c.Rows) {
				r.Complete = false
			}
		}
	}
	want := []string{"shared_objects", "startup_settings", "checksums"}
	for i, c := range r.Shared {
		r.include(c, i < len(want) && c.ID == want[i])
	}
	for _, d := range r.Text {
		r.include(d.Check, d.Check.ID == "U5")
	}
	if !r.Complete && r.Status != Block {
		r.Status = Unknown
	}
	r.Summary = r.summary()
	r.Steps = r.instructions()
}

// Only pass a complete, consistent survey. Even a recognizable blocker
// should not hide a missing read, a truncated list or an uncertain target.
func (r *Runbook) include(c Check, expected bool) {
	if c.Status == Block {
		r.Status = Block
	} else if c.Status == Warn && r.Status == Pass {
		r.Status = Warn
	}
	known := c.Status == Block || c.Status == Warn || c.Status == Pass
	if !expected || !known || c.Incomplete || c.SQLState != "" || c.Total != len(c.Rows) {
		r.Complete = false
	}
	if c.ID == "checksums" {
		if checksumOption(c) == "" {
			r.Complete = false
		}
	} else if (c.Status == Pass) != (c.Total == 0) {
		r.Complete = false
	}
}

func checksumOption(c Check) string {
	if c.ID == "checksums" && c.Status == Pass && !c.Incomplete && c.SQLState == "" &&
		c.Total == 1 && len(c.Rows) == 1 {
		switch flag := c.Rows[0]["initdb"]; flag {
		case "--data-checksums", "--no-data-checksums":
			return flag
		}
	}
	return ""
}

func (r Runbook) summary() string {
	summary := r.verdict() + r.encodingNotice()
	if r.Local.Complete {
		return summary
	}
	// A shared blocker can be known even when a member supplied no local
	// results. Do not describe a partial inspection as wholly missing.
	var first string
	n := 0
	for _, db := range r.Local.Databases {
		if db.Gap == "" || len(db.Checks) > 0 || db.Name == "" || db.OID == 0 {
			continue
		}
		if n == 0 {
			first = fmt.Sprintf(" Database %q was not checked (OID %d).", db.Name, db.OID)
		}
		n++
	}
	switch n {
	case 0, 1:
		return summary + first
	case 2:
		return summary + first + " 1 more database was not checked."
	default:
		return summary + first + fmt.Sprintf(" %d more databases were not checked.", n-1)
	}
}

// An encoding blocker is independent of local checks. Only name a member
// when its inventory OID matches the shared finding on this source.
func (r Runbook) encodingNotice() string {
	if r.Local.TargetMajor != 19 || r.Status != Block || r.Local.Problem != "" {
		return ""
	}
	names := make(map[string]string, len(r.Local.Databases))
	for _, db := range r.Local.Databases {
		if db.OID == 0 {
			continue
		}
		oid := fmt.Sprint(db.OID)
		if _, seen := names[oid]; seen {
			names[oid] = ""
		} else {
			names[oid] = db.Name
		}
	}
	for _, c := range r.Shared {
		if c.ID != "shared_objects" || c.Status != Block {
			continue
		}
		for _, row := range c.Rows {
			name := names[row["object"]]
			if row["kind"] == "encoding" && name != "" {
				return fmt.Sprintf(" Database %q uses MULE_INTERNAL.", name)
			}
		}
	}
	return ""
}

func (r Runbook) verdict() string {
	if r.Status == Block {
		if !r.Complete {
			return "The source has upgrade blockers and the checks are incomplete."
		}
		if r.Local.Status == Block {
			for _, db := range r.Local.Databases {
				for _, c := range db.Checks {
					if c.Status == Block {
						return fmt.Sprintf("Resolve the %s blocker in %q before pg_upgrade.",
							strings.ToLower(c.Title), db.Name)
					}
				}
			}
			return r.Local.Summary()
		}
		return "A shared object blocks pg_upgrade to PostgreSQL 19."
	}
	if !r.Complete {
		for _, d := range r.Text {
			if d.Check.Totals["review"] > 0 {
				return "Checks are incomplete, so fill any gaps and compare text results " +
					"on an upgraded copy before cutover."
			}
		}
		return "The source scan is incomplete, so resolve the missing checks before proceeding."
	}
	for _, c := range r.Shared {
		if c.Status == Warn {
			if slices.ContainsFunc(c.Rows, func(row Row) bool { return row["name"] == lockSetting }) {
				return "Review lock capacity and startup settings before rehearsing PostgreSQL 19."
			}
			return "Review startup settings before copying the old configuration to PostgreSQL 19."
		}
	}
	for _, d := range r.Text {
		if d.Check.Status == Warn {
			return fmt.Sprintf("Check text results in %q before moving to PostgreSQL 19.", d.Name)
		}
	}
	return fmt.Sprintf("Source checks found no blockers in %d databases, "+
		"so rehearse the full upgrade on a copy.", r.Local.Required)
}

func (r Runbook) instructions() []string {
	if r.Local.System == "" {
		return []string{"Stop and verify the isolated source, then repeat the read-only scan."}
	}
	var steps []string
	if r.Status != Pass {
		steps = append(steps, "Hold the move. These steps are a preview. Resolve blockers, "+
			"review warnings and recover missing evidence before rehearsing.")
	}
	steps = append(steps, "Use the same isolated copy you scanned. After any restore or change, "+
		"scan again and use the new report. Record row counts, checksums, key search results "+
		"and query plans in every database.")
	prep := "Confirm the source checksum setting before preparing a separate PostgreSQL 19 target."
	if len(r.Shared) == 3 {
		if flag := checksumOption(r.Shared[2]); flag != "" {
			prep = "Prepare a separate PostgreSQL 19 target with initdb " + flag + "."
		}
	}
	steps = append(steps, prep+" Match locale and encoding. Install compatible extensions. "+
		"Review the target configuration and plan replication separately.",
		"Stop both copies. Use the PostgreSQL 19 pg_upgrade --check with the two copies. "+
			"Stop on error. Even a successful check cannot prove restore.",
		"Run pg_upgrade --copy on those copies and time it. Keep the source unchanged. "+
			"Stop on error and retain the logs.",
		"Start the isolated target. Complete required rebuild scripts before reading affected "+
			"tables. Follow the remaining maintenance instructions.",
		"Compare row counts, checksums, plans and timings with the source. Verify searches and "+
			"partition routing on the upgraded copy and record the results. On a mismatch or "+
			"missing verification, keep traffic off, save the evidence and test fallback.")
	steps = append(steps, r.Local.RehearsalChecks...)
	return append(steps,
		"Test fallback before writes from applications. Stop the target, restart the "+
			"unchanged source and repeat the data checks. Investigate any mismatch before retrying.",
		"Only the owner switches traffic. First agree on a recovery plan for new writes. "+
			"The old source will not contain them.")
}
