#!/bin/bash
set -euo pipefail
tmp=$(mktemp -d)
mnt="$tmp/test mnt"
key=$tmp/test.key
box=$tmp/test.pqfs
mkdir "$mnt" "$tmp/second"
cleanup() {
    if mountpoint -q "$tmp/second"; then fusermount3 -u "$tmp/second" || return; fi
    if mountpoint -q "$mnt"; then fusermount3 -u "$mnt" || return; fi
    if [[ -n ${pid:-} ]]; then wait "$pid" || true; fi
    rm -rf -- "$tmp"
}
trap cleanup EXIT

start() {
    ./pqfs mount --foreground "$key" "$box" "$mnt" &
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
# Failed background startup must report the error to the invoking shell.
./pqfs keygen "$tmp/wrong.key"
if timeout 5 ./pqfs mount "$tmp/wrong.key" "$box" "$mnt" 2>"$tmp/error"; then
    echo "Unexpected mount with wrong key" >&2
    exit 1
else
    [[ $? == 1 ]]
fi
grep -q 'mount failed' "$tmp/error"
# Use relative paths and access the mount immediately after the parent exits.
binary=$PWD/pqfs
(cd "$tmp" && timeout 10 "$binary" mount test.key test.pqfs "test mnt")
mountpoint -q "$mnt"
./pqfs status > "$tmp/mounts"
grep -Fq "$mnt" "$tmp/mounts"
grep -Fq "$box" "$tmp/mounts"
if ./pqfs unmount "$tmp/second" 2>/dev/null; then exit 1; fi
mkdir "$mnt/docs"
printf 'private data' > "$mnt/docs/example"
mv "$mnt/docs/example" "$mnt/note"
rmdir "$mnt/docs"
printf 'D' | dd of="$mnt/note" bs=1 seek=8 conv=notrunc status=none
./pqfs unmount "$mnt"
./pqfs check "$key" "$box"
if grep -aFq 'private Data' "$box"; then exit 1; fi
start
[[ $(cat "$mnt/note") == 'private Data' ]]
truncate -s 3 "$mnt/note"
[[ $(cat "$mnt/note") == pri ]]
# Replacement changes the container inode. A second mount must still fail.
if timeout 5 ./pqfs mount "$key" "$box" "$tmp/second" 2>"$tmp/error"; then
    echo "Unexpected second mount" >&2
    exit 1
else
    status=$?
fi
if [[ $status != 1 ]] || ! grep -q 'cannot lock container' "$tmp/error"; then
    cat "$tmp/error" >&2
    exit 1
fi

# The truncate returned successfully. Kill the daemon without unmounting,
# detach the disconnected mount, and verify recovery and lock release.
kill -KILL "$pid"
status=0
wait "$pid" 2>/dev/null || status=$?
pid=
[[ $status == 137 ]]
./pqfs unmount "$mnt"
./pqfs check "$key" "$box"
start
[[ $(cat "$mnt/note") == pri ]]
rm "$mnt/note"
stop
./pqfs check "$key" "$box"
./pqfs init-log "$key" "$tmp/log.pqfs"
# Build reclaimable history with compaction disabled. A normal remount
# must reclaim it on the next commit and preserve live data.
./pqfs mount --no-auto-compact "$key" "$tmp/log.pqfs" "$mnt"
truncate -s 64M "$mnt/padding"
rm "$mnt/padding"
./pqfs unmount "$mnt"
[[ $(stat -c %s "$tmp/log.pqfs") -gt 67108864 ]]
./pqfs mount "$key" "$tmp/log.pqfs" "$mnt"
printf 'sample' > "$mnt/note"
[[ $(stat -c %s "$tmp/log.pqfs") -lt 1048576 ]]
[[ $(cat "$mnt/note") == sample ]]
./pqfs info "$key" "$tmp/log.pqfs" > "$tmp/info"
grep -qx 'Logical bytes: 6' "$tmp/info"
grep -q 'Estimated reclaimable bytes:' "$tmp/info"
./pqfs unmount "$mnt"
./pqfs status > "$tmp/mounts"
if grep -Fq "$mnt" "$tmp/mounts"; then exit 1; fi
# Read-only mounts must leave even the v3 journal and commit slots untouched.
cp "$tmp/log.pqfs" "$tmp/before"
./pqfs mount --read-only "$key" "$tmp/log.pqfs" "$mnt"
[[ $(cat "$mnt/note") == sample ]]
if touch "$mnt/blocked" 2>/dev/null || rm "$mnt/note" 2>/dev/null; then exit 1; fi
./pqfs unmount "$mnt"
cmp "$tmp/log.pqfs" "$tmp/before"
# Foreground mode should exit by itself without an explicit unmount.
timeout 8 ./pqfs mount --foreground --idle-timeout 500ms "$key" "$tmp/log.pqfs" "$mnt"
if mountpoint -q "$mnt"; then exit 1; fi
echo 'Live FUSE test passed'
