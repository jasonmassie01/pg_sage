# Frozen predictions. Each observed string is a direct client result.
readonly seed_hash=06d47e541607e4e9a0b706cf2f3b947400e25e90cad4da6ef7a33507e5b8a905
readonly both_hash=4ed443cbb8a552426099d651b06993e2d9bae7a9b462bb3c449386644d2e877d
readonly -a modes=(plain key share nokey update)
readonly -a forms=(direct conflict true filtered same first)
readonly -a errors=(no_return no_arbiter no_update key_update double)
readonly row='00000|1|1:old' inserted='00000|1|2:new' empty='00000|0|-'
readonly syntax='42601|0|-' busy='55P03|0|-'

check_server() {
    local server=$1 version=$2
    [[ $server == "$system_id" && $version =~ ^${pg}[0-9]{4}$ ]] ||
        fail 'wrong system ID or server version'
    [[ $holder =~ ^[1-9][0-9]*$ && $observer =~ ^[1-9][0-9]*$ && $holder != "$observer" ]] ||
        fail 'two distinct clients required'
    [[ $original =~ ^[1-9][0-9]*$ && $location == '(0,1)' ]] ||
        fail 'unexpected seed tuple'
}

check_result() {
    local want=$row
    case $mode:$form in
        invalid:*) want=$syntax ;;
        nothing:first) want=$inserted ;;
        nothing:conflict) want=$empty ;;
        *:direct) ;;
        *)
            if [[ $pg != 19 ]]; then
                want=$syntax
            elif [[ $form == filtered ]]; then
                want=$empty
            elif [[ $form == first ]]; then
                want=$inserted
            fi
            ;;
    esac
    [[ $1 == "$want" ]] || mismatch "result expected=$want"
}

check_snapshot() {
    local stage=$1 line=$2 pid xid rest expected client=$observer exclusive=f
    local contents="1|$seed_hash|1:old"
    IFS='|' read -r pid xid rest <<<"$line"
    if [[ $stage == held || $stage == again ]]; then
        client=$holder
        if [[ $form != direct ]]; then exclusive=t; fi
        if [[ $form == first ]]; then contents="2|$both_hash|1:old,2:new"; fi
    fi
    expected="$client|$xid|$contents|$original|$location|$exclusive"
    [[ $xid =~ ^[1-9][0-9]*$ && $pid == "$client" && $line == "$expected" ]] ||
        fail "wrong rows, tuple, client, transaction or table lock at $stage"
    if [[ $stage == held ]]; then
        held=$line
    elif [[ $stage == again ]]; then
        [[ $line == "$held" ]] || fail 'holder transaction changed'
    fi
}

check_probe() {
    local request=$1 actual=$2 lock=$mode want=$row
    if [[ $request == released || $form == first || $mode == nothing ]]; then
        lock=plain
    fi
    case $request:$lock in
        key:update|share:nokey|share:update|nokey:share|nokey:nokey|nokey:update)
            want=$busy ;;
        update:key|update:share|update:nokey|update:update)
            want=$busy ;;
    esac
    [[ $actual == "$want" ]] || mismatch "request=$request expected=$want"
}

check_matrix() {
    local mode form request held count=0 ok=0 probes=0 expect=7
    if [[ $pg == 19 ]]; then expect=32; fi
    for mode in "${modes[@]}"; do
        for form in "${forms[@]}"; do
            run_case
        done
    done
    mode=nothing
    for form in conflict first; do run_case; done
    mode=invalid
    for form in "${errors[@]}"; do run_case; done
    echo "LOCK totals PG$pg cases=$count accepted=$ok probes=$probes"
    ((count == 37 && ok == expect && probes == expect * 5 + 37)) ||
        mismatch 'incomplete matrix'
}
