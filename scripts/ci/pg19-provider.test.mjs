import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";

const read = (file) => readFileSync(new URL("../../" + file, import.meta.url), "utf8");

// The local lab separately exercises the SQL on real majors 14 to 19.
// These document links, fixed field names and ordering use no service or shared state.
test("PG19 provider check is discoverable from installation and managed services", () => {
  for (const file of ["installation", "managed-clouds"]) {
    assert.match(read("docs/" + file + ".md"), /\]\(postgres-19-providers\.md\)/);
  }
  const doc = read("docs/postgres-19-providers.md");
  const nav = read("mkdocs.yml");
  assert.match(nav, /^ +- .+: postgres-19-providers\.md$/m);
  assert.ok(doc.includes("[read-only inventory][sql]"));
  const site = "https://github.com/jasonmassie01/pg_sage/blob/3970954cf8d/";
  assert.ok(doc.split(/\r?\n/).includes("[sql]: " + site + "scripts/check-postgres19.sql"));
  assert.match(doc, /not tested/i);
  assert.match(doc, /14[^\n]+community support/i);
  for (const name of [
    "RDS", "Aurora", "Cloud SQL", "AlloyDB", "Azure", "Lakebase", "Neon", "Supabase",
    "CloudNativePG",
  ]) {
    assert.ok(doc.includes(name), "missing " + name);
  }
  const sources = doc.match(/https:\/\/[^\s)]+/g).filter(link => !link.startsWith(site));
  assert.ok(new Set(sources).size >= 9);
});

test("read-only rehearsal checks the current major before using the PG19 catalogs", () => {
  const sql = read("scripts/check-postgres19.sql");
  assert.match(sql, /\\set ON_ERROR_STOP on/);
  assert.match(sql, /BEGIN READ ONLY;/);
  assert.match(sql, /SET LOCAL statement_timeout/);
  const gate = sql.indexOf("requires PostgreSQL 19");
  assert.ok(gate > sql.indexOf("server_version_num") && gate >= 0);
  for (const key of [
    "pg_stat_progress_repack", "max_repack_replication_slots", "effective_wal_level",
    "pg_plan_advice", "pg_stash_advice", "pg_is_in_recovery", "default_transaction_read_only",
  ]) {
    assert.ok(sql.indexOf(key) > gate, "missing or unguarded " + key);
  }
  assert.match(sql.trimEnd(), /ROLLBACK;$/);
});

test("the inventory explains rebuild limits and the lifetime of its settings", () => {
  const guide = read("docs/postgres-19-providers.md").replace(/\s+/g, " ");
  assert.match(guide, /REPACK \(CONCURRENTLY\)/);
  assert.match(guide, /ACCESS EXCLUSIVE/);
  assert.match(guide, /older snapshot.*empty/i);
  assert.match(guide, /SET LOCAL.*transaction/);
  assert.match(guide, /error.*disconnect|disconnect.*error/i);
  assert.doesNotMatch(guide, /No command loads a module, alters settings/);
  assert.match(read("docs/installation.md"), /inventory on a disposable copy/);
});
