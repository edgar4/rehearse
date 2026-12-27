#!/bin/sh
# SPDX-License-Identifier: Apache-2.0
# Makes a full backup, or an incremental one (PostgreSQL 17 or later).
# base-backup.sh ID [PARENT]
set -eu
. "$(dirname "$0")/catalog.sh"

for id; do
  case $id in
    '' | .* | *[!A-Za-z0-9._-]*)
      echo "an ID may only have letters, digits and . _ -" >&2
      exit 1
      ;;
  esac
done
type=full
if [ -n "${2:-}" ]; then type=incremental; fi
if [ -e "$dir/$1.tar.gz" ] || ! (set -C; : > "$dir/$1.manifest") 2> /dev/null; then
  echo "there is already a backup $1 in $dir" >&2
  exit 1
fi
unfinished=yes
work=$(mktemp -d "$dir/.base.XXXXXX")
trap 'rm -rf "$work"; [ -z "$unfinished" ] || rm -f "$dir/$1.manifest" "$dir/$1.tar.gz"' EXIT
pg_basebackup --pgdata "$work/data" --wal-method fetch --checkpoint fast ${2:+--incremental "$dir/$2.manifest"}
time=$(date -u +%Y-%m-%dT%H:%M:%SZ)
first=$(sed -n 's/^START WAL LOCATION: .*file \([0-9A-F]*\).*/\1/p' "$work/data/backup_label")
cp "$work/data/backup_manifest" "$dir/$1.manifest"
tar -C "$work/data" -czf "$dir/$1.tar.gz" .
sync "$dir/$1.manifest"
unfinished=
add "$1" "$type" "$1.tar.gz" "$time" ",\"firstLog\":\"$first\"${2:+,\"parent\":\"$2\"}"
