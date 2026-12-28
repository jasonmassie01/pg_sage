package pgconf

const durationNote = " In milliseconds, -1 disables duration logging and 0 logs every run."

// AdviceOnlyDocs documents settings the advisor reads and explains but
// never proposes as SQL (market-15). They are kept apart from Docs, which
// is the advisor's executable list: AdvisorGUC and ExecutableGUC stay false
// for every name here, so documenting them adds no write path.
var AdviceOnlyDocs = map[string]GUCDoc{
	"io_method": {
		Description: "How PostgreSQL issues reads: synchronously or asynchronously.",
		Guidance: "Keep the default (worker) unless measurements favour io_uring; " +
			"sync switches asynchronous I/O off.",
		VersionNotes: []VersionNote{
			{MinMajor: 18, MaxMajor: 18, Text: "PostgreSQL 18 uses io_workers in worker mode."},
			{MinMajor: 19, MaxMajor: 19, Text: "PostgreSQL 19 scales the worker pool " +
				"between io_min_workers and io_max_workers."},
			{MinMajor: 18, Text: "Changing io_method needs a restart. The default is worker. " +
				"sync disables asynchronous I/O. io_uring requires Linux with liburing."},
		},
	},
	"io_workers": {
		Description: "Number of I/O worker processes that perform asynchronous reads.",
		Guidance:    "Raise it when the I/O workers are saturated on a read-heavy load.",
		Unit:        "count", SafeMin: 1, SafeMax: 32,
		VersionNotes: []VersionNote{{MinMajor: 18, MaxMajor: 18,
			Text: "Only io_method = worker uses this setting. The default is 3. " +
				"A reload applies a change."}},
	},
	"io_min_workers": {
		Description: "Minimum size of the asynchronous I/O worker pool.",
		Guidance:    "Keep the minimum at or below io_max_workers.",
		Unit:        "count", SafeMin: 1, SafeMax: 32,
		VersionNotes: []VersionNote{{MinMajor: 19, MaxMajor: 19,
			Text: "Only io_method = worker uses this minimum. The default is 2. " +
				"A reload applies a change."}},
	},
	"io_max_workers": {
		Description: "Maximum size of the asynchronous I/O worker pool.",
		Guidance:    "Check the minimum and measure storage load before raising the cap.",
		Unit:        "count", SafeMin: 1, SafeMax: 32,
		VersionNotes: []VersionNote{{MinMajor: 19, MaxMajor: 19,
			Text: "Only io_method = worker uses this maximum. The default is 8. " +
				"A reload applies a change."}},
	},
	"log_autovacuum_min_duration": {
		Description: "Server duration threshold for logging automatic vacuum.",
		Guidance:    "Check per-table overrides before interpreting missing log entries.",
		Unit:        "ms", BaseUnit: "ms", SafeMin: -1, SafeMax: 2147483647,
		VersionNotes: []VersionNote{
			{MinMajor: 14, MaxMajor: 18,
				Text: "One threshold covers automatic vacuum and analyze." + durationNote},
			{MinMajor: 19, MaxMajor: 19, Text: "Vacuum only. Automatic analyze uses " +
				"log_autoanalyze_min_duration." + durationNote},
		},
	},
	"log_autoanalyze_min_duration": {
		Description: "Server duration threshold for logging automatic analyze.",
		Guidance:    "Check per-table overrides before interpreting missing log entries.",
		Unit:        "ms", BaseUnit: "ms", SafeMin: -1, SafeMax: 2147483647,
		VersionNotes: []VersionNote{{MinMajor: 19, MaxMajor: 19,
			Text: "Automatic analyze has its own threshold." + durationNote}},
	},
	"io_combine_limit": {
		Description: "Largest read that combines adjacent blocks into one I/O.",
		Guidance:    "The default suits most storage; a larger value helps sequential reads.",
		Unit:        "bytes", BaseUnit: "8kB",
		VersionNotes: []VersionNote{
			{MinMajor: 17, Text: "Added in PostgreSQL 17; the default is 128kB."},
			{MinMajor: 18, Text: "PostgreSQL 18 caps it at io_max_combine_limit, " +
				"which needs a restart to change."},
		},
	},
	"maintenance_io_concurrency": {
		Description: "Concurrent I/O operations maintenance work (VACUUM, ANALYZE, " +
			"index builds) may issue.",
		Guidance: "Like effective_io_concurrency: higher for SSD and NVMe storage.",
		Unit:     "count", SafeMin: 0, SafeMax: 1000,
		VersionNotes: []VersionNote{{MinMajor: 18, Text: "PostgreSQL 18 raised the " +
			"default to 16 (from 10); a value of 10 or less set by a configuration file " +
			"is likely carried over from an older server and limits maintenance " +
			"read-ahead."}},
	},
}
