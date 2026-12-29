#!/usr/bin/env bash
# Tiny generated transcripts. Do not invoke a server or reuse any real upgrade files.
set -euo pipefail
source "$(dirname "$0")/restore.sh"
export LC_ALL=C

dir=${1:?new transcript directory}
mkdir "$dir"
dst=/var/lib/postgresql/astra/target
setting=escape_string_warning
sub=20261229T150000.100/log
ref="$dst/pg_upgrade_output.d/$sub/pg_upgrade_dump_16384.log"
folder="$dir/logs/$sub"
mkdir -p "$folder"
log="$folder/pg_upgrade_dump_16384.log"
other="$folder/pg_upgrade_server.log"
stage='Restoring database schemas in the new cluster'
reason='ERROR: unrecognized configuration parameter "escape_string_warning"'
query="ALTER DATABASE \"astra_notes\" SET \"escape_string_warning\" TO 'on';"
header='pg_restore: error: could not execute query:'
notice="Consult the last few lines of \"$ref\" for"
full="$reason Command was: $query"
errors=0

good() {
    printf '%s\n' "$stage" '*failure*' "$notice" 'Failure, exiting' > "$dir/run.log"
    printf '%s\n' "$header $reason" "Command was: $query" > "$log"
}

expect() {
    local sample="$1" want="$2" actual
    actual=$(diagnostic "$dir")
    if [[ $actual != "$want" ]]; then
        echo "CHECK transcript $sample FAIL got [$actual] expected [$want]"
        errors=$((errors + 1))
    else
        echo "CHECK transcript $sample PASS"
    fi
}

good
expect complete "$full"
printf '%s\n' "$header $reason" "Command was: $query" > "$other"
printf '%s\n' "$header ERROR: unrelated" 'Command was: SELECT 1;' > "$log"
expect other_file 'ERROR: unrelated Command was: SELECT 1;'
printf '%s\n' "$header $reason" "Command was: $query" >> "$log"
expect earlier_error 'ERROR: unrelated Command was: SELECT 1;'
good
printf '%s\n' "$notice" >> "$dir/run.log"
expect ambiguous_reference ''
good
printf '%s\n' 'Restoring global objects' '*failure*' "$notice" > "$dir/run.log"
expect wrong_stage ''
good
printf '%s\n' "$stage" '*failure*' > "$dir/run.log"
expect missing_reference ''
good
printf '%s\n' "$header $reason" "Command was: SELECT" > "$log"
expect truncated ''
good
printf '%s\n' "$header $reason" 'Command was: CREATE FUNCTION "public"."measure"()' \
    '  RETURNS integer' '  LANGUAGE "sql"' '   AS $$ SELECT 137 $$;' > "$log"
fn='CREATE FUNCTION "public"."measure"() RETURNS integer LANGUAGE "sql" AS $$ SELECT 137 $$;'
expect multiline "$reason Command was: $fn"
good
printf '%s\n' "$header ERROR: first error" "$header $reason" "Command was: $query" > "$log"
expect detached_command ''
good
printf '%s\n' 'ERROR: unrelated' "STATEMENT: $query" > "$log"
expect not_a_restore ''
if ((errors)); then exit 1; fi
