#!/usr/bin/env bash
# Prefer the first diagnostic naming this setting and its matching restore command.
# Server logs can have the same error with STATEMENT instead of Command was.
diagnostic() {
    shopt -s globstar nullglob
    awk -v guc="$setting" '
        function save(    text, rank) {
            if (!err) return
            text = err (sql ? " Command was: " sql : "")
            gsub(/[[:space:]]+/, " ", text)
            rank = 1 + kind + (guc != "none" && index(text, guc) ? 4 : 0)
            if (rank > best) {
                best = rank
                selected = substr(text, 1, 1500)
            }
            sql = err = ""
            kind = lines = 0
        }
        FNR == 1 { save() }
        match($0, /(ERROR|FATAL):/) {
            save()
            err = substr($0, RSTART)
            next
        }
        err && /Command was:|STATEMENT:/ {
            kind = /Command was:/ ? 2 : 1
            sub(/^.*(Command was:|STATEMENT:)/, "")
            lines = 12
        }
        err && lines > 0 {
            sql = sql " " $0
            lines--
            if (/;[[:space:]]*$/ && !/pg_catalog\.binary_upgrade_/) save()
        }
        END { save(); print selected }
    ' "$1"/**/*.log
}
