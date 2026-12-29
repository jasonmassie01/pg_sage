# Parse a single unaligned psql sample. Print only bounded measurements.
BEGIN {
    FS = OFS = "|"
    active = mode == "pin" ? "pglz" : stock
    origin = mode == "pin" ? "session" : "default"
    probes = mode == "base" ? 0 : 20
    expected["old"] = prior
    expected["raw"] = prior ":" prior ":" prior
    expected["regen"] = active ":pglz:lz4"
}

function invalid(reason) {
    print prefix, "incomplete", NR, reason > "/dev/stderr"
    failed = 1
    exit 1
}

function storage(route,    i, kind, compact, row, methods, tiny) {
    if (NF != (route == "old" ? 6 : 10)) invalid("storage width")
    row = ++stored[route]
    if (row > 20 || "k" $2 != "k" row) invalid("storage key")
    for (i = 3; i <= NF - 3; i += 2) {
        kind = $i
        if (kind !~ /^(pglz|lz4|none)$/) invalid("codec")
        if ($(i+1) !~ /^[1-9][0-9]*$/ || $(i+1) > 11268) invalid("storage size")
        if ($(i+1) >= 11264) mismatch = 1
        methods = methods (i == 3 ? "" : ":") kind
        compact = compact kind ":" $(i+1) ":"
    }
    tiny = $(NF-1)
    if (tiny !~ /^(pglz|lz4|none)$/ || $NF !~ /^[1-9][0-9]?$/) invalid("tiny fields")
    if (methods != expected[route] || tiny != "none" || $NF < 4 || $NF > 7) mismatch = 1
    values[route] = values[route] (row == 1 ? "" : ",") compact tiny ":" $NF
}

function report(route, count) {
    if (stored[route] + 0 != count || reads[route] + 0 != count) invalid("row count")
    if (count) print prefix, "stored", route, count, values[route]
}

$1 == "config" {
    if (NR != 1 || NF != 8 || length($0) > 200) invalid("configuration shape")
    print prefix, $0
    if ($2 !~ /^[0-9]+$/ || length($2) != 6) invalid("version number")
    if (int($2 / 10000) != version) invalid("server major")
    if ("id" $3 != "id" cluster || $4 != database) invalid("cluster or database")
    if ($5 != active || $6 != stock || $7 != stock || $8 != origin) invalid("setting")
    config++
    next
}

$1 == "declaration" {
    if (NR != 2 || NF != 2 || length($0) > 128) invalid("declaration shape")
    print prefix, $0
    if ($2 != "ordinary=auto,declared_p=p,declared_l=l,tiny=auto") invalid("declarations")
    declarations++
    next
}

$1 ~ /^(old|raw|regen)$/ {
    storage($1)
    next
}

$1 == "base" {
    if (NF != 4 || "k" $2 != "k" (++reads["old"])) invalid("original read")
    print $2, $3, $4 > (file ".old")
    next
}

$1 == "read" {
    if (NF != 7 || $2 !~ /^(raw|regen)$/) invalid("probe read")
    if ("k" $3 != "k" (++reads[$2])) invalid("probe key")
    if ($4 != $5 || $4 != $6) invalid("declared payload differs")
    print $3, $4, $7 > (file "." $2)
    next
}

$1 == "rollback" {
    if (NF != 6 || length($0) > 128) invalid("rollback shape")
    print prefix, $0
    if ($2 != stock || $3 != stock || $4 != "default") invalid("setting after rollback")
    if ($5 != 20 || $6 != 0) invalid("rows after rollback")
    rolled++
    next
}

{ invalid("unexpected observation") }

END {
    if (failed) exit 1
    if (config != 1 || declarations != 1) invalid("missing metadata")
    if (rolled + 0 != (probes > 0)) invalid("missing or unexpected rollback")
    report("old", 20)
    report("raw", probes)
    report("regen", probes)
    if (mismatch) exit 42
}
