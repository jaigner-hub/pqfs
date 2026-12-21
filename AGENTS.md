# Working on pqfs

pqfs is an experimental Linux FUSE filesystem backed by a single age-encrypted
container. Use disposable data for development. See [README.md](README.md) for
the CLI, threat model, and current limits.

## Code map

- `main.go` dispatches commands, owns the mount lock and handles signals.
  `background.go` starts the detached worker and reports readiness or errors.
- `management.go` implements `status`, `unmount` and `info`. It reads Linux
  mountinfo and resolves the container through the worker's lock descriptor.
- `store.go` handles format detection, v1 snapshots, shared tree validation
  and atomic file publication. `chunks.go` handles age streams, v2 packing,
  chunk updates, open unlinked files and v1 migration.
- `journal.go` handles v3 commits, recovery and both compaction modes.
- `fs.go` implements go-fuse callbacks, inode handling and mutation rollback.
- Go tests cover the storage formats, recovery, management and benchmarks
  without FUSE. `smoke.sh` and `stress.py` exercise the compiled binary on FUSE.

## Build and verify

Run from the project root with the Go version specified in `go.mod` or newer.
The first line selects the workspace toolchain when present.

```bash
export PATH="$PWD/.tools/go/bin:$PATH"
go build -o pqfs .
go test ./...
go vet ./...
```

Format changed Go files with `gofmt -w`. For concurrency changes, also run
`go test -race ./...` on a supported host.

For filesystem, persistence, or mount changes, rebuild the binary before
running `bash smoke.sh`. The script creates a temporary key, container, and
mountpoint and cleans them up on exit. It requires Linux, `fusermount3`,
`mountpoint`, GNU `timeout`, procfs, access to `/dev/fuse` and about 70 MiB
of free temporary space. On WSL2 the sandbox may hide the
device even when the host supports FUSE. Use an authorized host session for
the live test. If unavailable, run the other checks and report the skipped test.

For live randomized writes and crash recovery, run `python3 stress.py` for
v2 and `python3 stress.py --incremental` for v3. The harness uses foreground
mounts so it can kill the correct worker. Run disk-full tests only on the
isolated tmpfs described in the README. Report unavailable live checks.

## Preserve these properties

- Use age's hybrid ML-KEM-768 + X25519 identity and recipient APIs. Keep
  encryption and authentication in the library. Never log secret keys or
  plaintext contents, or write decrypted snapshots to temporary files.
- Keep key and container creation exclusive and private (0600). Use generated
  test keys. Keep local keys, containers, lock files, binaries, and toolchains
  out of version control.
- Read each authenticated stream through EOF before using its plaintext.
  Reject unknown versions, invalid trees and oversized data. The 32 MiB
  serialized JSON limit includes base64 file data in v1 and applies to the
  index in v2 and v3. Chunked formats use 256 KiB chunks and a 4 GiB file
  limit. Null `children` denotes a file and an empty object denotes a directory.
- Keep `init` on v2 and `init-log` on v3. Preserve the source and create an
  exclusive destination for `migrate` (v1 to v2) and `compact` (v2 or v3 to v3).
- Background mounting is the default. Signal readiness only after FUSE starts
  serving. Preserve `--foreground` and keep mount source metadata compatible
  with `status`. Refuse unrelated or stacked mounts in `unmount`.
- Hold the volume mutex across mutation, save, and any undo. Keep the sidecar
  lock for the mount lifetime because replacement changes the container inode.
- For atomic replacement, finish encryption, sync and close the temporary
  file, then publish it in the same directory. Undo in-memory changes on
  failure before publication. After publication, a directory sync failure
  leaves durability uncertain. Reverting
  memory at that point would make it disagree with the visible file.
- For v3, sync appended chunks and the encrypted index before writing and
  syncing the alternate commit record. Verify the selected generation and
  its live chunks. Reject corrupt committed data. If publication is uncertain,
  preserve both payloads and block further writes and fsync until remount.
- V3 auto-compaction defaults on. Preserve the per-mount opt-out and test
  both modes. Compact after a committed write when at least 64 MiB and 50%
  of the container are reclaimable. Preserve live handles and install new
  positions only after replacement. A maintenance failure must never undo
  the committed user write.

## Changing behavior

Add regression tests for the affected success and failure paths. For storage
changes, reopen the container to verify persisted state. For incompatible
format changes, version the format and document how existing containers are
handled. Update `README.md` when commands, limits, or security properties change.
Keep claims precise. A successful `check` cannot establish who wrote a
container or whether it is the latest copy.
