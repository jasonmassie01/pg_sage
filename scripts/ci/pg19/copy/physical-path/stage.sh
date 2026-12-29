#!/usr/bin/env bash
# Dedicated Dockerfile RUN step only. No postmasters or data directories are involved.
set -euo pipefail
export LC_ALL=C PATH=/usr/bin:/bin
readonly base=/opt/study/physical-path
[[ $# == 1 && $1 =~ ^1[4-8]$ && $SOURCE == "$1" ]]
[[ $0 == "$base/stage.sh" && -f $base/run.sh && -d $base/fixtures ]]
cd "$base/fixtures"
shopt -s nullglob
files=(astra_{link,island,abort}{.control,--1.0.sql,--2.0.sql})
files+=(astra_{link,abort}--1.0--2.0.sql)
for major in "$1" 19; do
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
    echo "PATH staged PG$major in $dir"
done
