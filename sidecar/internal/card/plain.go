package card

import "strings"

// plainText is the short text of an issue whose evidence cannot fill a card of
// the catalogue. Title and Effect may use {object}, {table} and {database}.
// An empty Title keeps the producer's own.
type plainText struct{ title, effect string }

// overlaps is the text of an index that only starts like a longer one.
const overlaps = "overlaps"

const (
	bigSpare     = "They take up space that new rows could use."
	writesStop   = "If it waits too long, your app cannot save anything."
	lostWork     = "If the server breaks, recent work can be lost."
	diskFills    = "Postgres keeps old data for it, and the disk fills up."
	slowDeletes  = "Deleting or changing linked rows may be slow."
	slowPages    = "Pages that use it may take longer to load."
	paysForBoth  = "Each new row goes into both, for no gain."
	outsideUsers = "Roles that are open to outsiders can use it."
)

var plainTexts = map[string]plainText{
	"agent_posture:AP-01": {"{object} has very strong rights",
		"If its password leaks, all data is at risk."},
	"agent_posture:AP-02": {"{object} owns parts of the database",
		"An owner can change or drop them."},
	"agent_posture:AP-03": {"Outside roles can reach all rows of {object}",
		"No rule limits which rows they can use."},
	"agent_posture:AP-04": {"A rule on {object} lets every row through",
		"It looks safe but stops nobody."},
	"agent_posture:AP-05": {"{object} runs with the rights of its owner",
		"Someone could trick it into running other code."},
	"agent_posture:AP-06": {"{object} skips the row rules of its tables",
		"People may see rows that the rules hide."},
	"agent_posture:AP-07": {"Everyone can create things in {object}",
		"Someone could add code there that others run by mistake."},
	"agent_posture:AP-08": {"{object} has no time limits",
		"One stuck session can hold up others for hours."},
	"agent_posture:AP-09": {"{object} opens a way out of the database", outsideUsers},
	"agent_posture:AP-10": {"{object} needs an update",
		"This version has known problems or is out of support."},
	"agent_posture:AP-11": {"Recovery or change logs may have gaps",
		"{object} is not set up on this server."},
	"agent_posture:AP-12": {"{object} only grows",
		"New rows come in and nothing removes old ones."},
	"agent_posture:AP-13": {"People and agents share the login {object}",
		"You cannot tell who made a change."},
	"agent_posture:AP-14": {"pg_sage has more rights than it needs",
		"If its password leaks, more data is at risk."},
	"agent_posture:AP-15": {"Every login has rights in {object}",
		"That includes logins you add later."},
	"agent_posture:AP-16": {"{object} looks like an agent that nobody manages",
		"pg_sage cannot limit or stop it."},
	"agent_posture:AP-17": {"An agent works as {object}",
		"It can change or drop all that this role owns."},

	"schema_lint:lint_serial_usage": {"{object} uses an old way to number rows",
		"It works, but copying the table needs extra care."},
	"schema_lint:lint_int_pk": {"{table} can run out of ID numbers",
		"Its ID column stops at about 2 billion."},
	"schema_lint:lint_no_primary_key": {"Rows in {table} have no ID of their own",
		"Two rows can be the same and hard to tell apart."},
	"schema_lint:lint_missing_fk_index": {"{table} has a link without an index", slowDeletes},
	"schema_lint:lint_fk_type_mismatch": {"Linked columns of {table} have different types",
		"Searches that join them may be slow."},
	"schema_lint:lint_timestamp_no_tz": {"{object} stores times without a time zone",
		"The same moment can read as two different times."},
	"schema_lint:lint_char_usage": {"{object} fills up short text with spaces",
		"Searches and lengths may not be what you expect."},
	"schema_lint:lint_wide_table": {"{table} has very many columns",
		"Each search may read more data than it needs."},
	"schema_lint:lint_low_cardinality_index": {"{object} may not help much",
		"Too many rows share the same few values."},
	"schema_lint:lint_overlapping_index": {"{object} repeats part of a longer index",
		"Each new row pays for both."},
	"schema_lint:lint_nullable_unique": {"{object} lets empty values through",
		"More than one row can have no value there."},
	"schema_lint:lint_jsonb_in_joins": {"Searches join {table} on JSON data",
		"They may be slow."},
	"schema_lint:lint_toast_heavy": {"{table} holds many large values",
		"Reading them takes extra disk work."},
	"schema_lint:lint_bloated_table": {"{table} holds many deleted rows", bigSpare},
	"schema_lint:lint_txid_age":      {"{object} needs a cleanup soon", writesStop},
	"schema_lint:lint_mxid_age":      {"{object} needs a cleanup soon", writesStop},
	"schema_lint:lint_sequence_overflow": {"{object} is running out of numbers",
		"At the limit, new rows may fail to save."},

	"duplicate_index":  {"{object} is a spare copy of another index", paysForBoth},
	overlaps:           {"{object} repeats part of a longer index", "Each new row pays for both."},
	"missing_fk_index": {"", slowDeletes},
	"unused_index":     {"{object} looks unused", "It slows down each new row."},
	"index_bloat": {"{object} is bigger than it has to be",
		"It wastes space and slows searches."},
	"invalid_index": {"{object} is broken",
		"Postgres cannot use it, but new rows may still pay for it."},
	"cleanup_switched_off": {"", "Deleted rows stay on disk, so the table grows and gets slower."},
	"autovacuum_tuning": {"{object} is not cleaned up often enough",
		"Deleted rows can pile up before cleanup starts."},
	"table_bloat":       {"{object} holds many deleted rows", bigSpare},
	"stale_statistics":  {"", "Postgres may choose slow ways to find rows."},
	"wraparound_freeze": {"{object} needs a cleanup soon", writesStop},
	"xid_wraparound":    {"{database} needs a cleanup soon", writesStop},
	"unsafe_writes": {"A power cut can destroy {database}",
		"Postgres does not wait until your data is safe on disk."},
	"torn_pages": {"A crash can leave half-written data",
		"Postgres may not be able to repair it."},
	"damaged_data": {"Postgres found damaged data", "Some rows may be wrong or lost."},

	"slow_query":       {"", slowPages},
	"query_regression": {"", slowPages},
	"seq_scan_heavy":   {"", "Searches on it read far more rows than they need."},
	"checkpoint_pressure": {"Saving data costs more work than it must",
		"Your app may be slower when it saves a lot."},
	"copy_gone": {"A copy of {database} is gone",
		"Nothing may take over if this server fails."},
	"inactive_slot":         {"A tool stopped reading from {database}", diskFills},
	"slow_replication_slot": {"A tool is slow to read from {database}", diskFills},
	"wal_archive_failing":   {"New data in {database} is not backed up", lostWork},
	"wal_archive_stale":     {"New data in {database} is not backed up", lostWork},
	"extension_drift": {"{object} has a newer version",
		"You do not have its latest fixes yet."},
	"sage_footprint":   {"pg_sage uses more space than planned", "It keeps its own history here."},
	"sage_self_cost":   {"pg_sage costs more work than planned", "It adds load to this database."},
	"sage_self_budget": {"pg_sage costs more work than planned", "It adds load to this database."},
}

// plainCopy fills the short text of category, or names the object. It never
// takes a name from SQL.
func plainCopy(out *Card, category string, detail map[string]any) {
	key := category
	if _, part := detail["subset_index"]; part && category == "duplicate_index" {
		key = overlaps // the two are not the same index
	}
	text, ok := plainTexts[key]
	if !ok {
		return
	}
	values := map[string]string{"database": out.Database, "object": withoutPublic(out.Object),
		"table": withoutPublic(tableOf(out.Object))}
	filled, err := Fill(Card{Title: text.title, Effect: text.effect}, values, nil)
	if err != nil {
		return
	}
	if text.title != "" {
		out.Title = filled.Title
	}
	out.Effect = filled.Effect
}

// tableOf is the table of a column ("public.orders.id") or of a key
// ("public.orders(customer_id)").
func tableOf(object string) string {
	table, _, _ := strings.Cut(object, "(")
	if parts := strings.Split(table, "."); len(parts) > 2 {
		return strings.Join(parts[:2], ".")
	}
	return table
}

// withoutPublic drops the schema nearly everybody uses, so that a title keeps
// the part that tells two objects apart.
func withoutPublic(object string) string {
	if name := strings.TrimPrefix(object, "public."); name != "" {
		return name
	}
	return object
}

// readableObject writes a column as people do: the identity of a schema rule
// is "public.orders/column=id".
func readableObject(object string) string {
	table, column, found := strings.Cut(object, "/column=")
	if !found || strings.ContainsAny(column, "/=") {
		return object
	}
	return table + "." + column
}

// named is the card for an issue without a plain text. It says where to look,
// so that no two issues read the same.
func named(out Card) Card {
	subject := withoutPublic(out.Object)
	if subject == "" {
		subject = out.Database
	}
	out.Title = "pg_sage found something on " + short("object", subject)
	out.Effect = "It has no plain words for this yet. The details show what it is."
	return out
}
