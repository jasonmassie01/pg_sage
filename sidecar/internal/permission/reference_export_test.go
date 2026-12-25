package permission

import "strings"

// Reference-only comparisons against the former migration proposal.
// The shipped migration never retains unattended grants on an Ask row.
// The runtime preserves the original maintenance window, including "never".
// Settings is the new row in sage.permission. Kept holds the kinds that stay
// at "act" after an upgrade; they count only while the control says "ask".
type Settings struct {
	Level Permission
	Kept  map[Kind]Permission
}

// For is the permission that counts for one kind. "Watch only" and a level that
// cannot be read always win.
func (s Settings) For(k Kind) Permission {
	if kept, ok := s.Kept[k]; ok && s.Level == AskMe {
		return kept
	}
	return s.Level
}

// Set moves the control. From then on it speaks for every kind.
func (s Settings) Set(level Permission) Settings { return Settings{Level: level} }

// QuietHours is the old maintenance window as the new quiet hours, "" for any
// time. Without it a kept kind would run by day, which 2.7.0 did not do.
func (old Legacy) QuietHours() string {
	window := strings.TrimSpace(old.MaintenanceWindow)
	if old.windowClosed() || strings.EqualFold(window, "always") {
		return ""
	}
	return window
}

// Reasons lists every reason that has words.
func Reasons() []Reason {
	out := make([]Reason, 0, len(dictionary))
	for r := range dictionary {
		out = append(out, r)
	}
	return out
}

// The release requires the parser. The fallback specification is
// compared in tests only and cannot grant real execution authority.

// Statement is what a build without the SQL parser still knows about a
// statement: where it came from and what pg_sage put into it. A fact that nobody
// has shown stays false, and false refuses. Release builds carry the parser and
// do not need this.
type Statement struct {
	ActionType   string
	Rendered     bool // byte for byte what pg_sage's own code writes
	OneTable     bool // names exactly one table
	NotUnique    bool // the index is not UNIQUE
	PlainColumns bool // the index has plain column names only
	KnownMethod  bool // btree, hash, gin, gist, spgist or brin
	NoPredicate  bool // the index has no WHERE
	NoExpression bool // the index has no expression, which could call a function
	Fixed        bool // the text is a constant; sessions and times are parameters
}

// ValidWithoutParser is Input.Validated in a build without the parser. It
// accepts VACUUM and ANALYZE of one table; a plain index with the undo that
// belongs to it, because pg_sage could else build an index and not take it back;
// and pg_sage's own fixed statement that ends or cancels a session, because a
// blocked app cannot wait for another build. Everything else is refused.
func ValidWithoutParser(s Statement) bool {
	if !s.Rendered {
		return false
	}
	switch s.ActionType {
	case "vacuum_table", "analyze_table":
		return s.OneTable
	case "terminate_backend", "cancel_backend":
		return s.Fixed
	case "create_index_concurrently", "revert_created_index", "restore_dropped_index":
		return s.NotUnique && s.PlainColumns && s.KnownMethod && s.NoPredicate && s.NoExpression
	}
	return false
}
