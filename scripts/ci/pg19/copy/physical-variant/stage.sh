#!/usr/bin/env bash
# Dedicated Dockerfile RUN step only. No postmasters or data directories are involved.
set -euo pipefail
export LC_ALL=C PATH=/usr/bin:/bin
readonly base=/opt/study/physical-variant
[[ $# == 1 && $1 =~ ^1[4-8]$ && $SOURCE == "$1" ]]
[[ $0 == "$base/stage.sh" && -f $base/run.sh && -d $base/fixtures ]]
cd "$base/fixtures"
shopt -s nullglob dotglob
for major in "$1" 19; do
    files=(astra_{down,patch,nodefault}.control)
    if [[ $major == 19 ]]; then
        side=target
        files+=(astra_down--1.0.sql astra_down--2.0--1.0.sql)
        files+=(astra_patch--1.0--2.0.sql astra_nodefault--2.0.sql)
    else
        side=source
        files+=(astra_down--2.0.sql astra_patch--1.0.sql astra_nodefault--1.0.sql)
    fi
    [[ -d $side && ! -L $side ]]
    inventory=("$side"/*)
    ((${#inventory[@]} == ${#files[@]})) || { echo "wrong file count in $side" >&2; exit 1; }
    cd "$base/fixtures/$side"
    bin=/usr/lib/postgresql/$major/bin
    dir=/usr/share/postgresql/$major/extension
    [[ $(readlink -e "$dir") == "$dir" && -f $dir/plpgsql.control ]]
    dpkg-query -L "postgresql-$major" | grep -Fx "$dir/plpgsql.control"
    "$bin/postgres" --version | grep -E "^postgres \(PostgreSQL\) $major\."
    occupied=("$dir"/astra_*)
    ((${#occupied[@]} == 0)) || { echo 'fixture name already exists' >&2; exit 1; }
    for file in "${files[@]}"; do
        [[ -f $file && ! -L $file && -s $file ]]
        cp -- "$file" "$dir/$file"
        cmp "$file" "$dir/$file"
    done
    cd "$base/fixtures"
    echo "PATH staged PG$major in $dir"
done
