# Frozen acceptance cases for one new pair. Runtime observations belong in run.sh.
readonly source_packages='astra_down|2.0|2.0|2.0|same
astra_patch|1.0|1.0|1.0|same
astra_nodefault|1.0|1.0|1.0|same'
readonly target_packages='astra_down|2.0|1.0|1.0|2.0--1.0
astra_patch|1.0|2.0|-|1.0--2.0
astra_nodefault|1.0|-|2.0|no-default'
readonly initial='astra_down=2.0,astra_patch=1.0,astra_nodefault=1.0|2|1|1'
readonly lowered='astra_down=1.0,astra_patch=1.0,astra_nodefault=1.0|1|1|1'
readonly changed='astra_down=1.0,astra_patch=2.0,astra_nodefault=1.0|1|2|1'
readonly single='astra_down=1.0|1|-|-'
readonly blank_state='postgres,template0,template1|plpgsql'

expected_script() {
    awk '
        NR == 1 && $0 == "\\connect astra_path" { connected=1; next }
        $0 == "ALTER EXTENSION \"astra_down\" UPDATE;" { down++; next }
        $0 == "ALTER EXTENSION \"astra_patch\" UPDATE;" { patch++; next }
        END { exit !(NR == 3 && connected && down == 1 && patch == 1) }
    ' "$1"
}

check_transfer() {
    start "$old" "$src"
    seed
    fallback=1
    packages src astra_path "$source_packages"
    snapshot before src astra_path "$initial"
    stop "$old" "$src"
    start "$new" "$dst"
    blank before
    stop "$new" "$dst"
    phase check 'Clusters are compatible' --check
    inspect_script check
    start "$old" "$src"
    snapshot between src astra_path "$initial"
    stop "$old" "$src"
    start "$new" "$dst"
    blank between
    stop "$new" "$dst"
    phase copy 'Upgrade Complete'
    inspect_script copy
    start "$new" "$dst"
    snapshot carried dst astra_path "$initial"
    packages dst astra_path "$target_packages"
}

check_operations() {
    sql dst postgres -c 'CREATE DATABASE astra_fresh TEMPLATE template0'
    sql dst astra_fresh -f "$base/sample.sql"
    snapshot fresh0 dst astra_fresh '-|-|-|-'
    attempt create astra_down      0 00000 "$single"
    attempt create astra_patch     3 22023 "$single"
    attempt create astra_nodefault 3 22023 "$single"
    attempt update astra_down      0 00000 "$lowered"
    attempt update astra_patch     0 00000 "$changed"
    attempt update astra_nodefault 3 22023 "$changed"
    snapshot retained dst astra_fresh "$single"
}
