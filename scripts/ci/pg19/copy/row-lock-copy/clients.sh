# Two persistent psql sessions. Opening the pipes is the startup handshake.
client() {
    exec env -i PATH="$PATH" LC_ALL=C HOME="$root" \
        timeout --kill-after=2 65 stdbuf -oL "$new/psql" \
        -XwqAt -h "$socket" -p "$port" -d postgres -U postgres \
        -v ON_ERROR_STOP=1 -v VERBOSITY=sqlstate -v expected_id="$system_id" \
        -v major="$pg" -v socket="$socket" -v data="$data" -v port="$port" \
        -f "$base/guard.sql" -f -
}

open_clients() {
    mkfifo "$data.a.in" "$data.a.out" "$data.b.in" "$data.b.out"
    client <"$data.a.in" >"$data.a.out" 2>"$data.a.log" &
    a_pid=$!
    client <"$data.b.in" >"$data.b.out" 2>"$data.b.log" &
    b_pid=$!
    exec 3>"$data.a.in" 4<"$data.a.out" 5>"$data.b.in" 6<"$data.b.out"
}

close_clients() {
    printf '%s\n' '\q' >&3
    printf '%s\n' '\q' >&5
    exec 3>&- 4<&- 5>&- 6<&-
    wait "$a_pid" || fail 'holder exited unsuccessfully'
    a_pid=
    wait "$b_pid" || fail 'observer exited unsuccessfully'
    b_pid=
}

read_reply() {
    IFS= read -r -t 5 -u "$1" reply || fail 'missing or late psql reply'
}

ask() {
    local write=3 read_fd=4
    case $1 in
        A) ;;
        B) write=5; read_fd=6 ;;
        *) fail 'invalid client' ;;
    esac
    printf '%s\n' '\set ON_ERROR_STOP off' "$2" '\echo @ :SQLSTATE :ROW_COUNT' \
        '\set ON_ERROR_STOP on' >&"$write"
    read_reply "$read_fd"
    value=-
    if [[ $reply != '@ '* ]]; then
        value=$reply
        read_reply "$read_fd"
    fi
    [[ $reply =~ ^@[[:space:]]([0-9A-Z]{5})[[:space:]]([0-9]+)$ ]] ||
        fail 'missing status or multiple result rows'
    outcome="${BASH_REMATCH[1]}|${BASH_REMATCH[2]}|$value"
}

one() {
    ask "$1" "$2"
    [[ $outcome == "00000|1|$value" && $value != - ]] ||
        fail "expected a single value from $1, got $outcome"
}

control() {
    ask A "$1"
    [[ $outcome == "$empty" ]] || fail "transaction control failed $outcome"
}

seed() {
    local sid version extra
    control 'CREATE TABLE public.items(id integer PRIMARY KEY, v text NOT NULL);'
    one A "INSERT INTO public.items VALUES (1,'old') RETURNING id || ':' || v;"
    [[ $outcome == "$row" ]] || fail 'unexpected seed result'
    one B 'SELECT pg_backend_pid();'
    observer=$value
    one A "SELECT system_identifier, current_setting('server_version_num'), pg_backend_pid(),
                  i.xmin, i.ctid
           FROM pg_catalog.pg_control_system() CROSS JOIN public.items AS i WHERE id = 1;"
    IFS='|' read -r sid version holder original location extra <<<"$value"
    [[ -z $extra ]] || fail 'unexpected server fields'
    echo "LOCK server PG$pg $sid|$version|$holder|$observer|$original|$location"
    check_server "$sid" "$version"
}

snapshot() {
    one "$1" "$snapshot_sql"
    echo "LOCK $2 PG$pg $mode $form $value"
    check_snapshot "$2" "$value"
}
