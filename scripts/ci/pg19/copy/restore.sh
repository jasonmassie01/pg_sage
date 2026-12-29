#!/usr/bin/env bash
# The first restore error in the one referenced log determines the failed operation.
diagnostic() {
    local dir="$1" ref path
    ref=$(awk -F'"' '
        /^Restoring database schemas in the new cluster/ { phase=1 }
        /^\*failure\*/ { failures++; failed=phase }
        /^Consult the last few lines of "/ {
            refs++
            if (failed && NF == 3 && $3 == " for") file=$2
        }
        END { if (refs == 1 && failures == 1) print file }
    ' "$dir/run.log")
    if [[ $ref != "$dst/pg_upgrade_output.d/"* ]]; then return 0; fi
    path=${ref#"$dst/pg_upgrade_output.d/"}
    local name='^[0-9]{8}T[0-9]{6}\.[0-9]+/log/pg_upgrade_dump_[0-9]+\.log$'
    if [[ ! $path =~ $name || ! -f $dir/logs/$path ]]; then return 0; fi
    awk '
        /^pg_restore: (error|fatal):/ {
            if (error || !match($0, /could not execute query: ERROR:/)) exit
            error = substr($0, RSTART + RLENGTH - 6)
            next
        }
        error && !count {
            if (!/^Command was: /) exit
            sub(/^Command was: /, "")
        }
        error {
            sql = sql " " $0
            if (++count > 12 || length(sql) > 1500) exit
            if (/;[[:space:]]*$/) {
                line = error " Command was:" sql
                gsub(/[[:space:]]+/, " ", line)
                sub(/ $/, "", line)
                if (length(line) <= 1500) print line
                exit
            }
        }
    ' "$dir/logs/$path"
}
