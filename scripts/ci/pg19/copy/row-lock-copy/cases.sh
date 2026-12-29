# Only fixed experiment statements reach a client. No external SQL or identifiers.
set_clause() {
    local clause
    case $2 in
        plain|nothing|invalid) clause="\set clause ''" ;;
        key) clause="\set clause 'FOR KEY SHARE'" ;;
        share) clause="\set clause 'FOR SHARE'" ;;
        nokey) clause="\set clause 'FOR NO KEY UPDATE'" ;;
        update) clause="\set clause 'FOR UPDATE'" ;;
        *) fail 'unknown lock' ;;
    esac
    printf '%s\n' "$clause" >&"$1"
}

invalid_case() {
    case $form in
        no_return)
            ask A "INSERT INTO public.items VALUES (1,'new') ON CONFLICT (id) DO SELECT;" ;;
        no_arbiter)
            ask A "INSERT INTO public.items VALUES (1,'new')
                   ON CONFLICT DO SELECT RETURNING id || ':' || v;" ;;
        no_update)
            ask A "INSERT INTO public.items VALUES (1,'new')
                   ON CONFLICT (id) DO SELECT FOR NO UPDATE RETURNING id || ':' || v;" ;;
        key_update)
            ask A "INSERT INTO public.items VALUES (1,'new')
                   ON CONFLICT (id) DO SELECT FOR KEY UPDATE RETURNING id || ':' || v;" ;;
        double)
            ask A "INSERT INTO public.items VALUES (1,'new')
                   ON CONFLICT (id) DO SELECT FOR SHARE FOR UPDATE RETURNING id || ':' || v;" ;;
        *) fail 'unknown invalid input' ;;
    esac
}

hold() {
    set_clause 3 "$mode"
    case $mode:$form in
        invalid:*) invalid_case ;;
        nothing:conflict)
            ask A "INSERT INTO public.items VALUES (1,'new')
                   ON CONFLICT (id) DO NOTHING RETURNING id || ':' || v;" ;;
        nothing:first)
            ask A "INSERT INTO public.items VALUES (2,'new')
                   ON CONFLICT (id) DO NOTHING RETURNING id || ':' || v;" ;;
        *:direct)
            ask A "SELECT id || ':' || v FROM public.items WHERE id = 1 :clause;" ;;
        *:conflict)
            ask A "INSERT INTO public.items VALUES (1,'new')
                   ON CONFLICT (id) DO SELECT :clause RETURNING id || ':' || v;" ;;
        *:true)
            ask A "INSERT INTO public.items VALUES (1,'new')
                   ON CONFLICT (id) DO SELECT :clause WHERE items.v <> excluded.v
                   RETURNING id || ':' || v;" ;;
        *:filtered)
            ask A "INSERT INTO public.items VALUES (1,'new')
                   ON CONFLICT (id) DO SELECT :clause WHERE items.id > 2
                   RETURNING id || ':' || v;" ;;
        *:same)
            ask A "INSERT INTO public.items VALUES (1,'old')
                   ON CONFLICT (id) DO SELECT :clause RETURNING id || ':' || v;" ;;
        *:first)
            ask A "INSERT INTO public.items VALUES (2,'new')
                   ON CONFLICT (id) DO SELECT :clause WHERE false RETURNING id || ':' || v;" ;;
        *) fail 'unknown case' ;;
    esac
}

probe() {
    if [[ $1 == released ]]; then
        ask B "SELECT id || ':' || v FROM public.items WHERE id = 1 FOR UPDATE NOWAIT;"
        echo "LOCK released PG$pg $mode $form $outcome"
    else
        if [[ $1 == plain ]]; then
            ask B "SELECT id || ':' || v FROM public.items WHERE id = 1;"
        else
            set_clause 5 "$1"
            ask B "SELECT id || ':' || v FROM public.items WHERE id = 1 :clause NOWAIT;"
        fi
        echo "LOCK probe PG$pg $mode $form $1 $outcome"
    fi
    check_probe "$1" "$outcome"
    ((++probes))
}

run_case() {
    snapshot B before
    control 'BEGIN;'
    hold
    echo "LOCK result PG$pg $mode $form $outcome"
    check_result "$outcome"
    if [[ $outcome == '00000|'* ]]; then
        ((++ok))
        snapshot A held
        for request in "${modes[@]}"; do probe "$request"; done
        snapshot A again
    fi
    control 'ROLLBACK;'
    probe released
    snapshot B after
    ((++count))
}
