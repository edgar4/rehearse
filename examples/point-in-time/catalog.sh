# SPDX-License-Identifier: Apache-2.0
# Functions for the other two scripts. They keep catalog.json up to date, from
# which Thawtest learns which backups and logs belong together.

dir=${BACKUPS:-/backups}
# Backups have everything that is in the database.
umask 077

# A full disk can leave a part of a line, which publish ignores.
touch "$dir/catalog.list"
if [ -n "$(tail -c 1 "$dir/catalog.list")" ]; then echo >> "$dir/catalog.list"; fi

# add ID TYPE FILE TIME MORE stores one entry.
add() {
  sync "$dir/$3"
  sum=$(sha256sum "$dir/$3")
  printf '{"id":"%s","type":"%s","path":"%s","recoveredAt":"%s","sizeBytes":%d,"sha256":"%s"%s}\n' \
    "$1" "$2" "$3" "$4" "$(wc -c < "$dir/$3")" "${sum%% *}" "$5" >> "$dir/catalog.list"
  publish
}

# publish writes catalog.json. The two scripts can run at the same time, so
# whoever sees a new line repeats.
publish() {
  sync "$dir/catalog.list"
  while :; do
    lines=$(wc -l < "$dir/catalog.list")
    {
      echo '{"version":"1","backups":['
      head -n "$lines" "$dir/catalog.list" | grep '}$' | sed '$!s/$/,/'
      echo ']}'
    } > "$dir/.catalog.$$"
    sync "$dir/.catalog.$$"
    mv "$dir/.catalog.$$" "$dir/catalog.json"
    if [ "$lines" -eq "$(wc -l < "$dir/catalog.list")" ]; then break; fi
  done
  # PostgreSQL deletes its copy of a log, so a power failure must not undo this.
  sync "$dir"
}
