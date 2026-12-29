# Every payload is fixed. A zero-length stream really is empty, with no added LF.
readonly first=$'1,10,11\n' bad=$'2,bad,worse\n3,30,oops\n' last=$'4,,44\n'
readonly one_header=$'id,a,b\n' both_headers=$'batch\nid,a,b\n'
readonly clean_rows="$first$last" mixed="$first$bad$last"

prepare_input() {
    case $form in
        empty|null_binary) payload= ;;
        clean|header_negative|null_clean) payload=$clean_rows ;;
        header_one) payload=$one_header$clean_rows ;;
        header_two) payload=$both_headers$clean_rows ;;
        header_null|header_silent|header_verbose|header_ignore) payload=$both_headers$mixed ;;
        only_bad) payload=$bad ;;
        ignore_short|null_short) payload=$first$'2,20\n' ;;
        null_key) payload=$first$'bad,20,21\n' ;;
        *) payload=$mixed ;;
    esac
}

select_statement() {
    case $form in
        empty|clean|implicit_stop)
            query='COPY public.items FROM STDIN WITH (FORMAT csv);' ;;
        header_one)
            query='COPY public.items FROM STDIN WITH (FORMAT csv, HEADER true);' ;;
        header_two)
            query='COPY public.items FROM STDIN WITH (FORMAT csv, HEADER 2);' ;;
        header_negative)
            query='COPY public.items FROM STDIN WITH (FORMAT csv, HEADER -1);' ;;
        explicit_stop)
            query='COPY public.items FROM STDIN WITH (FORMAT csv, ON_ERROR stop);' ;;
        ignore|ignore_default|ignore_verbose|ignore_silent|only_bad|ignore_short|limit_*)
            ignore_statement ;;
        bad_log)
            query='COPY public.items FROM STDIN WITH
                   (FORMAT csv, ON_ERROR ignore, LOG_VERBOSITY noisy);' ;;
        repeated_log)
            query='COPY public.items FROM STDIN WITH
                   (FORMAT csv, ON_ERROR ignore, LOG_VERBOSITY verbose,
                    LOG_VERBOSITY verbose);' ;;
        *) replacement_statement ;;
    esac
}

ignore_statement() {
    case $form in
        ignore|only_bad|ignore_short)
            query='COPY public.items FROM STDIN WITH (FORMAT csv, ON_ERROR ignore);' ;;
        ignore_default)
            query="COPY public.items FROM STDIN WITH
                   (FORMAT csv, ON_ERROR ignore, LOG_VERBOSITY 'default');" ;;
        ignore_verbose)
            query='COPY public.items FROM STDIN WITH
                   (FORMAT csv, ON_ERROR ignore, LOG_VERBOSITY verbose);' ;;
        ignore_silent)
            query='COPY public.items FROM STDIN WITH
                   (FORMAT csv, ON_ERROR ignore, LOG_VERBOSITY silent);' ;;
        limit_exact)
            query='COPY public.items FROM STDIN WITH
                   (FORMAT csv, ON_ERROR ignore, REJECT_LIMIT 2);' ;;
        limit_over)
            query='COPY public.items FROM STDIN WITH
                   (FORMAT csv, ON_ERROR ignore, REJECT_LIMIT 1);' ;;
        limit_zero)
            query='COPY public.items FROM STDIN WITH
                   (FORMAT csv, ON_ERROR ignore, REJECT_LIMIT 0);' ;;
        *) fail 'unexpected IGNORE variant' ;;
    esac
}

replacement_statement() {
    case $form in
        set_null|null_clean|null_short|null_key)
            query='COPY public.items FROM STDIN WITH (FORMAT csv, ON_ERROR set_null);' ;;
        null_verbose)
            query='COPY public.items FROM STDIN WITH
                   (FORMAT csv, ON_ERROR set_null, LOG_VERBOSITY verbose);' ;;
        null_silent)
            query='COPY public.items FROM STDIN WITH
                   (FORMAT csv, ON_ERROR set_null, LOG_VERBOSITY silent);' ;;
        header_null)
            query='COPY public.items FROM STDIN WITH
                   (FORMAT csv, HEADER 2, ON_ERROR set_null);' ;;
        header_silent)
            query='COPY public.items FROM STDIN WITH
                   (FORMAT csv, HEADER 2, ON_ERROR set_null, LOG_VERBOSITY silent);' ;;
        header_verbose)
            query='COPY public.items FROM STDIN WITH
                   (FORMAT csv, HEADER 2, ON_ERROR set_null, LOG_VERBOSITY verbose);' ;;
        header_ignore)
            query='COPY public.items FROM STDIN WITH
                   (FORMAT csv, HEADER 2, ON_ERROR ignore);' ;;
        null_limit)
            query='COPY public.items FROM STDIN WITH
                   (FORMAT csv, ON_ERROR set_null, REJECT_LIMIT 2);' ;;
        null_binary)
            query='COPY public.items FROM STDIN WITH (FORMAT binary, ON_ERROR set_null);' ;;
        *) fail 'unexpected COPY variant' ;;
    esac
}
