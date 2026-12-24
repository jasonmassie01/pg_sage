package agenttools

// RequiredExtensions names, per coding-agent tool (by its MCP name), the
// extension without which the tool cannot work at all on a database. MCP
// does not list such a tool for a database known to lack the extension.
// top_queries reads only pg_stat_statements. whatif_index still explains why
// a preview could not run and checks for an existing identical index.
var RequiredExtensions = map[string]string{
	"top_queries": "pg_stat_statements",
}
