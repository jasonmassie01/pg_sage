#!/usr/bin/env bash
# Run inside a verified PG19 container as its database user. The control
# cluster lives only in memory. It has no IP listener or external clients.
set -euo pipefail
[[ $(id -un) == postgres && $(stat -f -c %T /var/lib/postgresql) == tmpfs ]]
[[ $(postgres --version) =~ "PostgreSQL) 19." ]]
root=$(mktemp -d /var/lib/postgresql/astra-startup.XXXXXXXX)
db="$root/data"
initdb -D "$db" --no-sync -E UTF8 --locale=C >/dev/null
opts="-p 56093 -k $root -c listen_addresses="
active=no
stop_server() {
  if [[ $active == yes ]]; then
    pg_ctl -D "$db" -w -t 20 -m fast stop
    active=no
  fi
}

trial() {
  local arg=$1 label=$2 expected=$3 id line
  local log="$root/$label.log" args=$opts why
  if [[ -n $arg ]]; then args+=" -c $arg"; fi
  if pg_ctl -D "$db" -w -t 20 -o "$args" -l "$log" start; then
    active=yes
    id=$(psql -qAtX -h "$root" -p 56093 -d postgres -v ON_ERROR_STOP=1 -c "$check_sql")
    [[ $id =~ ^[0-9]+\|on$ ]]
    stop_server
    echo "CHECK launch $label started $id"
    [[ $expected == started ]] || failed=1
  else
    if pg_ctl -D "$db" status; then
      active=yes
      stop_server
      return 1
    fi
    case "$arg" in
      escape_string_warning=on|escape_string_warning=off)
        why='unrecognized configuration parameter "escape_string_warning"' ;;
      standard_conforming_strings=off)
        why='non-standard string literals are not supported' ;;
      *) echo "Unexpected launch failure $label"; return 1 ;;
    esac
    if ! line=$(awk -v msg="$why" '
      /FATAL:/ { sub(/^.*FATAL: +/, ""); if ($0 == msg) { n++ } }
      END { if (n != 1) exit 1; print "FATAL: " msg }
    ' "$log"); then
      awk -v label="$label" '
        /standard_conforming_strings|escape_string_warning|FATAL:|ERROR:/ {
          print "CHECK diagnostic", label, $0
        }
      ' "$log"
      echo "CHECK unresolved $label"
      failed=1
      return
    fi
    [[ -n $arg && -n $line ]]
    echo "CHECK launch $label refused $line"
    [[ $expected == refused ]] || failed=1
  fi
}

check_sql="SELECT system_identifier, current_setting('standard_conforming_strings')
  FROM pg_control_system()"
failed=0
trap stop_server EXIT
trial '' plain started
trial 'escape_string_warning=off' warning_off refused
trial 'escape_string_warning=on' warning_on refused
trial 'standard_conforming_strings=off' mode_off refused
trial 'standard_conforming_strings=on' mode_on started
trial '' recovered started
exit "$failed"
