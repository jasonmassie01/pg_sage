package schema

// PostgreSQL supplies the initial default to existing rows. Changing the
// default affects future keys only, even on a repeated migration.
const ddlMCPToolsets = `
ALTER TABLE sage.mcp_tokens ADD COLUMN IF NOT EXISTS toolsets text[]
 NOT NULL DEFAULT '{core,dba,incidents,ask}';
ALTER TABLE sage.mcp_tokens ALTER COLUMN toolsets SET DEFAULT '{core}';`
