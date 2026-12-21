#!/bin/bash
set -euo pipefail
tmp=$(mktemp -d)
mnt=$tmp/mnt
key=$tmp/test.key
box=$tmp/test.pqfs
mkdir "$mnt"
cleanup() {
    if mountpoint -q "$mnt"; then fusermount3 -u "$mnt" || return; fi
    if [[ -n ${pid:-} ]]; then wait "$pid" || true; fi
    rm -rf -- "$tmp"
}
trap cleanup EXIT

start() {
    ./pqfs mount "$key" "$box" "$mnt" &
    pid=$!
    for i in {1..100}; do
        if mountpoint -q "$mnt"; then return; fi
        kill -0 "$pid"
        sleep 0.05
    done
    return 1
}
stop() {
    fusermount3 -u "$mnt"
    wait "$pid"
    pid=
}

./pqfs keygen "$key"
./pqfs init "$key" "$box"
start
mkdir "$mnt/docs"
printf 'private data' > "$mnt/docs/example"
mv "$mnt/docs/example" "$mnt/note"
rmdir "$mnt/docs"
printf 'D' | dd of="$mnt/note" bs=1 seek=8 conv=notrunc status=none
stop
./pqfs check "$key" "$box"
if grep -aFq 'private Data' "$box"; then exit 1; fi
start
[[ $(cat "$mnt/note") == 'private Data' ]]
truncate -s 3 "$mnt/note"
[[ $(cat "$mnt/note") == pri ]]
rm "$mnt/note"
stop
./pqfs check "$key" "$box"
echo 'Live FUSE test passed'
