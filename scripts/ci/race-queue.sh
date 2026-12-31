#!/usr/bin/env bash
# Give the long PG19 command suite an uncontended server. Both invocations
# write to the same stream in sequence, with one package result per inventory row.
set -euo pipefail

invalid() {
    echo 'invalid race package inventory' >&2
    exit 2
}

cli=github.com/pg-sage/sidecar/cmd/pg_sage_sidecar
declare -A seen=()
rest=()
while read -r pkg internal external extra || [[ -n $pkg ]]; do
    [[ $pkg =~ ^[[:alnum:]_][[:alnum:]_./-]*$ && $pkg != *...* ]] || invalid
    [[ $internal =~ ^[0-9]+$ && $external =~ ^[0-9]+$ && -z $extra ]] || invalid
    [[ -z ${seen[$pkg]+yes} ]] || invalid
    seen[$pkg]=1
    if [[ $pkg != "$cli" ]]; then
        rest+=("$pkg")
    fi
done
[[ -n ${seen[$cli]+yes} && ${#rest[@]} -gt 0 ]] || invalid

race() {
    go test "$@" -race -cover -tags=integration -count=1 -timeout 2400s -p 3 -parallel 6 -json
}

first=0
second=0
race "$cli" || first=$?
race "${rest[@]}" || second=$?
# Status 1 permits the normal test retry. Never let it hide a harder failure.
exit "$(( first > second ? first : second ))"
