#!/bin/bash
# Makes incremental.tar, four archives of a changing folder. Needs GNU tar.
set -eu
out=$(pwd)
work=$(mktemp -d)
cd "$work"
save() {
  tar --sort=name --owner=0 --group=0 --listed-incremental=snap "$@" -C data .
  sleep 1.1
}
mkdir -p data/{keep,gone,deep/er,left,right}
echo one > data/a.txt
echo stay > data/keep/k.txt
echo bye > data/gone/g.txt
echo del > data/del.txt
echo deep > data/deep/er/d.txt
echo direct > data/deep/direct.txt
echo left > data/left/l.txt
echo right > data/right/r.txt
save -czf 0.tgz
rm -r data/gone data/del.txt
echo two > data/a.txt
mkdir data/new
echo new > data/new/n.txt
save --format=posix -czf 1.tgz
echo three > data/new/n.txt
rm data/keep/k.txt
echo again > data/del.txt
save -czf 2.tgz
mv data/deep data/moved
mv data/left data/tmp
mv data/right data/left
mv data/tmp data/right
save -czf 3.tgz
tar -cf "$out/incremental.tar" [0-3].tgz
for i in 0 1 2 3; do echo "== $i"; tar --list --incremental -vv -zf $i.tgz | grep -a '^[RTX]' || true; done >&2
rm -r "$work"
