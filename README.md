# pqfs - The Post-Quantum File System

A small, experimental Linux filesystem in one encrypted file. Tested on Ubuntu under WSL2. Use disposable data while the format and implementation are under development.

## Try it

Use a Linux filesystem such as your WSL home directory. You need Go 1.26.12 or newer, FUSE 3 (`sudo apt install fuse3` on Ubuntu), and access to `/dev/fuse`. The PATH line selects a local Go toolchain if you have one under `.tools/go`.

```bash
export PATH="$PWD/.tools/go/bin:$PATH"
go build -o pqfs .
go test ./...
bash smoke.sh
```

The example uses `init` for v2. For incremental writes and automatic compaction, use `init-log` instead. Choose one when creating the container. Both use the same mount and management commands.

Create a key and container once. Keep the secret key separate from the container and back it up securely. The key is an unencrypted age hybrid identity. Losing it means losing access.

```bash
mkdir -m 700 -p ~/.config/pqfs ~/pqfs-mnt
./pqfs keygen ~/.config/pqfs/demo.key
./pqfs init ~/.config/pqfs/demo.key ~/demo.pqfs
./pqfs mount ~/.config/pqfs/demo.key ~/demo.pqfs ~/pqfs-mnt
```

By default, `mount` waits for the container check and FUSE startup, then returns to your shell. A detached pqfs process serves the filesystem and holds the container lock until unmount. Startup errors go to your terminal. You can use the mount immediately in the same terminal.

```bash
echo hello > ~/pqfs-mnt/greeting
cat ~/pqfs-mnt/greeting
./pqfs status
./pqfs info ~/.config/pqfs/demo.key ~/demo.pqfs
./pqfs unmount ~/pqfs-mnt
./pqfs check ~/.config/pqfs/demo.key ~/demo.pqfs
```

Close open files and leave the mount directory before unmounting. Repeat just the mount command to reopen. Background mounting requires Linux procfs at `/proc`. The worker sends runtime logs to local syslog when available. If there is no syslog service, use foreground mode to see runtime warnings.

For debugging or a service manager, run `./pqfs mount --foreground KEY CONTAINER MOUNTPOINT`. In foreground mode Ctrl+C requests unmount. Sending SIGTERM to either type of worker also requests unmount.

## Command reference

Run these commands with `./pqfs` from the build directory.

| Command | Purpose |
| --- | --- |
| `keygen KEY` | Create a private identity file |
| `init KEY CONTAINER` | Create a v2 container |
| `init-log KEY CONTAINER` | Create a v3 container |
| `mount [--foreground] [--no-auto-compact] KEY CONTAINER MOUNTPOINT` | Mount in an empty directory |
| `status` | List visible pqfs mounts |
| `info KEY CONTAINER` | Verify the snapshot and show space usage |
| `check KEY CONTAINER` | Verify the snapshot and show the entry count |
| `unmount MOUNTPOINT` | Detach the filesystem |
| `migrate KEY SOURCE DEST` | Copy v1 into a new v2 container |
| `compact KEY SOURCE DEST` | Copy live v2 or v3 data into a new v3 container |

## Mount management and space usage

- `pqfs status` lists pqfs mounts visible in the current Linux mount namespace. It reads procfs without a key. The mount source exposes the format, PID and lock descriptor number. The container path comes from the worker’s open lock descriptor. Missing details appear as `-` on older mounts or when procfs access is restricted.
- `pqfs unmount MOUNTPOINT` checks for a pqfs mount before calling `fusermount3 -u`. It refuses unrelated or stacked mounts. Close open files first. You can also use it to detach a disconnected pqfs mount after a worker crash.
- `pqfs info KEY CONTAINER` verifies the live snapshot and reports file and directory counts, logical file bytes and container length. V2 and v3 include live chunk counts and ciphertext bytes. V3 adds generation, index size, unpublished tail and estimated reclaimable bytes. The estimate counts superseded data, old indexes, alignment gaps and any unpublished tail. Actual savings depend on the new index size and filesystem allocation. For stable numbers, stop writes during inspection.

## Container versions and migration

`mount`, `info` and `check` detect v1, v2 and v3. Mounting preserves the existing format. Check the format with `info` before choosing a conversion command. A v2 container from the quick start can go straight to `compact`.

To upgrade, unmount the source and choose a new destination. Migration uses the same key, reads the v1 snapshot into memory and leaves the original intact. It refuses to replace an existing destination.

```bash
./pqfs migrate ~/.config/pqfs/demo.key ~/legacy-v1.pqfs ~/demo-v2.pqfs
./pqfs check ~/.config/pqfs/demo.key ~/demo-v2.pqfs
```

Keep a backup and verify files through a mount before switching over.

### How v2 stores data

A single container starts with the v2 magic bytes, followed by independent age messages for 256 KiB chunks in sorted depth-first path order. The final age message holds a JSON index with names, sizes, ciphertext lengths and SHA-256 digests in chunk order. An eight-byte little-endian trailer gives the encrypted index length. The authenticated index binds each chunk to its position. Both mount and check verify the entire container one chunk at a time.

The mounted filesystem retains the index in memory. Reads decrypt the requested chunks. Updates re-encrypt changed chunks and the index, verify and copy unchanged ciphertext, then atomically publish a new container. Allow space for a second copy. Each commit still reads and writes data proportional to the container size. Large sequential writes may involve many commits. Extending a file allocates encrypted zero-filled chunks. Open unlinked files can retain the old container inode and buffer subsequent changes in memory until close.

V2 limits files to 4 GiB each and the serialized JSON index to 32 MiB. V1 keeps file contents in memory and rewrites a single age-encrypted JSON snapshot. Its 32 MiB serialized limit includes base64 and metadata, leaving under 24 MiB for raw data.

### Experimental v3 incremental storage

Use disposable data. Create a new log container or copy an unmounted v2 or v3 volume into a new v3 file. The compact command verifies the source and copies only live ciphertext into an exclusive destination. It leaves the source intact. For v1, first migrate to v2. Older binaries cannot read v3.

```bash
./pqfs init-log ~/.config/pqfs/demo.key ~/new-log.pqfs
./pqfs compact ~/.config/pqfs/demo.key ~/demo-v2.pqfs ~/demo-v3.pqfs
./pqfs check ~/.config/pqfs/demo.key ~/demo-v3.pqfs
```

V3 retains the v2 chunk size, file limit and index limit. Each mutation appends changed chunks and a complete encrypted index containing chunk positions and a generation number. After syncing these bytes, pqfs writes and syncs a commit record in the alternate 4 KiB slot. A record contains the generation, index position and length plus a SHA-256 checksum for detecting torn writes. The encrypted index authenticates the generation and position. The checksum provides no protection against malicious replacement.

On open, pqfs selects the highest generation with a valid record checksum and verifies its index and all live chunks. A damaged slot can cause recovery of an older generation. Corrupt data referenced by the selected record fails verification. An unpublished tail is ignored and reclaimed on the next write. After a publication I/O error, writes and fsync return EIO until remount. Unmount, preserve a copy and check the volume before resuming.

**Watch free space.** Each commit appends data, including deletions. Old ciphertext and indexes remain recoverable with the key. Commit counters, record locations and growth reveal activity. To reclaim space, compact to a new path and verify that copy before switching. Compaction does not securely erase history in the original or in backups. Unmount before copying a v3 container because its commit slots change in place.

### Automatic compaction in v3

V3 mounts compact automatically in both background and foreground mode. V1 and v2 are unchanged. To disable compaction for one mount, use the following command.

```bash
./pqfs mount --no-auto-compact ~/.config/pqfs/demo.key ~/demo-v3.pqfs ~/pqfs-mnt
```

The existing `--auto-compact` flag still works. With automatic compaction enabled, pqfs checks after each successful commit and compacts when at least 64 MiB and at least half of the container are reclaimable. It verifies the committed data, builds a private replacement in the same directory and atomically replaces the container. This pauses filesystem operations and requires room for the packed copy. Open unlinked files may keep the previous inode allocated until close. If compaction fails before replacement, the committed write remains intact and pqfs logs a warning and disables automatic compaction until remount.

## Reliability tests

Run `go test -race ./...` to check concurrent writes and run the storage tests without FUSE. These tests reopen the container after a simulated disk-full error, an oversized snapshot, and a child process killed during a partial temporary-file write.

After rebuilding, `bash smoke.sh` uses disposable data and requires FUSE, GNU `timeout` and about 70 MiB of free temporary space for the compaction test. It checks startup, error reporting, mount management and lock enforcement. It kills the daemon after a successful truncate and verifies the file after remounting. It also creates reclaimable v3 data with compaction disabled, then confirms that a normal remount reclaims space on the next commit.

These tests cover process crashes. Power loss and physical disk failures remain untested. A killed writer can leave a private `.pqfs-*` temporary file beside the container. The next mount reads only the published container.

### Live stress tests and benchmarks

Build `./pqfs` first. The live tests use Python 3.9+ and disposable data. The disk-full test additionally needs util-linux, unprivileged user and mount namespaces, and permission to mount tmpfs inside the namespace.

```bash
python3 stress.py --seed 42 --steps 1000 --crashes 10
unshare -Urnm python3 stress.py --disk-full
python3 stress.py --incremental --steps 1000 --crashes 10
unshare -Urnm python3 stress.py --incremental --disk-full
go test -run '^$' -bench 'Benchmark(Chunk|Log)?Overwrite' -benchmem -count=3
```

The seeded workload creates, overwrites, renames, truncates and deletes files across two directories. It compares names and contents with an in-memory model every 100 operations and after remount. Each crash round targets a single 4 KiB write by watching for a partially written encrypted temporary file in v2 or container growth in v3. After remount, an unacknowledged request may have left either the complete old or complete new record. An acknowledged write must persist. A missed interruption window fails the test.

The disk-full test uses a private 1 MiB tmpfs. It checks for ENOSPC, rollback, temporary file cleanup, recovery after remount and a subsequent successful write.

The Go benchmarks compare a 4 KiB overwrite with 0, 1, 8 or 20 MiB of other file data and include a 64 MiB case for v2 and v3. They include encryption and sync, bypass FUSE, and use the Go temporary directory. Set `TMPDIR` to benchmark a specific filesystem. The B/op column measures total allocations per update, not peak memory.

## Design and limits

- [age hybrid identities](https://pkg.go.dev/filippo.io/age#HybridIdentity) use ML-KEM-768 and X25519 together to protect the file key. The Go library handles authenticated payload encryption. No standalone age executable is needed.
- [go-fuse](https://pkg.go.dev/github.com/hanwen/go-fuse/v2/fs) exposes the mounted tree. In v1 and v2 each mutation writes a private temporary file, syncs it, and atomically replaces the container. A directory sync failure logs a durability warning after publication. A series of writes is not a single transaction.
- Only regular files and directories are supported. Names must be UTF-8 and nesting is limited to 128 levels. Permissions are fixed at 0600 and 0700. Timestamps, ownership changes, links, and extended attributes are not persisted.
- Use one local path in a trusted directory. Keep the adjacent .lock file in place. Avoid hard links, concurrent external modifications, and cloud sync during use. The lock coordinates pqfs mounts by path.
- File names and contents are encrypted at rest. Container size and update timing remain visible. V2 and v3 also expose format and message boundaries that can reveal file sizes. Comparing versions can reveal unchanged chunks. Plaintext can reach swap, crash dumps, or application caches. The host and mounting user must be trusted.
- age does not authenticate the sender or prevent rollback. Anyone with the recipient public key can construct a replacement. The check command verifies decryption and format, not provenance or freshness. This prototype has not undergone a security audit.
