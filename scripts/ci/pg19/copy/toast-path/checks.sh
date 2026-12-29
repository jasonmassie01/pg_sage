# The study runner always gives each observation its own newly guarded connection.
fingerprint() {
    sha256sum | awk '{print $1}'
}

client_digest() {
    awk 'BEGIN {
        for (i = 1; i <= 20; i++) {
            token = sprintf("receipt-%02d/", i)
            body = ""
            for (j = 1; j <= 1024; j++) body = body token
            printf "%d|%s|.%02d\n", i, body, i
        }
    }' | fingerprint
}

readback() {
    local route got
    local -a groups=(old)
    if [[ $mode != base ]]; then groups+=(raw regen); fi
    for route in "${groups[@]}"; do
        got=$(fingerprint <"$root/$stage.$route")
        printf '%s|client|%s|20|%s\n' "$prefix" "$route" "$got"
        [[ $got == "$digest" ]] || fail "$stage $route client bytes differ"
    done
}

retained() {
    local storage baseline
    storage=$(awk -F'|' '$1=="old" {print}' "$root/sample" | fingerprint)
    if [[ $db == astra_fresh ]]; then
        if [[ $stage == fresh ]]; then fresh_storage=$storage; fi
        baseline=$fresh_storage
    else
        if [[ $stage == before ]]; then original_storage=$storage; fi
        baseline=$original_storage
    fi
    printf '%s|retained|%s\n' "$prefix" "$storage"
    [[ $storage == "$baseline" ]] || fail "$stage original storage differs"
}

observe() {
    local stage=$1 side=$2 db=$3 mode=$4
    local prefix="TOAST|$major|$stage" cluster version stock prior=pglz rc=0
    local -a args=()
    if [[ $side == src ]]; then
        cluster=$old_id; version=$major; stock=pglz
    else
        cluster=$new_id; version=19; stock=lz4
    fi
    if [[ $db == astra_fresh ]]; then prior=lz4; fi
    case $mode in
        base) args=(-f "$base/snapshot.sql") ;;
        stock) args=(-v pin=0 -f "$base/probe.sql") ;;
        pin) args=(-v pin=1 -f "$base/probe.sql") ;;
        *) fail 'unexpected measurement mode' ;;
    esac
    sql "$side" "$db" "${args[@]}" >"$root/sample"
    awk -v prefix="$prefix" -v version="$version" -v cluster="$cluster" \
        -v database="$db" -v mode="$mode" -v stock="$stock" -v prior="$prior" \
        -v file="$root/$stage" -f "$base/check.awk" "$root/sample" || rc=$?
    case $rc in
        0) ;;
        42) echo "$prefix|storage-mismatch"; mismatches=1 ;;
        *) fail "$stage missing or invalid observation, rc=$rc" ;;
    esac
    readback
    retained
}

target_matrix() {
    local label=$1 database=$2
    observe "$label" dst "$database" base
    observe "$label-stock" dst "$database" stock
    observe "$label-reset" dst "$database" base
    observe "$label-pin" dst "$database" pin
    observe "$label-release" dst "$database" base
}
