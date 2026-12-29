# Frozen SQLSTATE, COPY count and ordered notices, plus independently read table state.
# One writer per disposable table. No concurrent edits are part of this study.
readonly seed_hash=0c0934783eb8f6de7460883c968f0fa2edfbd75b90acc6b358fff7fd57317b05
readonly good_hash=29aa6ee972487273446cc250188887e991343a02d214460f5a4abbd792d9cb20
readonly null_hash=6531b72c9148b4b1779beda83c0e575c5b08c6fce2e1ba0ffd9f78805a8aae78
readonly initial="1|$seed_hash|0:7:8"
readonly good="3|$good_hash|0:7:8,1:10:11,4:N:44"
readonly changed="5|$null_hash|0:7:8,1:10:11,2:N:N,3:30:N,4:N:44"
readonly syntax='42601|0|-' invalid='22023|0|-' conversion='22P02|0|-' short='22P04|0|-'
readonly saved='00000|2|-' skipped='00000|2|S2' replaced='00000|4|N2'

check_server() {
    [[ $1 == "$system_id" && $2 =~ ^${pg}[0-9]{4}$ ]] ||
        fail 'wrong cluster or server version'
    [[ $original =~ ^[1-9][0-9]*$ && $location == '(0,1)' ]] ||
        fail 'unexpected seed tuple'
}

check_form() {
    local form=$1 minimum=$2 expected=$3 rows=$initial
    local before outcome loaded after
    if ((pg < minimum)); then
        expected=$syntax
        if ((pg >= 17)) && [[ $# == 4 ]]; then expected=$4; fi
    fi
    case $expected in
        '00000|2|'*) rows=$good ;;
        '00000|4|'*) rows=$changed ;;
    esac
    run_case
    [[ $before == "$initial|$original|$location" ]] || fail 'wrong starting state'
    [[ $outcome == "$expected" ]] || mismatch "expected=$expected got=$outcome"
    [[ $loaded == "$rows|$original|$location" ]] || mismatch "expected rows=$rows"
    [[ $after == "$before" ]] || fail 'seed did not survive reset'
    if [[ $outcome == '00000|'* ]]; then ((++ok)); fi
    ((++count))
}

check_matrix() {
    local count=0 ok=0 expect form=totals
    case $pg in
        14|15|16) expect=3 ;;
        17) expect=7 ;;
        18) expect=9 ;;
        19) expect=18 ;;
        *) fail 'unexpected major' ;;
    esac
    check_form empty 14 '00000|0|-'
    check_form clean 14 "$saved"
    check_form header_one 14 "$saved"
    check_form header_two 19 "$saved"
    check_form header_negative 19 "$invalid"
    check_form implicit_stop 14 "$conversion"
    check_form explicit_stop 17 "$conversion"
    check_form ignore 17 "$skipped"
    check_form ignore_default 17 "$skipped"
    check_form ignore_verbose 17 '00000|2|s2:a:bad,s3:b:oops,S2'
    check_form ignore_silent 18 "$saved" "$invalid"
    check_form only_bad 17 '00000|0|S2'
    check_form limit_exact 18 "$skipped"
    check_form limit_over 18 "$conversion"
    check_form limit_zero 18 "$invalid"
    check_form ignore_short 17 "$short"
    check_form set_null 19 "$replaced" "$invalid"
    check_form null_verbose 19 '00000|4|n2:a:bad,n2:b:worse,n3:b:oops,N2' "$invalid"
    check_form null_silent 19 '00000|4|-' "$invalid"
    check_form header_null 19 "$replaced"
    check_form header_silent 19 '00000|4|-'
    check_form header_verbose 19 '00000|4|n4:a:bad,n4:b:worse,n5:b:oops,N2'
    check_form header_ignore 19 "$skipped"
    check_form null_clean 19 "$saved" "$invalid"
    check_form null_limit 19 "$invalid" "$invalid"
    check_form null_binary 19 "$syntax" "$invalid"
    check_form null_short 19 "$short" "$invalid"
    check_form null_key 19 '23502|0|-' "$invalid"
    check_form bad_log 17 "$invalid"
    check_form repeated_log 17 "$syntax"
    echo "FORM totals PG$pg cases=$count accepted=$ok rejected=$((count - ok))"
    ((count == 30 && ok == expect)) || mismatch 'unexpected case counts'
}
