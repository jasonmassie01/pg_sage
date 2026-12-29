BEGIN {
    FS = "|"
    OFS = "|"
    decl = "id=p,ordinary=x,outside_value=e,tiny=x,missing=x"
}
NR == 1 {
    print prefix, $0
    if (NF != 5 || $1 != "policy" || "v" $2 != "v" cluster ||
        $3 != database || $4 != codec || $5 != decl)
        bad = 1
    next
}
NR >= 2 && NR <= 21 {
    print prefix, $0
    if (NF != 11 || $1 != "sample" || $2 != NR - 1 || $3 != codec ||
        $4 != "none" || $5 != "none" || $6 != "none" || $7 != "none" ||
        $8 != "t" || $9 !~ /^[1-9][0-9]*$/ || $10 !~ /^[1-9][0-9]*$/ ||
        $9 >= 11264 || $10 < 11264 || $11 != "t")
        bad = 1
    next
}
NR >= 22 && NR <= 41 {
    if (NF != 5 || $1 != "client" || $2 != NR - 21 || $3 != $4 || length($4) != 11264)
        bad = 1
    print $2, $3, $5 > ordinary
    print $2, $4, $5 > outside
    next
}
NR == 42 {
    print prefix, $0
    if ($0 != "rollback|t|20|0")
        bad = 1
}
END {
    if (NR != 42 || bad) exit 1
}
