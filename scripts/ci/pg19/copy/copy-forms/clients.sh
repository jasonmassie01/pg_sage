# Use a new, guarded client on every call. The payload is never read as a script.
client() {
    clean timeout --kill-after=2 8 "$new/psql" -XwqAt \
        -h "$socket" -p "$port" -d postgres -U postgres \
        -v ON_ERROR_STOP=1 -v VERBOSITY=terse -v SHOW_CONTEXT=never \
        -v expected_id="$system_id" -v major="$pg" -v port="$port" \
        -v socket="$socket" -v data="$data" -f "$base/guard.sql" "$@"
}

seed() {
    local value sid version
    value=$(client \
        -c 'CREATE TABLE public.items(id integer PRIMARY KEY, a integer, b integer);' \
        -c 'INSERT INTO public.items VALUES (0,7,8);' \
        -c "SELECT ctl.system_identifier, current_setting('server_version_num'), i.xmin, i.ctid
            FROM pg_catalog.pg_control_system() ctl CROSS JOIN public.items i
            WHERE i.id = 0;" </dev/null) || fail 'initialization or cluster read failed'
    IFS='|' read -r sid version original location <<<"$value"
    [[ $value == "$sid|$version|$original|$location" ]] || fail 'unexpected seed result'
    echo "FORM server PG$pg $value"
    check_server "$sid" "$version"
}

notice_code() {
    local reason='due to data type incompatibility' action
    local where=' at line ([0-9]+) for column "([a-z])": "([a-z]+)"$'
    local detail="^(skipping row|setting to null) $reason$where"
    local skip="^([0-9]+) rows were skipped $reason$"
    local change="^in ([0-9]+) rows, columns were set to null $reason$"
    if [[ $1 =~ $detail ]]; then
        action=s
        if [[ ${BASH_REMATCH[1]} == 'setting to null' ]]; then action=n; fi
        code="$action${BASH_REMATCH[2]}:${BASH_REMATCH[3]}:${BASH_REMATCH[4]}"
    elif [[ $1 =~ $skip ]]; then
        code="S${BASH_REMATCH[1]}"
    elif [[ $1 =~ $change ]]; then
        code="N${BASH_REMATCH[1]}"
    else
        fail "unknown notice $1"
    fi
}

parse_reply() {
    local line code state= n= notices= errors=0
    while IFS= read -r line; do
        if [[ $line =~ ^@[[:space:]]([0-9A-Z]{5})[[:space:]]([0-9]+)$ ]]; then
            [[ -z $state ]] || fail 'duplicate COPY result'
            state=${BASH_REMATCH[1]}
            n=${BASH_REMATCH[2]}
        elif [[ $line =~ ^NOTICE:[[:space:]]+(.+)$ ]]; then
            notice_code "${BASH_REMATCH[1]}"
            notices+="${notices:+,}$code"
        elif [[ $line == 'ERROR: '* ]]; then
            ((++errors))
        else
            fail "unexpected client reply $line"
        fi
    done <<<"$1"
    [[ -n $state ]] || fail 'missing COPY result'
    if [[ $state == 00000 ]]; then
        ((errors == 0)) || fail 'error alongside successful COPY'
    else
        ((errors == 1)) || fail 'expected exactly one COPY error'
    fi
    outcome="$state|$n|${notices:--}"
}

run_case() {
    local payload query reply resets
    local -a snapshots
    prepare_input
    select_statement
    before=$(client -f "$base/snapshot.sql" </dev/null) || fail 'initial read failed'
    echo "FORM before PG$pg $form $before"
    reply=$(printf '%s' "$payload" | client -c '\set ON_ERROR_STOP off' -c "$query" \
        -c '\echo @ :SQLSTATE :ROW_COUNT' 2>&1) || fail "COPY client failed $reply"
    parse_reply "$reply"
    echo "FORM result PG$pg $form $outcome"
    resets=$(client -f "$base/snapshot.sql" -c 'DELETE FROM public.items WHERE id <> 0;' \
        -f "$base/snapshot.sql" </dev/null) || fail 'independent read or reset failed'
    mapfile -t snapshots <<<"$resets"
    ((${#snapshots[@]} == 2)) || fail 'expected two independent read results'
    loaded=${snapshots[0]}
    after=${snapshots[1]}
    echo "FORM loaded PG$pg $form $loaded"
    echo "FORM after PG$pg $form $after"
}
