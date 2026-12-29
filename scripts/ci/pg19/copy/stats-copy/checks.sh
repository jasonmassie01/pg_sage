# Executed only by the guarded offline trial. No database address is taken from the environment.
digest() {
    sha256sum | awk '{print $1}'
}

client_model() {
    awk 'BEGIN {
        OFS="|"
        for (i=1; i<=1000; i++) {
            b=(i<=100 ? 1 : 2)
            print "skew", i, b, b*10, (i%10 ? i : "~")
        }
        for (i=1; i<=100; i++) {
            span=(i%5 ? sprintf("[%d,%d)",i,i+1+i%7) : "empty")
            print "bands", i, span
        }
        for (i=1; i<=500; i++) print "parent", i, i%4, 10*(i%4)
        for (i=1; i<=500; i++) print "child", i, i%4, 10*(i%4)
        for (i=1; i<=120; i++) print "late", i, i%2, 10*(i%2)
        for (i=1; i<=120; i++) print "unseen", i, i%3
    }'
}

client() {
    local name got expected rows bytes
    sql "$side" stats_lab -f "$base/bytes.sql" >"$root/read"
    for name in skew bands parent child late unseen empty_set; do
        awk -F'|' -v key="$name" '$1==key' "$root/read" >"$root/returned"
        rows=$(wc -l <"$root/returned")
        bytes=$(wc -c <"$root/returned")
        got=$(digest <"$root/returned")
        expected=$(awk -F'|' -v key="$name" '$1==key' "$root/expected" | digest)
        echo "$prefix|client|$name|$rows|$bytes|$got"
        [[ $got == "$expected" ]] || fail "$stage $name data changed"
    done
    got=$(digest <"$root/read")
    expected=$(digest <"$root/expected")
    echo "$prefix|combined|$got"
    [[ $got == "$expected" ]] || fail "$stage unexpected rows or order"
}

warnings() {
    local label=$1 count
    shift
    awk 'tolower($0) ~ /(warning|error|panic|fatal):/ {print FILENAME, $0}' "$@" \
        >"$root/alerts"
    count=$(wc -l <"$root/alerts")
    echo "STATS diagnostics PG$major $mode $label files=$# alerts=$count"
    if ((count > 0)); then
        head -c 2000 "$root/alerts" >&2
        mismatches=1
    fi
}

diagnostics() {
    local label=$1
    local -a logs
    # Reports are cumulative. Preserve warnings from all retained client utility logs.
    find "$dst/pg_upgrade_output.d" -type f -name '*.log' ! -name pg_upgrade_server.log \
        -print >"$root/logs"
    mapfile -t logs <"$root/logs"
    ((${#logs[@]} > 0)) || fail "$label missing retained upgrade logs"
    warnings "$label" run.log "${logs[@]}"
}

refresh() {
    local label=$1 dbs status=0 begin elapsed log="$root/$1.log"
    shift
    dbs=$(sql dst postgres -c "SELECT string_agg(datname, ',' ORDER BY datname) FROM pg_database")
    [[ $dbs == 'postgres,stats_lab,template0,template1' ]] || fail 'unexpected target databases'
    echo "STATS maintenance PG$major $mode $label vacuumdb --all $*"
    begin=$(date +%s%3N)
    clean "$new/vacuumdb" --all --maintenance-db=postgres -w -h "$socket" -p 56079 \
        -U postgres "$@" >"$log" 2>&1 || status=$?
    elapsed=$(( $(date +%s%3N) - begin ))
    echo "STATS maintenance PG$major $mode $label rc=$status ms=$elapsed"
    if ((status)); then
        tail -c 1500 "$log" >&2
        fail "$label maintenance failed"
    fi
    grep -Fq 'stats_lab' "$log" || fail "$label did not report the sample database"
    warnings "$label" "$log"
}

plans() {
    sql "$side" stats_lab -f "$base/plans.sql" >"$root/plans" || fail "$stage plan read"
    awk -F '[:,]' -v prefix="$prefix" -v verdict="$state" '
        /^(single|paired|computed)$/ {key=$0; sections[key]++; next}
        /"(Plan Rows|Actual Rows|Actual Loops)":/ {
            gsub(/ /,"",$2)
            if ($2 !~ /^[0-9]+([.]0+)?$/) exit 1
            $2+=0
            if ($1 ~ /Plan Rows/) {plans[key]++; estimate[key]=$2}
            if ($1 ~ /Actual Rows/) {actuals[key]++; matches[key]=$2}
            if ($1 ~ /Actual Loops/) {loops[key]++; passes[key]=$2}
        }
        END {
            n=split("single paired computed",keys," ")
            for (i=1; i<=n; i++) {
                key=keys[i]
                if (sections[key]!=1 || plans[key]!=1 || actuals[key]!=1 ||
                    loops[key]!=1 || passes[key]!=1 || matches[key]!=100) exit 1
                print prefix "|plan|" key "|" estimate[key] "|" matches[key] "|" passes[key]
                want=(verdict=="fresh" ? 100 : 900)
                if (verdict!="empty" && estimate[key]!=want) wrong=1
            }
            if (wrong) exit 42
        }
    ' "$root/plans"
}

evaluate() {
    local rc=0
    "$@" || rc=$?
    case $rc in
        0) ;;
        42) echo "$prefix|difference|$1"; mismatches=1 ;;
        *) fail "$stage $1 invalid observation, rc=$rc" ;;
    esac
}

observe() {
    local stage=$1 side=$2 state cluster version
    local prefix="STATS|$major|$mode|$stage" sample="$root/$stage.rows"
    case "$stage:$mode" in
        before:*|between:*|fallback:*) state=source; cluster=$old_id; version=$major ;;
        pristine:default) state=carried; cluster=$new_id; version=19 ;;
        pristine:omitted) state=empty; cluster=$new_id; version=19 ;;
        missing:default) state=patched; cluster=$new_id; version=19 ;;
        missing:omitted|final:*|restart:*) state=fresh; cluster=$new_id; version=19 ;;
        *) fail 'unknown observation stage' ;;
    esac
    sql "$side" stats_lab -f "$base/snapshot.sql" >"$sample"
    awk -v prefix="$prefix" '{print prefix "|" $0}' "$sample"
    client
    evaluate shape
    evaluate attributes
    evaluate objects
    evaluate plans
    compare
    echo "$prefix|complete"
}
