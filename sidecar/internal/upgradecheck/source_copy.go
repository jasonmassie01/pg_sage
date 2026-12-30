package upgradecheck

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"
)

// Keep evidence bounded even if a whole source is unsuitable for this survey.
const maxCopyDatabases = 256

// CopyOptions selects one stable offline source, never a live fleet member.
type CopyOptions struct {
	Socket      string
	Port        int
	Database    string
	SourceMajor int
	StableCopy  bool
}

func (o CopyOptions) Validate() error {
	switch {
	case !o.StableCopy:
		return errors.New("confirm an isolated, unchanged source with --stable-copy")
	case o.SourceMajor < 14 || o.SourceMajor > 18:
		return errors.New("specify --source-major from 14 through 18")
	case !path.IsAbs(o.Socket) || strings.ContainsAny(o.Socket, ",\x00") ||
		!utf8.ValidString(o.Socket) || path.Clean(o.Socket) != o.Socket:
		return errors.New("use one absolute Unix socket directory for --socket")
	case o.Port < 1 || o.Port > 65535:
		return errors.New("specify the copy's port number from 1 through 65535")
	case o.Database == "" || strings.ContainsRune(o.Database, 0) || !utf8.ValidString(o.Database):
		return errors.New("name an accessible database on this copy with --database")
	}
	return nil
}

type copyServer struct {
	System  string
	Version int
	Started int64
}

type copyDB struct {
	OID               uint32
	Name              string
	Allowed, Template bool
}

type copySnapshot struct {
	ID      copyServer
	DB      copyDB
	Members []copyDB
	Checks  []Check
	Shared  []Check
	Text    *Check
}

type copyRequest struct {
	DB        copyDB
	Expected  copyServer
	Inventory bool
	Runbook   bool
}

type readSnapshot func(context.Context, copyRequest) (copySnapshot, error)

// CopyDatabase includes unvisited members, even when the job was interrupted.
type CopyDatabase struct {
	Name          string  `json:"name"`
	OID           uint32  `json:"oid"`
	BlocksUpgrade bool    `json:"blocks_upgrade,omitempty"`
	Gap           string  `json:"gap,omitempty"`
	Checks        []Check `json:"checks"`
}

// CopyReport covers only four database-local checks. A blocker remains a
// blocker when another part of the survey could not be completed.
type CopyReport struct {
	SourceMajor      int            `json:"source_major"`
	TargetMajor      int            `json:"target_major"`
	System           string         `json:"system_identifier,omitempty"`
	Version          int            `json:"source_version_num,omitempty"`
	CheckedAt        time.Time      `json:"checked_at"`
	Status           Status         `json:"status"`
	Complete         bool           `json:"complete"`
	Required         int            `json:"required"`
	Blockers         int            `json:"blockers"`
	Problem          string         `json:"problem,omitempty"`
	Databases        []CopyDatabase `json:"databases"`
	ClosingConflicts []CopyDatabase `json:"closing_conflicts,omitempty"`
	RehearsalChecks  []string       `json:"rehearsal_checks,omitempty"`
}

// Shared findings belong to the verified opening database. Traversal also
// requires a complete, valid inventory that contains that same database.
func (s copySnapshot) validIdentity(o CopyOptions) bool {
	return s.ID.System != "" && s.ID.Started > 0 && s.ID.Version/10000 == o.SourceMajor &&
		s.DB.Name == o.Database && s.DB.OID != 0 && s.DB.Allowed
}

func (s copySnapshot) valid(o CopyOptions) bool {
	if !s.validIdentity(o) || len(s.Members) == 0 || len(s.Members) > maxCopyDatabases {
		return false
	}
	var last uint32
	seen := map[string]bool{}
	for _, d := range s.Members {
		if d.OID <= last || d.Name == "" || seen[d.Name] || !utf8.ValidString(d.Name) {
			return false
		}
		seen[d.Name] = true
		last = d.OID
	}
	return slices.Contains(s.Members, s.DB)
}

func surveyCopy(ctx context.Context, o CopyOptions, read readSnapshot) CopyReport {
	r := CopyReport{SourceMajor: o.SourceMajor, TargetMajor: 19, CheckedAt: time.Now().UTC(),
		Status: Unknown, Databases: []CopyDatabase{}}
	if err := o.Validate(); err != nil {
		r.Problem = err.Error()
		return r
	}
	if ctx == nil || ctx.Err() != nil || read == nil {
		r.Problem = copyInterrupted
		return r
	}
	start := copyRequest{DB: copyDB{Name: o.Database}, Inventory: true}
	s, err := read(ctx, start)
	if !s.valid(o) {
		r.Problem = "Cannot verify the source copy, version or inventory. Check the local socket " +
			"and use a stable copy with at most 256 databases."
		if stoppedCopy(ctx, err) {
			r.Problem = copyInterrupted
		}
		return r
	}
	r.System, r.Version, r.Required = s.ID.System, s.ID.Version, len(s.Members)
	r.RehearsalChecks = rehearsalChecks19()
	for _, db := range s.Members {
		r.include(db)
	}
	switch {
	case stoppedCopy(ctx, err):
		r.Problem = copyInterrupted
	case err != nil:
		r.Problem = "Could not finish the opening inventory. Check the copy and repeat the scan."
	default:
		r.sweep(ctx, s, read)
	}
	for i := range r.Databases {
		r.Databases[i].describeGap()
	}
	return r
}

// A restore conflict does not prevent local reads. Only attempt those for
// normally open members, never for template0.
func (d copyDB) connectionConflict() bool {
	return (d.Name == "template0") == d.Allowed
}

func (d CopyDatabase) reservedOID() bool {
	return d.OID == 5 && d.Name != "postgres"
}

// Both inventories can establish a blocker even if other reads failed.
func (d copyDB) member() CopyDatabase {
	m := CopyDatabase{Name: d.Name, OID: d.OID, Checks: []Check{}}
	m.BlocksUpgrade = d.connectionConflict() || m.reservedOID()
	return m
}

func (r *CopyReport) include(d copyDB) {
	member := d.member()
	if member.BlocksUpgrade {
		r.Status = Block
	}
	switch {
	case d.connectionConflict():
		member.Gap = "Blocks pg_upgrade. " + databaseState19Action
	case !d.Allowed:
		member.Gap = "Unexpected closed template0. Review this database separately on the copy."
	default:
		member.Gap = "Stopped before this database. Repeat the scan."
	}
	r.Databases = append(r.Databases, member)
}

func (r *CopyReport) sweep(ctx context.Context, s copySnapshot, read readSnapshot) {
	for i, d := range s.Members {
		if ctx.Err() != nil {
			r.Problem = copyInterrupted
			return
		}
		if !d.Allowed || d.connectionConflict() {
			continue
		}
		req := copyRequest{DB: d, Expected: s.ID}
		got, err := read(ctx, req)
		if !r.collect(ctx, i, req, got, err) {
			return
		}
	}
	if ctx.Err() != nil {
		r.Problem = copyInterrupted
		return
	}
	end, err := read(ctx, copyRequest{DB: s.DB, Expected: s.ID, Inventory: true})
	if s.ID == end.ID && s.DB == end.DB && len(end.Members) > 0 &&
		!slices.Equal(s.Members, end.Members) {
		r.changed(s.Members, end.Members)
		if err != nil || ctx.Err() != nil {
			r.Problem += " The closing read was interrupted."
		}
		return
	}
	if stoppedCopy(ctx, err) {
		r.Problem = copyInterrupted
		return
	}
	if err != nil || s.ID != end.ID || s.DB != end.DB || len(end.Members) == 0 {
		r.Problem = copyDrift
		return
	}
	r.Complete = !slices.ContainsFunc(r.Databases, func(d CopyDatabase) bool { return d.Gap != "" })
	if r.Complete && r.Status != Block {
		r.Status = Pass
	}
}

// Keep newly observed refusals separate from the opening results. The last
// row may be the overflow sentinel. Never infer removals past that boundary.
func (r *CopyReport) changed(before, after []copyDB) {
	suffix := ""
	if len(after) > maxCopyDatabases {
		last := after[len(after)-1].OID
		for len(before) > 0 && before[len(before)-1].OID > last {
			before = before[:len(before)-1]
		}
		suffix = " The copy now exceeds 256 databases. Later entries were not checked."
	}
	r.Problem = copyChanges(before, after) + suffix
	for _, d := range after {
		member := d.member()
		if !member.BlocksUpgrade || slices.Contains(before, d) {
			continue
		}
		r.Status = Block
		member.Gap = "The closing inventory shows a pg_upgrade blocker."
		if member.reservedOID() {
			member.Gap += " " + databaseOID19Action(member.Name)
		}
		if d.connectionConflict() {
			member.Gap += " " + databaseState19Action
		}
		r.ClosingConflicts = append(r.ClosingConflicts, member)
	}
}

const copyInterrupted = "Scan interrupted. Check the copy and repeat the full scan."
const copyDrift = "Could not confirm the same server and databases. Repeat on an unchanged copy."

// The inventory is in OID order. Keep the earlier evidence, but name every
// member that joined, left or changed before the closing read.
func copyChanges(before, after []copyDB) string {
	var changes []string
	for len(before) > 0 || len(after) > 0 {
		switch {
		case len(after) == 0 || len(before) > 0 && before[0].OID < after[0].OID:
			changes = append(changes, fmt.Sprintf("removed %q (OID %d)", before[0].Name, before[0].OID))
			before = before[1:]
		case len(before) == 0 || after[0].OID < before[0].OID:
			changes = append(changes, fmt.Sprintf("unread %q (OID %d)", after[0].Name, after[0].OID))
			after = after[1:]
		default:
			if before[0] != after[0] {
				old, next := before[0], after[0]
				msg := fmt.Sprintf("changed %q (OID %d)", old.Name, old.OID)
				if old.Name != next.Name {
					msg += fmt.Sprintf(" to %q", next.Name)
				}
				changes = append(changes, msg)
			}
			before, after = before[1:], after[1:]
		}
	}
	return "Database inventory changed (" + strings.Join(changes, ", ") +
		"). Repeat on an unchanged copy."
}

func stoppedCopy(ctx context.Context, err error) bool {
	var pg *pgconn.PgError
	return ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, context.Canceled) || errors.As(err, &pg) && pg.Code == "57014"
}

func (r *CopyReport) collect(ctx context.Context, i int, req copyRequest,
	s copySnapshot, err error) bool {
	d := &r.Databases[i]
	d.Gap = "Could not inspect this database. Check it on the same copy and repeat."
	if s.ID != req.Expected || s.DB != req.DB {
		if stoppedCopy(ctx, err) {
			r.Problem = copyInterrupted
			return false
		}
		if err == nil || s.ID != (copyServer{}) {
			r.Problem = copyDrift
			return false
		}
		return true
	}
	for _, c := range s.Checks {
		if c.Status == Block {
			r.Status = Block
			if c.Total > 0 {
				r.Blockers += c.Total
			}
		}
	}
	if len(s.Checks) > 0 {
		d.Checks = s.Checks
	}
	if stoppedCopy(ctx, err) {
		r.Problem = copyInterrupted
		return false
	}
	if n := len(copyProbes()); err == nil && len(d.Checks) == n && d.CompletedChecks() == n {
		d.Gap = ""
	}
	return true
}

// CompletedChecks counts individual observations, even in an interrupted survey.
func (d CopyDatabase) CompletedChecks() int {
	n := 0
	for i, p := range copyProbes() {
		if i < len(d.Checks) && p.complete(d.Checks[i]) {
			n++
		}
	}
	return n
}

func (p copyProbe) complete(c Check) bool {
	if c.ID != p.id || c.Incomplete || c.SQLState != "" || c.Total < len(c.Rows) {
		return false
	}
	if len(c.Totals) > 0 && (len(c.Totals) != 1 || p.risk.kind == "" ||
		c.Total <= 0 || c.Totals[p.risk.kind] != c.Total) {
		return false
	}
	return c.Status == Pass && c.Total == 0 || c.Status == Block && c.Total > 0
}

// Report exactly which checks still need evidence. A cleanup failure after
// four valid reads keeps the overall gap without saying any probe was lost.
func (d *CopyDatabase) describeGap() {
	if d.Gap == "" {
		return
	}
	var missing []string
	for i, p := range copyProbes() {
		if i < len(d.Checks) && p.complete(d.Checks[i]) {
			continue
		}
		missing = append(missing, p.id)
	}
	if len(missing) > 0 {
		d.Gap += " Missing checks (" + strings.Join(missing, ", ") + ")."
	}
}

// Summary always leaves the copy and upgrade under operator control.
func (r CopyReport) Summary() string {
	if r.TargetMajor == 19 {
		for _, members := range [][]CopyDatabase{r.ClosingConflicts, r.Databases} {
			for _, d := range members {
				if !d.BlocksUpgrade || !d.reservedOID() {
					continue
				}
				action := databaseOID19Action(d.Name)
				if r.Blockers > 0 {
					return action + " " + r.scanSummary()
				}
				if !r.Complete {
					action += " Scan incomplete."
				}
				return action
			}
		}
	}
	return r.scanSummary()
}

func (r CopyReport) scanSummary() string {
	if r.Blockers > 0 {
		state := ""
		if !r.Complete {
			state = " (scan incomplete)"
		}
		for _, d := range r.Databases {
			for _, c := range d.Checks {
				if c.Status != Block || len(c.Rows) == 0 {
					continue
				}
				step := firstCopyAction(c.ID, c.Rows[0], d.Name)
				if r.Blockers == 1 {
					return step + " before pg_upgrade" + state + "."
				}
				more := fmt.Sprintf("%d local findings", r.Blockers)
				if !r.Complete {
					more += ", scan incomplete"
				}
				return fmt.Sprintf("%s before pg_upgrade (%s).", step, more)
			}
		}
		return fmt.Sprintf("Review local blockers (%d)%s before pg_upgrade.", r.Blockers, state)
	}
	if len(r.ClosingConflicts) > 0 {
		return fmt.Sprintf("Review %q on the copy because its new state blocks pg_upgrade "+
			"(scan incomplete).", r.ClosingConflicts[0].Name)
	}
	for _, d := range r.Databases {
		if d.BlocksUpgrade {
			return fmt.Sprintf("Check database %q on the copy before pg_upgrade, "+
				"which will stop in this state (scan incomplete).", d.Name)
		}
	}
	if r.Problem != "" {
		return r.Problem
	}
	if !r.Complete || r.Status != Pass {
		return "Scan incomplete. Check each missing database and repeat before pg_upgrade."
	}
	return fmt.Sprintf("Four local checks found no blockers in %d databases, "+
		"so continue with the cluster checks and a pg_upgrade rehearsal.", r.Required)
}

// Keep SQL names on a single line even if a quoted identifier contains a newline.
func firstCopyAction(id string, row Row, database string) string {
	obj := row["object"]
	switch id {
	case "database_defaults":
		return fmt.Sprintf("Review the %q default for database %q", row["name"], database)
	case "routine_settings":
		return fmt.Sprintf("Review %q on routine %q in %q", row["name"], obj, database)
	case "casts":
		return fmt.Sprintf("Resolve the conflicting %q cast in %q", obj, database)
	case "network_keys":
		return fmt.Sprintf("Review %q in %q for a rebuild with native inet_ops", obj, database)
	default:
		return fmt.Sprintf("Review %q in %q", obj, database)
	}
}
