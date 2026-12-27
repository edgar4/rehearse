#!/bin/sh
# SPDX-License-Identifier: Apache-2.0
# Archives one file of the write-ahead log and lists it in the catalog.
# postgresql.conf: archive_command = '/path/to/archive-wal.sh %p %f'
set -eu
. "$(dirname "$0")/catalog.sh"

case $2 in *.backup) exit 0 ;; esac
touch "$dir/catalog.list"
# PostgreSQL repeats the command if it was interrupted.
if grep -q "^{\"id\":\"$2\"" "$dir/catalog.list"; then exit 0; fi

previous=$(sed -n 's/^{"id":"\([^"]*\)","type":"log".*/\1/p' "$dir/catalog.list" | tail -n 1)
# The last write to the file is the time up to which it has every change.
time=$(date -u -r "$1" +%Y-%m-%dT%H:%M:%SZ)
gzip -c "$1" > "$dir/.$2.part"
mv "$dir/.$2.part" "$dir/$2.gz"
add "$2" log "$2.gz" "$time" "${previous:+,\"parent\":\"$previous\"}"
