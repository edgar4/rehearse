#!/bin/sh
# SPDX-License-Identifier: Apache-2.0
# Archives one file of the write-ahead log and lists it in the catalog.
# postgresql.conf: archive_command = '/path/to/archive-wal.sh %p %f'
set -eu
. "$(dirname "$0")/catalog.sh"

# The next timeline has everything that is in a .partial file.
case $2 in *.backup | *.partial) exit 0 ;; esac
listed=
if grep -q "^{\"id\":\"$2\".*}\$" "$dir/catalog.list"; then listed=yes; fi
if [ -n "$listed" ] || [ -e "$dir/$2.gz" ]; then
  # PostgreSQL repeats the command if it was interrupted.
  if ! gzip -t "$dir/$2.gz" || ! gzip -dc "$dir/$2.gz" | cmp -s - "$1"; then
    echo "$2 in $dir is damaged or different" >&2
    exit 1
  fi
else
  gzip -c "$1" > "$dir/.$2.part"
  sync "$dir/.$2.part"
  mv "$dir/.$2.part" "$dir/$2.gz"
fi
if [ -n "$listed" ]; then
  sync "$dir/$2.gz"
  (flock 9; publish) 9> "$dir/.lock"
  exit 0
fi

previous=$(grep '","type":"log".*}$' "$dir/catalog.list" | tail -n 1)
case $2 in
  *.history)
    # It starts a timeline and has no changes.
    time=$(echo "$previous" | sed 's/.*"recoveredAt":"\([^"]*\)".*/\1/')
    ;;
  *)
    # Up to the last write to the file, it has every change. The second less is
    # for asynchronous commits, which are written a little later.
    time=$(date -u -d "@$(($(date -r "$1" +%s) - 1))" +%Y-%m-%dT%H:%M:%SZ)
    ;;
esac
previous=$(echo "$previous" | sed 's/^{"id":"\([^"]*\)".*/\1/')
add "$2" log "$2.gz" "${time:-1970-01-01T00:00:00Z}" "${previous:+,\"parent\":\"$previous\"}"
