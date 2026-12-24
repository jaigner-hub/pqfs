# pqfs - The Post-Quantum File System

An experimental filesystem in one encrypted file. Linux supports FUSE mounts. Windows supports offline storage commands and experimental writable and read-only drive mounts. Use disposable data while the format and implementation are under development.

**Alpha.10 raises the v5 database limit from 256 MiB to 64 GiB.** SQLite metadata counts toward that limit. Each file can be up to 4 GiB.

**Before growing an existing v5 container**, unmount it, back it up and upgrade every machine that opens it. When the database or rollback journal first exceeds 256 MiB at a checkpoint, pqfs automatically upgrades the index. Alpha.9 cannot open the upgraded container. Alpha.8 and earlier cannot open any v5 container. New containers still default to v5. Use `init --v4 CONTAINER` for legacy compatibility.

[License](#license) - GPL-3.0-only

## Windows x64 downloads

[Download v0.1.0-alpha.10 on GitHub](https://github.com/jaigner-hub/pqfs/releases/tag/v0.1.0-alpha.10).
This prerelease is unsigned. Windows SmartScreen may warn when you run it.

- **pqfs-setup-x64.exe** installs the manager and CLI and includes the optional WinFsp installer.
- **pqfs-portable-x64.zip** contains both programs and notices. Extract the whole ZIP and run `pqfs-gui.exe`. Drive mounts still require an installed WinFsp runtime.
- **pqfs-source.zip** contains the release source in `pqfs/` and Go dependency sources in `go-dependencies/`.
- **SHA256SUMS.txt** lists the three package digests. Compare the output of `Get-FileHash .\pqfs-setup-x64.exe -Algorithm SHA256` with the installer entry before running it.

### Installation and upgrades

Run `pqfs-setup-x64.exe` as your normal user. Setup installs the manager
and CLI under `%LOCALAPPDATA%\Programs\pqfs` and adds a Start menu shortcut.
Starting with alpha.8, Explorer registration and WinFsp are checked by
default when offered, including on upgrades. Clear either box to skip it.
Approve the separate WinFsp
installer for drive mounts. The official WinFsp 2.2 MSI
is included for offline use. Setup reuses an existing 2.x x64 DLL from
2.2 onward. Storage commands work without the driver.

Unmount all drives and exit the tray manager before upgrading or removing
pqfs. If a pqfs process remains, check `.\pqfs.exe status` from the install
directory. A background worker may still serve an unlocked drive. Close
files and use `.\pqfs.exe unmount P:` with its actual letter. Avoid killing
workers. Uninstall leaves WinFsp, containers and keys in place.

### Building the installer from source

Build with Inno Setup 7 and `.\package.ps1` from PowerShell. The first
build downloads the pinned MSI and license. The script verifies the MSI
signature, publisher and SHA-256, runs both Windows builds and checks,
and writes the unsigned installer to `dist`. Run `.\installer_smoke.ps1`
afterward to test a disposable install, reinstall, uninstall and MSI
digest rejection without installing a driver.

## Windows storage CLI

For an installed or portable copy, open PowerShell in the folder containing
`pqfs.exe` and skip the build step. Building from source requires Go 1.26.12
or newer. Use modern x64 Windows, a trusted local NTFS directory and fresh
disposable filenames.

```powershell
.\build.ps1
.\pqfs.exe init .\demo.pqfs
.\pqfs.exe check .\demo.pqfs
.\pqfs.exe info .\demo.pqfs
.\pqfs.exe passwd .\demo.pqfs
.\pqfs.exe check .\demo.pqfs
```

`build.ps1` builds the x64 executable with CGO disabled. It prefers
`.tools\go\bin\go.exe` and falls back to Go on PATH. Run `.\build.ps1 -Test`
to build and run the Go tests and vet. Unmount all drives before rebuilding so Windows can replace pqfs.exe.

All storage commands work without WinFsp. The command table below uses
Linux mount syntax. Windows uses drive letters. Hidden prompts use
the attached console even when standard input is redirected. The v1 through v4
formats are unchanged. Unmount and close a container before transferring
it between systems. Windows locks and Linux locks may be independent.

Windows creates private files with a protected current-user access list,
flushes and closes the temporary file, then requests a single same-directory
rename using FileRenameInfoEx. Filesystems lacking these permissions or rename
semantics can fail. Close applications that deny delete sharing before
retrying. Windows has no equivalent directory sync in this implementation.
Power-loss durability of the rename is unverified. Avoid network shares,
aliases, alternate data streams and synchronized directories. See
[Windows roadmap](WINDOWS_ROADMAP.md) for limitations and future plans.

### Experimental Windows drives

For drive mounts, install [WinFsp](https://winfsp.dev/rel/) 2.2
(tested) or a later 2.x version for mounting. The mount command checks the
machine installation, runtime exports, version and driver before prompting.
Offline commands leave the DLL unloaded.

```powershell
.\pqfs.exe mount --idle-timeout 15m .\demo.pqfs P:
.\pqfs.exe status
# Close open files and leave the drive before detaching.
.\pqfs.exe unmount P:
```

Mounts are **writable by default**. To inspect a container without changing
it, use `.\pqfs.exe mount --read-only .\demo.pqfs P:`. Writable drives support
file creation, reads, writes, truncation, copying, renaming, replacement,
deletion and directories. Each write callback commits separately. Allow
space for rewriting v1/v2 files and compacting v3/v4. Add
`--no-auto-compact` before the container to disable automatic compaction
for one writable mount.

Use `auto` instead of `P:` to select a free drive letter. For a separate
key, insert the key path before the container. **Mounts run in the background
by default.** The launcher prompts in the attached console and transfers
the unlocked identity through an anonymous pipe. It returns after the worker
verifies the container and Windows can access the drive. Leave the adjacent
lock file in place. Use `--foreground` for diagnostics and Ctrl+C shutdown.

- `status` lists responding pqfs workers for this user and Windows session.
  It shows the drive, format, mode, process ID, idle timeout and container
  path without unlocking the container or resetting the timer.
- `unmount P:` asks the owning worker to detach. It refuses unrecognized or
  stacked mappings and busy drives. The CLI and GUI retry every 250 ms
  for one second, extending to six seconds when the worker reports only
  desktop Explorer blockers. Each attempt checks the original device.
  If still busy, close previews, files and directories and retry.
  “Final release is pending” means Windows reported handle cleanup, but
  WinFsp has not released the file. Memory mappings can outlive a handle.
  The opening PID identifies the original opener only.
  If only cleaned-up desktop Explorer files block a manual unmount,
  pqfs briefly opens and closes those files with zero requested access
  to trigger another Windows cleanup. It still requires final release.
  Close active previews and applications if the drive remains busy.
  Foreground mounts also respond to this command.
- Idle unmounting is off by default. With `--idle-timeout 15m`, filesystem
  requests reset the timer. Open handles delay detachment and the worker
  retries. Explorer and indexing services can keep a drive active.
  Check `status` before assuming the drive has locked.

The adapter restricts access to the mounting user. Read-only mounts deny
writes through both file permissions and callbacks. Windows may report
the volume itself as writable. Use exact names. The adapter rejects
case-conflicting names and unsupported Windows filenames. Python's
`Path.iterdir()` can report file not found on an empty drive root.

[WinFsp](https://github.com/winfsp/winfsp) - Windows File System Proxy,
Copyright (C) Bill Zissimopoulos. The Windows mount adapter uses
[cgofuse](https://github.com/winfsp/cgofuse) under its [MIT license](LICENSE.cgofuse).
Local control pipes use [go-winio](https://github.com/microsoft/go-winio)
under its [MIT license](LICENSE.go-winio).

### Experimental Windows manager

Launch **pqfs** from Start or run the extracted `pqfs-gui.exe`. To build and launch from source, use PowerShell.

```powershell
.\build.ps1 -Gui -Test
.\pqfs-gui.exe
```

New containers use v5. Existing v4 containers open unchanged. Create or open a file, choose an automatic
or manual drive letter, set read-only access or an idle timeout if desired,
then mount. WinFsp is required for mounting. Verification and passphrase
changes use native prompts and can run without WinFsp. Passing a drive-letter
.pqfs path to the manager starts the same flow as an Explorer double-click.

To enable Explorer double-clicks for your account, run
`.\pqfs-gui.exe --register` from the location where the executable will
stay. Double-clicking a v4 or v5 container prompts for its passphrase, mounts
on a free drive letter and opens the drive in Explorer. An existing mount
opens directly. New mounts use the manager's current read-only and idle
settings (writable with idle locking off at startup). To pick a specific
letter or adjust options first, use **Browse...** and **Mount**.
Windows may ask you to choose
pqfs under **Open with**. Existing Windows user choices are preserved.
Run `.\pqfs-gui.exe --unregister` before moving or deleting the executable.
Both actions are optional and require no administrator access.

Choose **Information** to authenticate an unmounted container and see
file counts, logical bytes and container size. V5 also reports database size.
To compact, unmount the source and choose **Compact to new file**.
Pick an unused .pqfs filename. The copy keeps the original protected identity
and passphrase. The original stays selected and unchanged. Open the copy
explicitly to verify or mount it. Both operations work without WinFsp.

**Exiting the manager leaves mounted drives unlocked.** Use Refresh and
Unmount before exiting to lock them. When the tray is available, closing
the window hides it. Click the tray icon to bring it back. Right-click to open a container,
unmount an individual drive or exit. Select a drive in the manager to
see its container path. Choose **Open** under **Mounted drives** to open
the selected drive in File Explorer. **Browse...** selects a container file.

Windows detach ignores root directory handles opened by the desktop shell
because Explorer keeps watches there. This includes other root opens by that
same process. Files, subdirectories and other processes' root handles still
block detach.

## Try it on Linux

Use a Linux filesystem such as your WSL home directory. You need Go 1.26.12 or newer, FUSE 3 (`sudo apt install fuse3` on Ubuntu), and access to `/dev/fuse`. The PATH line selects a local Go toolchain if you have one under `.tools/go`.

```bash
export PATH="$PWD/.tools/go/bin:$PATH"
go build -o pqfs .
go test ./...
bash smoke.sh
```

### One file and a passphrase (v5)

Create the empty mountpoint and initialize the container once. Choose a long, unique passphrase and store it securely. There is no password reset. Each command that unlocks a protected identity prompts on the controlling terminal with echo disabled.

```bash
mkdir -m 700 -p ~/pqfs-mnt
./pqfs init ~/vault.pqfs
./pqfs mount ~/vault.pqfs ~/pqfs-mnt
echo hello > ~/pqfs-mnt/greeting
cat ~/pqfs-mnt/greeting
./pqfs status
./pqfs unmount ~/pqfs-mnt
./pqfs check ~/vault.pqfs
```

To reopen, repeat only the mount command. The shell returns after verification and FUSE startup. A detached worker serves the mount. Close files and leave the directory before unmounting. **Unmount before copying or backing up a volume.** With v4 or v5 you only need to move the `.pqfs` file. The adjacent `.lock` file coordinates local access, contains no key material and can be recreated at the destination. Leave it in place while pqfs is using the volume.

### Separate key and container (v2 or v3)

Keep the key on a separate device if you want possession of the container alone to be insufficient for attempting passphrase guesses. Back up both files securely. Use `init-log KEY CONTAINER` for incremental v3 or `init KEY CONTAINER` for packed v2. Existing plain and passphrase-protected key files work unchanged.

```bash
mkdir -m 700 -p ~/.config/pqfs ~/pqfs-mnt
./pqfs keygen --passphrase ~/.config/pqfs/demo.key
./pqfs init-log ~/.config/pqfs/demo.key ~/demo.pqfs
./pqfs mount ~/.config/pqfs/demo.key ~/demo.pqfs ~/pqfs-mnt
./pqfs unmount ~/pqfs-mnt
```

## Command reference

Use `./pqfs` on Linux or `.\pqfs.exe` on Windows. For Windows mounts, replace `MOUNTPOINT` with a drive letter such as `P:` or use `auto` when mounting. Where `[KEY]` appears, omit it for v4 or v5 and supply the separate identity file for v1–v3.

| Command | Purpose |
| --- | --- |
| `init CONTAINER` | Create a passphrase-protected v5 volume with a fresh embedded identity |
| `init --v4 CONTAINER` | Create a v4 volume for older readers |
| `keygen [--passphrase] KEY` | Create a separate identity, unencrypted unless the flag is supplied |
| `init KEY CONTAINER` | Create a separate-key v2 volume |
| `init-log KEY CONTAINER` | Create a separate-key v3 volume |
| `passwd KEY_OR_CONTAINER` | Add or change a separate key's passphrase, or change the passphrase on an unmounted v4 or v5 file |
| `mount [--foreground] [--read-only] [--idle-timeout DURATION] [--no-auto-compact] [KEY] CONTAINER MOUNTPOINT` | Mount in an empty directory |
| `status` | List visible pqfs mounts |
| `info [KEY] CONTAINER` | Verify the snapshot and show space usage |
| `check [KEY] CONTAINER` | Verify the snapshot and show the entry count |
| `unmount MOUNTPOINT` | Detach the filesystem |
| `migrate --embed KEY SOURCE DEST` | Copy v1, v2 or v3 into a fresh v5 volume |
| `migrate KEY SOURCE DEST` | Copy v1 into a new v2 container |
| `compact KEY SOURCE DEST` | Copy live v2 or v3 data into a new v3 container |
| `compact SOURCE DEST` | Copy live v4 or v5 data into a new container of the same version with the same protected identity |

## Passphrase protection and recovery

V4 generates an age hybrid identity in memory. The first 4 KiB page contains the v4 magic, a little-endian 32-bit envelope length and the identity encrypted with age's scrypt passphrase mode. The rest follows the v3 journal layout with version 4 in the encrypted index. The launcher unlocks the identity before starting the detached worker and sends it through an anonymous pipe. The unlocked identity stays in worker memory during use.

V4 file data and index use age's hybrid ML-KEM-768 and X25519 recipients. **The passphrase protects the embedded identity.** Anyone with a v4 or v5 file can try guesses offline. The hybrid recipient cannot compensate for a weak passphrase. Scrypt uses a work factor of 18 (about 256 MiB of temporary working memory). A forgotten passphrase or damaged key envelope can make the entire file unreadable, even if both journal records are intact. Maintain verified backups.

To change a v4 or v5 passphrase, unmount and run `./pqfs passwd ~/vault.pqfs`. To protect a plain separate key or change its passphrase, use `./pqfs passwd ~/.config/pqfs/demo.key`. Both preserve the hybrid identity. For v4 and v5, pqfs verifies the live snapshot, rewraps the identity and copies the remaining ciphertext into a private replacement before atomic publication. Allow space for another full container. Older copies still unlock with their old credentials. Changing a passphrase does not revoke previously copied identities or securely erase previous files.

On Linux, background mounting requires procfs at `/proc`. The worker logs to local syslog when available. Use `--foreground` for terminal diagnostics. Ctrl+C in foreground mode or SIGTERM to the worker requests unmount.

## Read-only access and idle unmounting

```bash
./pqfs mount --read-only --idle-timeout 15m ~/vault.pqfs ~/pqfs-mnt
```

Use either option independently or combine them with `--foreground`. Read-only mode rejects changes through FUSE and skips compaction. It still takes the exclusive mount lock, so pqfs needs access to create or open the adjacent `.lock` file for writing. Explicit `--auto-compact` conflicts with `--read-only`.

Idle unmounting is off by default. Supply a positive Go duration such as `30s`, `15m` or `1h30m`. Filesystem requests reaching pqfs reset the timer, including directory listings and metadata lookups. Background tools can keep the mount active. When the timer expires, pqfs requests a normal unmount. If files are open or a process is in the directory, the mount can stay accessible. The worker retries after another idle interval (at least one second). For immediate closure, leave the directory, close files and use `pqfs unmount`.

## Linux mount management and shared space usage

- `pqfs status` lists pqfs mounts visible in the current Linux mount namespace. It reads procfs without a key. The mount source exposes the format, PID and lock descriptor number. The container path comes from the worker’s open lock descriptor. Missing details appear as `-` on older mounts or when procfs access is restricted.
- `pqfs unmount MOUNTPOINT` checks for a pqfs mount before calling `fusermount3 -u`. It refuses unrelated or stacked mounts. Close open files first. You can also use it to detach a disconnected pqfs mount after a worker crash.
- `pqfs info [KEY] CONTAINER` verifies the live snapshot and reports file and directory counts, logical file bytes and container length. V5 reports database size and requires an unmounted volume for inspection. V2 through v4 include live chunk counts and ciphertext bytes. V3 and v4 add generation, index size, unpublished tail and estimated reclaimable bytes. The estimate counts superseded data, old indexes, alignment gaps and any unpublished tail. Actual savings depend on the new index size and filesystem allocation. For stable numbers, stop writes during inspection.

## Container versions and migration

Mounting preserves the existing format. To switch from a separate key to a single file, unmount and choose a new destination. This example works with v1, v2 and v3 sources.

```bash
./pqfs migrate --embed ~/.config/pqfs/demo.key ~/demo.pqfs ~/portable.pqfs
./pqfs check ~/portable.pqfs
./pqfs mount --read-only ~/portable.pqfs ~/pqfs-mnt
```

The conversion generates a new identity and prompts for a new passphrase. It re-encrypts live data so the old key cannot open the new file. V1 requires its snapshot in memory. V2 and v3 data are processed one chunk at a time. Migration and manual compaction refuse existing destinations and leave the source intact. Verify your files and backups before retiring the original. V5 requires a v5-capable binary. To move a v4 volume to v5, copy files between two mounted volumes and verify the new one before retiring the original.

To stay with separate keys, use `./pqfs migrate KEY SOURCE DEST` for v1 to v2 or `./pqfs compact KEY SOURCE DEST` for v2 to v3.

### Encrypted SQLite storage in v5

New portable containers and embedded-key migrations use v5. Opening an
older container preserves its version. V5 stores the database and SQLite
rollback journal inside the same file. The first 16 KiB holds two age
messages. Scrypt protects the hybrid identity at work factor 18. The
ML-KEM-768 + X25519 recipient protects a random 256-bit volume key.
The remaining 16 KiB records use AES-256-GCM with random nonces. Two
alternating authenticated roots identify live data and index records.
The engine syncs changed records before publishing the next root.

File names, file sizes, directories, BLOBs and journal contents are
encrypted. New files use 16 KiB BLOBs. Capacity grows in 1 MiB increments
with random padding. The format, key envelope, allocated size and update
timing remain visible. Comparing copies reveals changed locations. Capacity
can give clues about contents. Free space and padding are outside the live
integrity check. A damaged root can expose an earlier generation. Keep
backups and use disposable data.

**Capacity** is 64 GiB each for the SQLite database and rollback journal.
Metadata and SQLite overhead reduce usable space. Each file can reach
4 GiB logical size. When either database or journal first exceeds 256 MiB
at a checkpoint, pqfs automatically upgrades the encrypted v5 index.
Alpha.9 cannot open the upgraded container, even after it shrinks.
Back up the container and update every machine before growing it.
Opening and checking still read all live records. A mounted drive can report more host free space than
the database can use. Leave space for transactions, password changes and
compaction. SQLite reuses freed pages. Use `compact SOURCE DEST` to rebuild
a smaller copy with a fresh data key. Automatic journal compaction and
the explicit `--auto-compact` option apply only to v3 and v4.

Unmount before `check`, `info`, `compact` or `passwd` on v5. These commands
take the sidecar lock. A worker interruption can leave a pending rollback
journal. Preserve a copy, mount writable to allow SQLite recovery, unmount
and run `check`. A read-only mount cannot perform recovery. Changes that
fail during publication may require remounting before writes can resume.

### How v2 stores data

A single container starts with the v2 magic bytes, followed by independent age messages for 256 KiB chunks in sorted depth-first path order. The final age message holds a JSON index with names, sizes, ciphertext lengths and SHA-256 digests in chunk order. An eight-byte little-endian trailer gives the encrypted index length. The authenticated index binds each chunk to its position. Both mount and check verify the entire container one chunk at a time.

The mounted filesystem retains the index in memory. Reads decrypt the requested chunks. Updates re-encrypt changed chunks and the index, verify and copy unchanged ciphertext, then atomically publish a new container. Allow space for a second copy. Each commit still reads and writes data proportional to the container size. Large sequential writes may involve many commits. Extending a file allocates encrypted zero-filled chunks. Open unlinked files can retain the old container inode and buffer subsequent changes in memory until close.

V2 limits files to 4 GiB each and the serialized JSON index to 32 MiB. V1 keeps file contents in memory and rewrites a single age-encrypted JSON snapshot. Its 32 MiB serialized limit includes base64 and metadata, leaving under 24 MiB for raw data.

### Incremental storage in v3 and v4

Both versions retain the v2 chunk size, file limit and index limit. Each mutation appends changed chunks and a complete encrypted index containing chunk positions and a generation number. After syncing these bytes, pqfs writes and syncs a commit record in the alternate 4 KiB slot. A record contains the generation, index position and length plus a SHA-256 checksum for detecting torn writes. The encrypted index authenticates the generation and position. The checksum provides no protection against malicious replacement.

On open, pqfs selects the highest generation with a valid record checksum and verifies its index and all live chunks. A damaged slot can cause recovery of an older generation. Corrupt data referenced by the selected record fails verification. An unpublished tail is ignored and reclaimed on the next write. After a publication I/O error, writes and fsync return EIO until remount. Unmount, preserve a copy and check the volume before resuming.

**Watch free space.** Each commit appends data, including deletions. Old ciphertext and indexes remain recoverable with the key. Commit counters, record locations and growth reveal activity. To reclaim space, compact to a new path and verify that copy before switching. Compaction does not securely erase history in the original or in backups. Unmount before copying a journaled container because its commit slots change in place.

### Automatic compaction in v3 and v4

Writable v3 and v4 mounts compact automatically in both background and foreground mode. V1 and v2 are unchanged. To disable compaction for one mount, use the following command.

```bash
./pqfs mount --no-auto-compact ~/vault.pqfs ~/pqfs-mnt
```

The existing `--auto-compact` flag still works. With automatic compaction enabled, pqfs checks after each successful commit and compacts when at least 64 MiB and at least half of the container are reclaimable. It verifies the committed data, builds a private replacement in the same directory and atomically replaces the container. This pauses filesystem operations and requires room for the packed copy. Open unlinked files may keep the previous inode allocated until close. If compaction fails before replacement, the committed write remains intact and pqfs logs a warning and disables automatic compaction until remount.

## Reliability tests

Run `go test -race ./...` to check concurrent writes and run the storage tests without FUSE. These tests reopen the container after a simulated disk-full error, an oversized snapshot, and a child process killed during a partial temporary-file write.

After rebuilding, `bash smoke.sh` uses disposable data and requires FUSE, GNU `timeout` and about 70 MiB of free temporary space for the compaction test. It checks startup, error reporting, mount management and lock enforcement. It kills the daemon after a successful truncate and verifies the file after remounting. It also creates reclaimable v3 data with compaction disabled, then confirms that a normal remount reclaims space on the next commit.

Run `python3 portable_smoke.py` for interactive v5 testing through a pseudo-terminal and FUSE. It exercises hidden prompts, wrong passwords, mounted password-change refusal, compaction, standalone copying and migration. It uses disposable credentials and requires similar temporary space. Run `python3 portable_smoke.py --large` separately with at least 3 GiB of temporary space to write 2 GiB and verify the digest after a read-only remount.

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
- [go-fuse](https://pkg.go.dev/github.com/hanwen/go-fuse/v2/fs) exposes the mounted tree on Linux. Windows uses cgofuse and WinFsp. In v1 and v2 each mutation writes a private temporary file, syncs it, and atomically replaces the container. On Linux, a directory sync failure logs a durability warning after publication. A series of writes is not a single transaction.
- Only regular files and directories are supported. Names must be UTF-8 and nesting is limited to 128 levels. Linux permissions are fixed at 0600 for files and 0700 for directories on writable mounts. Windows uses a current-user access list. Timestamps, ownership changes, links, and extended attributes are not persisted.
- Use one local path in a trusted directory. Keep the adjacent .lock file in place. Avoid hard links, concurrent external modifications, and cloud sync during use. The lock coordinates pqfs mounts by path.
- File names and contents are encrypted at rest. Container size and update timing remain visible. V2 through v4 also expose format and message boundaries that can reveal file sizes. Comparing versions can reveal unchanged chunks. Plaintext can reach swap, crash dumps, or application caches. The host and mounting user must be trusted.
- age does not authenticate the sender or prevent rollback. Anyone with the recipient public key can construct a replacement. The check command verifies decryption and format, not provenance or freshness. This prototype has not undergone a security audit.

## License

Copyright (C) 2026 Jeff Aigner

pqfs is free software distributed under the [GNU General Public License,
version 3 only](LICENSE) (`GPL-3.0-only`). You may use pqfs commercially,
modify it and redistribute it under those terms. It comes with no warranty
to the extent permitted by law. Third-party components retain their own
licenses.

The project aims to remain open source and may offer paid support, services
or separate commercial licenses in the future. The GPL already allows
commercial use. No separate license is currently offered.

Contributors retain copyright in their work and submit it under
`GPL-3.0-only`. Contributions do not grant separate relicensing rights.
