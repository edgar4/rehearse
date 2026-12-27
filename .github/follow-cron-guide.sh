#!/usr/bin/env bash
# Does what docs/automate-restore-tests.md says, with the commands of the page
# and the cron of this machine.
set -euo pipefail
[ "${CI:-}" = true ] || { echo "This changes PostgreSQL, /backups and your crontab, so it only runs in CI." >&2; exit 1; }

block() { awk -v n="$1" '/^```sh$/ { i++; on = i == n; next } /^```$/ { on = 0 } on' docs/automate-restore-tests.md; }
at() { date -d "+$1 minutes" "+%-M %-H * * *"; }
plan=/etc/thawtest/shop.yaml

sudo systemctl start postgresql cron
sudo -u postgres createuser --superuser "$USER"
createdb shop
psql --quiet shop --command "CREATE TABLE orders (id int PRIMARY KEY); INSERT INTO orders VALUES (1)"
sudo install -d -o "$USER" /backups /etc/thawtest

block 1 > ~/backup.sh
chmod +x ~/backup.sh
~/backup.sh
thawtest init --backup /backups/shop.dump -f "$plan"
sed -i -E 's|^( *)path: .*|&\n\1metadata: /backups/shop.json|; s|^( *)rto: .*|\1rpo: 26h\n&|' "$plan"
script --quiet --return --command "$(block 2)" /dev/null <<< y

if bash -c "$(block 4)"; then
  echo "status passed before the first run" >&2
  exit 1
fi
first=$(cat /backups/shop.json)
{ echo "$(at 2) $HOME/backup.sh"; block 3 | sed "s|^30 3 \* \* \*|$(at 3)|"; } | crontab -
crontab -l
for _ in $(seq 30); do
  sleep 10
  if bash -c "$(block 4)"; then break; fi
done
crontab -r
thawtest history
bash -c "$(block 4)" || { sudo journalctl --unit cron --no-pager | tail; exit 1; }
[ "$first" != "$(cat /backups/shop.json)" ] || { echo "cron made no backup" >&2; exit 1; }

echo "A backup that is too old:"
old=$(date -u -d "-27 hours" +%Y-%m-%dT%H:%M:%SZ)
echo "{\"pointId\": \"old\", \"recoveredAt\": \"$old\"}" > /backups/shop.json
code=0
thawtest plans run my-database || code=$?
[ "$code" = 4 ] || { echo "exit code $code instead of 4" >&2; exit 1; }
