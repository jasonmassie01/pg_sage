# Called from the existing full-surface fixture after it creates the three target databases.
schema_trial() {
  local name mode statement rc version sql_file file
  psql_in -d e2e_target1 -f - <"$g7/controls.sql"
  version=$(psql_in -d e2e_target1 -c "SHOW server_version_num")
  [[ $version =~ ^$G7_MAJOR[0-9]{4}$ ]]
  fingerprint >"$out/before.txt"
  for name in retained corrected absent; do
    statement="ALTER TABLE public.g7_$name VALIDATE CONSTRAINT nn"
    sql_file="$workdir/$name.sql"
    printf '%s\n' "$statement" >"$sql_file"
    for mode in connected static; do
      file="$out/$mode-$name.json"
      rc=0
      if [[ $mode == static ]]; then
        "$workdir/pg_sage_sidecar" lint-migration --static --pg-version "$G7_MAJOR" \
          --format json --file "$sql_file" >"$file" 2>"$workdir/lint.err" || rc=$?
      else
        SAGE_LINT_DATABASE_URL=$(pg_dsn e2e_target1) \
          "$workdir/pg_sage_sidecar" lint-migration --file "$sql_file" --format json \
          >"$file" 2>"$workdir/lint.err" || rc=$?
      fi
      echo "SCHEMA_CLI $name $mode $rc"
      ((rc <= 2))
      jq -e --arg mode "$mode" --argjson ver "$G7_MAJOR" '
        .static==($mode=="static") and ((.pg_version/10000|floor)==$ver)' "$file" >/dev/null
      jq -e --argjson rc "$rc" '
        (.statements | length)==1 and .statements[0].verdict==.verdict and
        ({"safe":0,"review":1,"risky":2}[.verdict]==$rc)' "$file" >/dev/null
      printf '%s %s %s\n' "$mode" "$name" "$rc" >>"$out/exits.txt"
    done
  done
  fingerprint >"$out/after-cli.txt"
  cmp "$out/before.txt" "$out/after-cli.txt"
}

fingerprint() {
  local name result
  for name in retained corrected absent; do
    result=$(psql_in -d e2e_target1 -v name="g7_$name" <<'SQL'
SELECT :'name', count(*), md5(string_agg(row_to_json(t)::text, ',' ORDER BY id)),
       (SELECT coalesce(string_agg(concat_ws('/', oid, conname, contype, convalidated),
                                   ',' ORDER BY oid), '-')
        FROM pg_catalog.pg_constraint
        WHERE conrelid = to_regclass('public.' || :'name'))
FROM public.:"name" t;
SQL
    )
    [[ $result == "g7_$name|2|"* ]]
    echo "$result"
  done
}

verify_server() {
  local name expected result
  fingerprint >"$out/after-page.txt"
  cmp "$out/before.txt" "$out/after-page.txt"
  for name in retained corrected absent; do
    case "$name" in
      retained) expected=23502 ;;
      corrected) expected=00000 ;;
      absent) expected=42704 ;;
    esac
    result=$(psql_in -d e2e_target1 -v name="g7_$name" <<'SQL'
BEGIN;
\set ON_ERROR_STOP off
ALTER TABLE public.:"name" VALIDATE CONSTRAINT nn;
\echo :SQLSTATE
\set ON_ERROR_STOP on
ROLLBACK;
SQL
    )
    echo "$name $result" | tee -a "$out/truth.txt"
    [[ $result == "$expected" ]]
  done
  fingerprint >"$out/after-native.txt"
  cmp "$out/before.txt" "$out/after-native.txt"
}
