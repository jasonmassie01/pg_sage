# Acceptance checks for the native text-search copy. Inputs are SQL measurements.
readonly raw_sha=63fae0768e4b691251a1fac561dcb13d781001b21e7d719c49c86c312c65ed9a
readonly hits=16,17,18,19,20,21,22,23,24,25
readonly blank_state='postgres,template0,template1|plpgsql'
readonly -a probes=(raw:heap app:heap doc:heap raw:gin app:gin doc:gin site:auto)
declare -A initial source_digest source_hits target_digest target_hits

check_transfer() {
    start "$old" "$src"
    seed
    fallback=1
    observe before src
    stop "$old" "$src"
    blank before
    phase check 'Clusters are compatible' --check
    start "$old" "$src"
    observe between src
    stop "$old" "$src"
    blank between
    phase copy 'Upgrade Complete'
    start "$new" "$dst"
    observe carried dst
    observe reindex dst
    observe regenerated dst
    observe refill dst
}

check_state() {
    local stage=$1 db=$2 line=$3 id version provider enc coll ctype locale stored actual
    local rows raw fresh app doc akeys dkeys truth extra want_id=$old_id ver=$major
    IFS='|' read -r id version provider enc coll ctype locale stored actual rows raw \
        fresh app doc akeys dkeys truth extra <<<"$line"
    case $stage in
        before|between|fallback) ;;
        *) want_id=$new_id; ver=19 ;;
    esac
    [[ $id == "$want_id" && $version =~ ^${ver}[0-9]{4}$ ]] || fail 'wrong server'
    [[ $enc:$coll:$ctype == UTF8:C:C && -z $extra ]] || fail 'invalid state receipt'
    if [[ $db == astra_libc ]]; then
        [[ $provider:$locale:$stored:$actual == c:-:-:- ]] || fail 'expected libc C'
    else
        [[ $provider:$locale == i:und && $actual =~ ^[0-9.]+$ && $stored == "$actual" ]] ||
            fail 'ICU und version missing or changed'
    fi
    [[ $rows == 800 && $raw == "$raw_sha" ]] || fail 'original words changed'
    [[ $fresh =~ ^[0-9a-f]{64}$ && $truth =~ ^(-|[0-9]+(,[0-9]+)*)$ ]] ||
        fail 'invalid fresh evidence'
    if [[ $stage == before ]]; then
        initial[$db]=$line
        source_digest[$db]=$fresh
        source_hits[$db]=$truth
    elif [[ $stage == carried ]]; then
        target_digest[$db]=$fresh
        target_hits[$db]=$truth
    fi
    if [[ $ver == 19 ]]; then
        [[ $fresh:$truth == "${target_digest[$db]}:${target_hits[$db]}" ]] ||
            mismatch "$stage $db target truth changed"
    else
        [[ $line == "${initial[$db]}" ]] || mismatch "$stage $db source changed"
    fi
    check_vectors "$stage" "$db" "$fresh" "$truth" "$app:$akeys" "$doc:$dkeys"
}

check_vectors() {
    local stage=$1 db=$2 fresh=$3 truth=$4 app=$5 doc=$6 stale=- original=${source_digest[$2]}
    local previous=${source_hits[$db]} expected_app expected_doc
    if [[ $db == astra_libc ]]; then
        [[ $fresh:$truth == "$original:$previous" ]] || mismatch "$stage libc drift"
    elif [[ $stage == before || $stage == between || $stage == fallback ]]; then
        [[ $truth == - ]] || mismatch "$stage ICU source unexpectedly matched foo"
    else
        [[ $truth == "$hits" && $fresh != "$original" ]] || mismatch "$stage ICU truth"
        stale=$hits
        if ((major < 18)); then stale=6,7,10,$hits; fi
    fi
    expected_app=$original:$stale
    expected_doc=$original:$stale
    if [[ $stage == regenerated || $stage == refill ]]; then expected_doc=$fresh:-; fi
    if [[ $stage == refill ]]; then expected_app=$fresh:-; fi
    [[ $app == "$expected_app" ]] || mismatch "$stage $db application vector"
    [[ $doc == "$expected_doc" ]] || mismatch "$stage $db generated vector"
}

expected_keys() {
    local stage=$1 db=$2 probe=$3 keys=${source_hits[$2]}
    case $stage in
        carried|reindex|regenerated|refill)
            case $probe:$stage in
                raw:gin:carried) ;;
                raw:*|doc:*:regenerated|*:refill) keys=${target_hits[$db]} ;;
            esac ;;
    esac
    if [[ $probe == site:auto ]]; then
        if [[ $keys == - ]]; then keys=5; else keys=5,$keys; fi
    fi
    printf '%s' "$keys"
}

check_query() {
    local stage=$1 db=$2 probe=$3 line=$4 kind mode scan relation loops n child index
    local iloop rows ids extra expected count=0 name
    IFS='|' read -r kind mode scan relation loops n child index iloop rows ids extra <<<"$line"
    [[ $kind:$mode == "$probe" && $relation:$loops == catalog:1 && -z $extra ]] ||
        fail 'unexpected probe or relation'
    case $mode:$scan in
        'heap:Seq Scan'|'auto:Seq Scan')
            [[ $child:$index:$iloop:$rows == -:-:-:- ]] || fail 'unexpected child'
            ;;
        'gin:Bitmap Heap Scan'|'auto:Bitmap Heap Scan')
            name=$kind
            if [[ $name == site ]]; then name=app; fi
            [[ $child == 'Bitmap Index Scan' && $index == words_"$name" ]] ||
                fail 'wrong GIN path'
            [[ $iloop:$rows == "1:$n" ]] || mismatch "$stage $db $probe GIN rows"
            ;;
        *) fail 'unexpected scan type' ;;
    esac
    expected=$(expected_keys "$stage" "$db" "$probe")
    if [[ $expected != - ]]; then
        local -a keys
        IFS=, read -r -a keys <<<"$expected"
        count=${#keys[@]}
    fi
    [[ $n:$ids == "$count:$expected" ]] || mismatch "$stage $db $probe result"
}
