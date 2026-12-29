# Capture advice independently. The fixed native controls run even on a bad plan.
plan_coverage() {
    awk -v stage="$1" '
        NR == 1 { if ($0 != "mode: atomic") exit 2; next }
        NF != 3 || $2 !~ /^[0-9]+$/ || $3 !~ /^[0-9]+$/ { exit 2 }
        {
            n=split($1, parts, "/")
            pkg=parts[n-1]
            if (pkg != "upgradecheck" && pkg != "pgversion") exit 2
            total[pkg]+=$2
            if ($3>0) hit[pkg]+=$2
        }
        END {
            if (!total["upgradecheck"] || !total["pgversion"]) exit 2
            for (pkg in total)
                printf "PLAN coverage %s %s hits=%d total=%d\n",stage,pkg,hit[pkg]+0,total[pkg]
        }
    ' "$2"
}

plan() {
    local stage=$1 dir="$root/plan-$1" rc=0 checks=0
    mkdir "$dir"
    echo "PLAN begin $stage PG$major $mode source=$old_id sha=$fingerprint"
    clean env SAMPLE_STAGE="$stage" SAMPLE_SOURCE="$major" SAMPLE_CLUSTER="$old_id" \
        SAMPLE_TRANSFER="$mode" GOCOVERDIR="$dir" /opt/study/plan.test \
        -test.v -test.count=1 -test.run '^TestUpgradeStatisticsPlan$' -test.timeout=25s \
        -test.gocoverdir="$dir" -test.coverprofile="$dir/profile" >"$dir/log" 2>&1 || rc=$?
    sed 's/^/PLANLOG /' "$dir/log"
    plan_coverage "$stage" "$dir/profile" || checks=$?
    echo "PLAN end $stage rc=$rc checks=$checks"
}
