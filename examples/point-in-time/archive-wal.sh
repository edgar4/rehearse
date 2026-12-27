#!/bin/sh
# SPDX-License-Identifier: Apache-2.0
# Archives one file of the write-ahead log and lists it in the catalog.
# postgresql.conf: archive_command = '/path/to/archive-wal.sh %p %f'
set -eu
. "$(dirname "$0")/catalog.sh"

case $2 in *.backup) exit 0 ;; esac
touch "$dir/catalog.list"
# PostgreSQL repeats the command if it was interrupted.
if grep -q "^{\"id\":\"$2\"" "$dir/catalog.list"; then
  if ! gzip -t "$dir/$2.gz" || ! gzip -dc "$dir/$2.gz" | cmp -s - "$1"; then
    echo "$2 in $dir is damaged or different" >&2
    exit 1
  fi
  publish
  exit 0
fi

previous=$(sed -n 's/^{"id":"\([^"]*\)","type":"log".*/\1/p' "$dir/catalog.list" | tail -n 1)
# Up to the last write to the file, it has every change. The second less is for
# asynchronous commits, which are written a little later.
time=$(date -u -d "@$(($(date -r "$1" +%s) - 1))" +%Y-%m-%dT%H:%M:%SZ)
gzip -c "$1" > "$dir/.$2.part"
mv "$dir/.$2.part" "$dir/$2.gz"
add "$2" log "$2.gz" "$time" "${previous:+,\"parent\":\"$previous\"}"
