# Working on pqfs

pqfs is an experimental filesystem with Linux FUSE and a native Windows CLI, manager and drive mounts backed by a single age-encrypted
container. Use disposable data for development. See [README.md](README.md) for
the CLI, threat model, and current limits.

Read [WINDOWS_ROADMAP.md](WINDOWS_ROADMAP.md) before Windows work. Update it
as milestones, architectural decisions and known limitations change.

## Licensing

pqfs uses [GPL-3.0-only](LICENSE). Preserve attribution and third-party
notices. Track the source and licensing of contributions and dependencies
for future commercial licensing review. See the Windows roadmap before
packaging binaries or bundling WinFsp.

## Code map

- `main.go` dispatches commands. `keys.go` accepts a prompt callback for age
  passphrase protection and atomic replacement of an existing identity.
- `mount_options.go` parses shared mount flags. On Linux, `mount.go` owns the lock and handles signals and
  idle unmounting. `background.go` starts the detached worker, transfers
  the unlocked identity through a pipe and reports readiness or errors.
- `management.go` implements `status`, `unmount` and Linux mount discovery. It reads
  mountinfo and resolves the container through the worker's lock descriptor.
  `info.go` implements shared verified storage statistics.
- `store.go` handles format detection, v1 snapshots, shared tree validation
  and atomic file publication. `chunks.go` handles age streams, v2 packing,
  chunk updates, open unlinked files and v1 migration.
- `journal.go` handles v3 and v4 commits, recovery and compaction.
  `portable.go` handles the v4 key envelope, embedded-key migration,
  passphrase replacement and the shared mount lock.
- `v5.go` connects the shared mount adapters and CLI to `internal/sqlitev5`.
  Keep the database and rollback journal inside the encrypted container.
  See `V5_PLAN.md` for the page layout, size limits and test workloads.
- `mutation.go` and `chunks.go` implement file operations and rollback without
  a mount. Keep the Linux go-fuse adapter in `fs.go`. Only Linux builds include
  `background.go`, `management.go`, `mount.go` and `fs.go`.
- `mount_windows.go` and `fs_windows.go` implement experimental x64 pure-Go
  writable and read-only mounts. `background_windows.go` transfers the unlocked
  identity over an anonymous pipe. `management_windows.go` owns readiness,
  per-user/session local control pipes, busy checks and idle locking.
  Keep WinFsp loading behind explicit mount
  requests. `mount_disabled_windows.go` keeps other builds storage-only.
- `gui_windows.go` owns the manager, tray, single-instance activation,
  Explorer launch and v4/v5 actions. `dialogs_windows.go` provides native
  dialogs. `association_windows.go` manages per-user Explorer registration.
  `internal/guiassets` holds the manifest and icon.
- `build.ps1` builds the CLI and optional GUI. `package.ps1` verifies
  WinFsp and stages notices for `pqfs.iss`. `installer_smoke.ps1` exercises
  a disposable installer build.
- `internal/hostfile/files_linux.go` and `internal/hostfile/files_windows.go` handle private creation, locking,
  replacement handles and publication. The corresponding `prompt_*.go`
  files handle controlling terminals and consoles.
- Go tests cover the storage formats, recovery, management and benchmarks
  without FUSE. `smoke.sh`, `portable_smoke.py` and `stress.py` use live FUSE.

## Build and verify

### Windows

Run `.\build.ps1` for a pure-Go Windows x64 build, or `.\build.ps1 -Test`
to include tests and vet. The equivalent manual commands follow.
From PowerShell in the repository root, use the Go version in `go.mod` or newer.
Use a trusted local NTFS directory and disposable data. WinFsp, a C compiler
and administrator privileges are unnecessary for the storage CLI.

```powershell
if (Test-Path .tools/go/bin/go.exe) { $env:Path = "$PWD\.tools\go\bin;$env:Path" }
$env:CGO_ENABLED = "0"
$env:GOOS = 'windows'
$env:GOARCH = 'amd64'
go build -trimpath -o pqfs.exe .
go test ./...
go vet ./...
python windows_smoke.py
```

The smoke test uses Python 3.10+ and an isolated hidden console. It checks
Unicode input, echo restoration, failed and successful password changes,
verification and info. For interchange testing, also build `./pqfs` from
this checkout in WSL Ubuntu and run `python windows_smoke.py --wsl` in
PowerShell. This exchanges v2, v3 and v5 containers sequentially. Never
rely on Windows locks and WSL flock coordinating concurrent access.

For live Windows tests, use the x64 pure-Go build, WinFsp 2.2 and a free
drive letter. The Go test mounts a populated v2 volume and checks mapped-file cleanup and final release. The console test
mounts disposable v5 data, checks locking, exercises writable operations,
remounts read-only and kills its own foreground worker after fsync to test
recovery. It also checks background readiness, startup errors, status,
busy refusal, manual unmount and idle unmount. Use explicit `--foreground`
in any harness that needs the mount process handle.
Combine `--mount --wsl` to verify the Windows-written container on Linux.

```powershell
$env:PQFS_TEST_WINFSP = "1"
go test -count=1 -run TestLiveWindowsView -v
Remove-Item Env:PQFS_TEST_WINFSP
python windows_smoke.py --mount
```

The race build covers shared storage and excludes the pure-Go adapter.
For race tests only, set `$env:CGO_ENABLED = "1"` in a separate shell with a
supported C compiler and run `go test -race ./...`. Keep the regular build
pure Go. Run Linux checks as well for shared changes.

Run `.\build.ps1 -Gui -Test` for both Windows entry points. The GUI tag
is `pqfsgui`. Keep generated resources out of git and keep native dialogs
and tray code in the GUI adapter. Test with the manager closed and no
existing pqfs mounts. The following PowerShell commands use a private
desktop and disposable data. Omit PQFS_TEST_WINFSP to skip live GUI mounts.

```powershell
$env:CGO_ENABLED = '0'
$env:PQFS_TEST_GUI = '1'
$env:PQFS_TEST_WINFSP = '1'
go test -tags pqfsgui -run TestNativePanel -count=1 -timeout 60s
Remove-Item Env:PQFS_TEST_GUI, Env:PQFS_TEST_WINFSP
python windows_smoke.py --stress --wsl
```

To exercise Explorer, also set `$env:PQFS_TEST_EXPLORER = '1'` before the
native panel test and remove it afterward. With all three flags set, the
test runs on the interactive desktop, opens the disposable mounted root,
checks repeat activation and closes its Explorer window. Leave this flag
unset for the private desktop test. Keep Browse selection-only. A .pqfs
activation should open an existing mount or prompt before mounting on a
free letter with the current read-only and idle settings. Recheck the
selected device and worker before opening Explorer.

Stress tests require WinFsp and intentionally kill foreground test workers
during writes. Omit --wsl to skip Linux verification. Test Explorer registration through TestAssociation with its disposable
registry root. Keep live registration opt-in. Check tray hide and
restore manually on an Explorer desktop. Detach may ignore only desktop
shell root handles, including watches. Keep unknown openers busy.
WinFsp FlushOnCleanup reports cleanup before final Release. Keep each
file pinned and busy until Release, including mapped files. Manual detach
may retry zero-access opens for matching cleaned-up desktop Explorer files
on the original device outside the volume mutex. Never probe on idle
detach. Keep the device check on every retry. Exit leaves independent
workers running. Unmount drives and exit the manager before upgrading.

### Windows packaging and releases

With Inno Setup 7 installed, run `.\package.ps1` then `.\installer_smoke.ps1`.
The first script builds and tests both programs, verifies the pinned
official MSI digest and Authenticode publisher, and produces the unsigned
`dist\pqfs-setup-x64.exe`. The smoke build checks extraction, digest
rejection, installation, reinstall and removal without running the MSI
or registering Explorer actions. Test those paths separately on a clean VM.

For releases, build from a clean commit and match the tag to AppVersion
in `pqfs.iss`. Check both binaries with `go version -m`. The portable ZIP,
source archive and SHA256SUMS.txt are separate packaging steps. Include
both executables, README, licenses and notices in the portable ZIP. Ship
matching source, build scripts and dependency sources. Verify the published
tag and asset digests. Keep generated assets in ignored directories.

### Linux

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

Run `python3 portable_smoke.py` for portable container or passphrase changes. This test uses
a pseudo-terminal and disposable passwords to exercise both CLI forms.

For v5 capacity or index changes, run `python3 portable_smoke.py --large`
with at least 3 GiB of free temporary space. It writes 2 GiB through FUSE
and verifies the digest after a read-only remount. Keep TestFullIndex
and TestRootUpgrade covering sparse limits and interrupted upgrades.

For live randomized writes and crash recovery, run `python3 stress.py` for
v2 and `python3 stress.py --incremental` for v3. The harness uses foreground
mounts so it can kill the correct worker. Run disk-full tests only on the
isolated tmpfs described in the README. Report unavailable live checks.

## Preserve these properties

- Use age's hybrid ML-KEM-768 + X25519 identity and recipient APIs. Keep
  encryption and authentication in the library. Never log secret keys or
  plaintext contents, or write decrypted snapshots to temporary files.
- Keep passphrases and unlocked identities out of arguments and environment
  variables. Prompt via the controlling terminal before detaching. Preserve
  the hybrid identity across passphrase changes and test failed changes.
- Keep key and container creation exclusive and private (0600 on Linux,
  protected current-user DACL on Windows). Use generated
  test keys. Keep local keys, containers, lock files, binaries, and toolchains
  out of version control.
- Read each authenticated stream through EOF before using its plaintext.
  Reject unknown versions, invalid trees and oversized data. The 32 MiB
  serialized JSON limit includes base64 file data in v1 and applies to the
  index in v2 through v4. V2 through v4 use 256 KiB chunks and a 4 GiB file
  limit. Null `children` denotes a file and an empty object denotes a directory.
- `init CONTAINER` creates v5 with a mandatory passphrase. Keep legacy creation
  via `init --v4 CONTAINER`. Preserve separate
  keys with `init KEY CONTAINER` (v2) and `init-log KEY CONTAINER` (v3).
  Migration and manual compaction must leave sources intact and create
  exclusive destinations. `migrate --embed` re-encrypts under a new identity.
- V5 caps the database and rollback journal at 64 GiB each and individual
  files at 4 GiB. Preserve revision 0 until either logical file exceeds
  256 MiB at checkpoint. Revision 1 uses 64-bit sizes and encrypted branch
  pages. Keep that revision after shrinking. Reject unknown revisions of
  the selected root without falling back to an older generation.
- Keep v5 data and decoded leaf caches bounded. Verify live records on
  reopen. Sync changed pages and indexes before publishing the alternate
  root. Reuse committed slots only after the new root is durable. Block
  writes and sync after uncertain publication until reopen.
- Keep the protected identity in the first v4 page and preserve it across
  compaction. Lock and verify the unmounted container before `passwd`.
  Atomically replace the file without leaving a previous key slot.
- Background mounting is the default. Signal readiness only after FUSE starts
  serving. Preserve `--foreground` and keep mount source metadata compatible
  with `status`. Refuse unrelated or stacked mounts in `unmount`.
- Enforce read-only mounts through the kernel and FUSE callbacks. Keep
  the sidecar lock and skip compaction. Update idle activity under the
  volume lock and release it before asking FUSE to unmount.
- Hold the volume mutex across mutation, save, and any undo. Keep the sidecar
  lock for the mount lifetime because replacement changes the container inode.
- For atomic replacement, finish encryption, sync and close the temporary
  file, then publish it in the same directory. Undo in-memory changes on
  failure before publication. After publication, a directory sync failure
  leaves durability uncertain. Reverting
  memory at that point would make it disagree with the visible file.
- For v3 and v4, sync appended chunks and the encrypted index before writing and
  syncing the alternate commit record. Verify the selected generation and
  its live chunks. Reject corrupt committed data. If publication is uncertain,
  preserve both payloads and block further writes and fsync until remount.
- Writable v3 and v4 mounts default to automatic compaction. Preserve the per-mount opt-out and test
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
