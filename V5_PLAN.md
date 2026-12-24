# pqfs v5 storage

V5 is the default portable format in this checkout. The CLI, Windows
manager, Linux FUSE and WinFsp adapters share [internal/sqlitev5](internal/sqlitev5).
Existing containers stay in their original formats. The separate-key
creation commands retain v2 and v3. Use `init --v4` for legacy creation.
See the [user guide](README.md#encrypted-sqlite-storage-in-v5) for limits.

## Driver and test setup

[modernc.org/sqlite v1.64.0](https://pkg.go.dev/modernc.org/sqlite@v1.64.0/vfs)
(BSD-3-Clause) provides a writable Go VFS with 4096-byte sectors. Temporary
SQLite files are kept in memory, which can increase peak memory. Source
versions and checksums are in go.mod and go.sum. package.ps1 collects the
module notices from the dependencies linked into both Windows binaries.
Review notices and corresponding sources before a release.

Run `go test ./...` and `go vet ./...` from the repository root. Production
uses the same passphrase prompts and scrypt factor as v4. The reduced
scrypt cost exists only in test helpers. The measurements below predate
mount integration unless explicitly marked.

Windows amd64 and Ubuntu under WSL passed the RAM tests for commit,
rollback, read-only refusal, short reads, truncation and journal exhaustion.
Reopening a copy taken at database sync before journal deletion required
writable recovery and restored the old BLOB length. The normal commit
retained the new length. The in-memory test VFS caps each logical file at 256 MiB and
records operation names only. It accepts fixed test SQL. The ATTACH and
extension probes do not establish a sandbox for arbitrary SQL.

### Single-file checkpoint experiment

The VFS shares an eight-page FIFO cache across the database
and rollback journal. Each 16 KiB encrypted record holds 16,356 bytes
of payload. Eviction writes dirty data to a slot outside the committed
tree. A superseded committed slot stays reserved until the next root
is durable. Unpublished spills may be recycled immediately. Failures
block writes and sync until reopen.

Two alternating authenticated roots contain lengths, journal presence,
generation and the first 128 page references per file. Additional groups
of 352 references occupy encrypted index pages. Each reference binds
slot, version and content digest. Checkpoints hash dirty cache entries,
rewrite affected index pages, sync, then write and sync the alternate
root. A damaged root can expose an older generation. Verify every live
page of the selected generation on reopen and reject damaged data.

Windows and WSL passed 72 SQLite interruption cases and 20 more covering
eviction and index publication. Tests also cover corrupt index pages,
stale writes, swapped pages, truncation and zero-filled regrowth.
TestSmallUpdate reused 64 of 65 database records for a one-byte update
alongside a 1 MiB BLOB. Three dirty data or journal pages were hashed.
Seven record writes (112 KiB) include journal and roots. A direct one-byte
VFS change beyond the inline region of an 8 MiB fixture wrote three
records (48 KiB). These measure model output, not physical disk traffic.

The persistent VFS caps each logical file at 64 GiB. Root revision 0
uses the original 32-bit lengths and direct leaf references. A checkpoint
above 256 MiB in either file permanently selects revision 1 for that
container. Bit 1 of byte 16 identifies this revision, so alpha.9 rejects
the selected root. Bit 0 still denotes journal presence. Two little-endian
64-bit lengths follow at byte 17. Branch pages (owner codes 5 and 6)
each reference up to 352 leaves. Missing leaves represent zero-filled
ranges. Small files retain the same inline references in both revisions.

The VFS caches eight data pages and one decoded leaf per logical file.
Leaf addresses scale with logical length and slot tracking scales with
physical allocation. SQLite memory and transient buffers are separate.
TestFullIndex exercises both last bytes simultaneously with sparse data.
Live Linux mounts verified 270 MiB and 2 GiB files across reopen. The
2 GiB test crosses the first branch boundary. A fully populated 64 GiB
database remains untested. Capacity and changes across copies remain
observable.

### Padded container and worker tests

The v5 header uses the same filippo.io/age v1.4.0 dependency
as pqfs. A 16 KiB header stores the scrypt-protected hybrid identity and
the hybrid-encrypted random AES-256-GCM volume key. Only the header has
age message markers. Disposable tests use scrypt log N 12 for speed.
Keep the existing pqfs setting of 18 for real containers.

Fill unused capacity with random bytes in 1 MiB increments. One file and
64 files with equal total content bytes fit the same bucket. Tests inspect
locked bytes for known strings, SQLite headers, zero sectors and extra age
markers. This does not rule out statistical leakage. An interrupted growth
may leave a partial bucket. Header padding and free space are unauthenticated.

Windows and Linux killed disposable workers before and after commit,
recovered and checked integrity, then reopened read-only. On Windows set
`PQFS_TEST_SQLITE_WSL=1` and run `go test -count=1 -run TestWSLInterchange`
in internal/sqlitev5 to repeat the sequential Ubuntu update and Windows
verification. Passphrases travel by pipe. No concurrent access is tested.
Real power loss, interrupted recovery and the production key lifecycle
remain open.

### Locking and passphrase replacement

The worker and password operation share the existing sidecar
and same-directory publication logic in [internal/hostfile](internal/hostfile).
Acquire the lock before opening the volume and hold it through SQLite
shutdown and replacement. Keep direct VFS fixtures single-owner.
The test password operation authenticates the live records, refuses
a pending journal, and checks SQLite integrity and the tree read-only.
It replaces the passphrase wrapper while preserving the hybrid identity,
wrapped volume key and all bytes after the header. Test-only scrypt costs
still apply. Old copies remain unlockable with their previous passphrases.

Tests exercise process contention, lock release on termination, invalid
passwords, damaged ciphertext, and Windows replacement blocked by another
reader. A randomized negative test once accepted a truncated binary test
password. Its input was not retained. The test now uses generated text
and changes the first character explicitly. Twenty Windows repetitions
passed. No key derivation code was changed.

### Validation checklist

1. Use disposable synthetic data and one connection per volume
   under the existing sidecar lock and volume mutex. Trace VFS operations
   in memory without recording data. Exercise create, commit, rollback,
   reopen, read-only access, short reads, truncation and disk full. Verify
   effective settings. Start with DELETE rollback journaling and FULL sync.
   Reject unexpected file opens, attachments and extension loading. Disable
   mmap. Check that no path falls back to host temporary storage.
2. Model the database and its [rollback journal](https://www.sqlite.org/tempfiles.html)
   as separate logical files inside one container. The lock carries no
   recovery data. Define durable file lengths, journal existence, sync
   ordering and atomic journal removal. Protect those records against torn
   writes. Keep journal and database writes in separate physical sectors.
   A hot journal must survive copying the closed container after a crash.
   Refuse read-only opening when recovery requires writes.
3. Inject failures before and after each write, sync, truncate and delete,
   including torn sectors and reordered unsynced writes. Reopen from the
   container alone. Require a complete old or new transaction, preserve
   acknowledged commits and block writes and fsync after uncertain publication
   until remount. Fail closed on authenticated corruption. Repeat with
   real process termination and sequential Windows/WSL interchange.

Stop if the VFS cannot meet these contracts. Switch drivers for binding
limitations. Revisit the layout if the problem is shared by both drivers.

## Privacy and key management

Preserve the passphrase-protected age hybrid ML-KEM-768 + X25519 identity.
Use it to wrap a random volume key. SQLite supplies no post-quantum
protection here. Offline guessing of the passphrase remains possible.
Keep keys out of logs, arguments, environment variables and temporary files.
Preserve identity across atomic password replacement and compaction.

Use established authenticated encryption for uniform physical records,
including journal data and metadata. Before freezing the format, review
key separation, nonce uniqueness across crashes and writable clones,
authenticated location and volume binding, stale-page detection, and
how partial SQLite writes map to complete records. Verify before releasing
plaintext. Repeat fault tests with encryption enabled. Whole-container
rollback remains possible without trusted external state.

For one locked snapshot, aim to hide exact counts, individual lengths,
names, page roles and commit history. Test equal-capacity volumes with
different file distributions, empty files, deletions and repeated updates.
Inspect headers, tails, allocation holes and journal growth for correlations.
Use indistinguishable padding and measure several growth increments.
Capacity still gives bounds. Comparing copies can reveal changed regions.
Do not promise that uniform pages alone eliminate statistical leakage.

## Filesystem and rollout

The [SQLite tree](internal/sqlitev5/tree.go) stores a single
parent and name on each linked inode. This assumes no hard links.
The blocks table uses a per-database unit of 4, 16, 64 or 256 KiB.
The experimental default is 16 KiB. Missing rows and short
tails represent zero-filled ranges. File size and content changes commit
together. Operations use one serialized session per database. The caller
must provide exclusive ownership before writable startup reclaims orphans.

Tests cover directory listing, cross-directory rename, open replacement,
unlink through last close, truncation, read-only refusal, transaction
rollback, and recovery after killing a worker with an open unlinked file.
Startup checks reachability, names, depth and block bounds before cleanup.
The sequential WSL test renames a Windows-created file and updates it
through its existing handle, then verifies the bytes back on Windows.

The mount adapters cache the namespace and retain open file identities.
SQLite checks the schema and database integrity before the engine validates
the tree. The source lock covers manual compaction, which copies only
linked rows into an exclusive destination with a fresh volume key.

### Shared workload and first measurements

[internal/storetest](internal/storetest/workload.go) defines a test-only
open-file interface for both engines. Each writes 16 MiB, renames the
file, overwrites across the 8 MiB boundary, truncates and extends by one
byte, reopens and verifies every byte. V5 repeats this with
all four BLOB sizes. Neither mount adapter depends on this interface.

Windows amd64, Ryzen 9 7900X, Go 1.26.12, CGO disabled. Run
`go test -run '^$' -bench Storage -benchtime=50x -count=3 .` in the root
and again in internal/sqlitev5. The table shows median time per operation
across three 50-operation samples, in milliseconds. File lengths include
padding and are measured after filling one 16 MiB file. The timed work
excludes creation, unlocking, initial fill and mounting. Caches stay warm.

| Engine and BLOB size | Random 4 KiB read | Sequential 256 KiB read | Random 4 KiB overwrite | Rename | Container MiB |
| --- | ---: | ---: | ---: | ---: | ---: |
| v4, 256 KiB | 0.514 | 0.421 | 7.126 | 5.760 | 16.53 |
| v5, 4 KiB | 0.120 | 0.995 | 6.897 | 6.650 | 19 |
| v5, 16 KiB | 0.194 | 1.110 | 7.083 | 6.592 | 17 |
| v5, 64 KiB | 0.512 | 0.655 | 8.102 | 6.589 | 17 |
| v5, 256 KiB | 2.002 | 1.260 | 12.761 | 6.656 | 17 |

16 KiB kept the smaller container size and improved random reads in this
sample. V4 still led on sequential reads and renames. Repeat with larger
files, cold caches and real mounts. Small differences in write latency may
be noise.

### Range read follow-up

Multi-block reads now use one ordered range query for block data. Single
blocks retain the point lookup. The earlier table predates this change.
With 16 KiB BLOBs on Windows, five 250-operation samples measured median
256 KiB read time of 0.716 ms before and 0.532 ms after. Allocations fell
from 481 to 217 per operation. Median 4 KiB reads were 0.207 and 0.206 ms.
Run from internal/sqlitev5 with
`go test -run '^$' -bench 'BenchmarkV5Storage/^16KiB$/(read4K|stream256K)' -benchtime=250x -count=5 .`.

### Remaining work

- Compare with v4 on tiny files, directory scans, rename, random 4 KiB
  overwrites, sequential transfers, fsync latency, bytes written, space
  reuse and peak memory. Stream compaction to an exclusive destination.
  Avoid whole-database VACUUM. Test beyond 32 MiB of metadata and 4 GiB
  per file before changing limits. Bound allocations on malformed input.
- Combine SQLite integrity checks with authenticated coverage and tree
  validation. Test wrong passwords, failed password changes, tampering,
  lock contention and recovery. Verify across both mount adapters.
- Exercise interrupted recovery, physical power failure, low disk space,
  memory use with very large directories and long-running key rotation.
