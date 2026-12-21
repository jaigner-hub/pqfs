# Working on pqfs

pqfs is an experimental Linux FUSE filesystem backed by a single age-encrypted
container. Use disposable data for development. See [README.md](README.md) for
the CLI, threat model, and current limits.

## Code map

- `main.go` handles `keygen`, `init`, `check`, and `mount`, including the
  sidecar lock and signal handling.
- `store.go` owns the v1 JSON format, tree validation, age encryption and
  decryption, and atomic file publication.
- `fs.go` implements go-fuse callbacks, inode handling, and mutation rollback.
- `store_test.go` covers storage failures without a mount. `smoke.sh` exercises
  the compiled binary through a real mount and remount.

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
`mountpoint`, and access to `/dev/fuse`. On WSL2 the sandbox may hide the
device even when the host supports FUSE. Use an authorized host session for
the live test. If unavailable, run the other checks and report the skipped test.

## Preserve these properties

- Use age's hybrid ML-KEM-768 + X25519 identity and recipient APIs. Keep
  encryption and authentication in the library. Never log secret keys or
  plaintext contents, or write decrypted snapshots to temporary files.
- Keep key and container creation exclusive and private (0600). Use generated
  test keys. Keep local keys, containers, lock files, binaries, and toolchains
  out of version control.
- Read the authenticated stream through EOF before using a snapshot. Reject
  oversized data, unknown versions, and invalid trees. The 32 MiB limit applies
  to serialized JSON including base64 and metadata. A null `children` field
  denotes a file and an empty object denotes an empty directory.
- Hold the volume mutex across mutation, save, and any undo. Keep the sidecar
  lock for the mount lifetime because replacement changes the container inode.
- Finish encryption, sync and close the temporary file, then publish it in the
  same directory. Undo in-memory changes on failure before publication. After
  publication, a directory sync failure leaves durability uncertain. Reverting
  memory at that point would make it disagree with the visible file.

## Changing behavior

Add regression tests for the affected success and failure paths. For storage
changes, reopen the container to verify persisted state. For incompatible
format changes, version the format and document how existing containers are
handled. Update `README.md` when commands, limits, or security properties change.
Keep claims precise. A successful `check` cannot establish who wrote a
container or whether it is the latest copy.
