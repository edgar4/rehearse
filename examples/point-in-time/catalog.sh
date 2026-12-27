# SPDX-License-Identifier: Apache-2.0
# Functions for the other two scripts. They keep catalog.json up to date, from
# which Thawtest learns which backups and logs belong together.

dir=${BACKUPS:-/backups}
# Backups have everything that is in the database.
umask 077

# add ID TYPE FILE TIME MORE stores one entry.
add() {
  sync "$dir/$3"
  sum=$(sha256sum "$dir/$3")
  # The two scripts can run at the same time.
  (
    flock 9
    # A full disk can leave a part of a line, which publish ignores.
    if [ -n "$(tail -c 1 "$dir/catalog.list")" ]; then echo >> "$dir/catalog.list"; fi
    printf '{"id":"%s","type":"%s","path":"%s","recoveredAt":"%s","sizeBytes":%d,"sha256":"%s"%s}\n' \
      "$1" "$2" "$3" "$4" "$(wc -c < "$dir/$3")" "${sum%% *}" "$5" >> "$dir/catalog.list"
    publish
  ) 9> "$dir/.lock"
}

# publish writes catalog.json from all backups and the newest logs, because a
# catalog can have 100000 entries at most.
publish() {
  sync "$dir/catalog.list"
  {
    echo '{"version":"1","backups":['
    {
      grep '","type":"[fi].*}$' "$dir/catalog.list" || :
      grep '","type":"log".*}$' "$dir/catalog.list" | tail -n 50000
    } | sed '$!s/$/,/'
    echo ']}'
  } > "$dir/.catalog"
  sync "$dir/.catalog"
  mv "$dir/.catalog" "$dir/catalog.json"
  # PostgreSQL deletes its copy of a log, so a power failure must not undo this.
  sync "$dir"
}

touch "$dir/catalog.list"
