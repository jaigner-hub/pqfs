# Windows roadmap

Phase 1 is complete. Phase 2 is underway. Keep [AGENTS.md](AGENTS.md) as
the source of security, persistence and test requirements. Update this
document when a milestone ships or a compatibility assumption changes.

## Phase 1 — native storage CLI

- Implemented a pure-Go Windows build with no WinFsp, cgofuse or GUI imports.
  Key generation, v2/v3/v4 initialization, verification, info, compaction,
  migration and passphrase changes use the shared v1–v4 engine. The age
  hybrid identity, authenticated streams, layouts and journal rules are unchanged.
- Linux retains go-fuse, procfs, syslog, worker startup, signals and mount
  management. The first Windows build supported offline commands only.
- Platform files isolate console prompts, private creation, locking and
  publication. Windows uses Unicode console reads with echo disabled, a
  protected user DACL, nonblocking LockFileEx beyond the payload and a
  persistent sidecar for the container lock. Replacement handles allow
  delete sharing. After syncing and closing the temporary file, use
  FileRenameInfoEx with POSIX replacement semantics only for updates.
  Refuse publication errors without copying over or deleting the old file.
- Shared fileNode operations handle creation, reads, writes, truncation,
  rename and removal. The volume mutex covers mutation, save and undo.
  Callers of methods ending in Locked hold it through handle registration
  or attribute collection. Linux callbacks translate requests and manage
  FUSE inodes. Keep framework types out of shared code.
- Tests cover native permissions, blocked publication, competing locks,
  interrupted writes, recovery, unmounted operations and interactive
  console use. See AGENTS.md for repeatable Windows and WSL checks.

### Validation completed

Windows amd64 and Ubuntu under WSL2 passed build, tests, vet and race
checks. Live Linux tests covered both smoke scripts, 1,000 randomized
steps and ten crash rounds per v2/v3 format, and isolated tmpfs exhaustion.
Windows and WSL exchanged v2/v3 files and v4 containers. An additional
v4 test wrote a multi-chunk file via Linux FUSE, changed the passphrase
and compacted on Windows, then verified the result on Linux.

### Limits and remaining validation

Use trusted local NTFS paths. Windows and Linux may use independent locks
on the same underlying storage. Never access a live volume through WSL
and Windows simultaneously. File aliases and external modification are
outside the current model. The Windows rename requests write-through,
but there is no verified equivalent of Linux directory fsync here.
Test sudden power loss, disk exhaustion on an isolated volume, removable
media, older Windows versions and filesystem capabilities before expanding
support. Do not relax ACLs, locking or atomicity for unsupported media.

## Phase 2 - drive mounts and management

The Windows amd64 build with CGO_ENABLED=0 now uses cgofuse v1.6.0 and
the machine-registered WinFsp DLL. Only an explicit mount loads it.
The adapter checks required exports, requires WinFsp 2.x starting at 2.2,
and calls driver preflight before unlocking. WinFsp 2.2 was tested locally.
Other Windows builds retain storage-only support.

Completed explicit and automatic drive selection, verification under the
sidecar lock, current-user read access, callback write rejection and Ctrl+C
shutdown. Live tests covered v2 multi-chunk reads, blocked writes and v4
passphrase change refusal while mounted. An isolated process test checks
that offline storage leaves the WinFsp DLL unloaded.

Writable background mounts are now the default. Windows handles retain
entry identity after rename or replacement. The volume mutex protects
lookup, handle lifetime, mutation and rollback. The adapter translates Go
errors to cgofuse errors and rejects flushes after uncertain publication.
Writable v3/v4 mounts compact automatically unless `--no-auto-compact`
is supplied. Build with `.\build.ps1` or run `.\build.ps1 -Test`.

Live v4 testing covered Unicode directory creation, append, overwrite
across a chunk boundary, truncate, flush, copy, replacement, move, removal,
read-only remount and recovery after a forced exit following fsync. Linux
verified and compacted the Windows-written container.

Background workers receive the unlocked identity through an anonymous
pipe after prompting. An independent readiness pipe reports startup errors
or success after drive access. Per-user, per-session local named pipes
support status and unmount for both mount modes. A worker checks the drive
mapping and open handles before detaching. Idle unmount is opt-in and
retries busy drives. Status queries do not reset activity. Live Windows
tests exercised failed startup, duplicate lock refusal, busy handles,
explicit unmount and idle reset and expiry.

The user verified Explorer copy, deletion and persistence across remount.
Known limitations include exact-case lookup, Python directory enumeration
errors at an empty root, and no volume-wide read-only flag in the WinFsp
FUSE layer. Next test disk exhaustion, clean machines without WinFsp, and multiple user sessions.

### Architecture and remaining work

1. Keep one storage implementation. Introduce an application layer for
   volume sessions, structured stats, commands, cancellation, lock ownership,
   activity tracking and closing. Inject prompts using promptFunc. Split
   these services out of package main as additional frontends arrive.
   CLI formatting, GUI presentation and OS handles belong in adapters.
2. Maintain a Windows-only mount adapter with WinFsp and cgofuse. Prefer
   CGO_ENABLED=0. On an explicit mount request, check for a trusted
   installation of the correct architecture, supported runtime version,
   driver and required exports. Load from a trusted installation path.
   Avoid DLL loading during package initialization. If an upstream binding
   cannot defer loading, isolate it in a mount-only worker. Never send
   secrets through arguments, environment variables, logs or temporary files.
3. Missing or incompatible runtimes should produce actionable install or
   upgrade instructions with the [official download](https://winfsp.dev/rel/).
   Test missing, stale, wrong-architecture and working installations. In
   every case CLI, GUI startup and unmounted operations must remain usable.
4. Support automatic and manual drive letters. Test collisions, case and
   reserved-name handling, open handles, read-only enforcement in both
   adapter and engine, readiness, recovery and safe unmount. Never silently
   rename entries to fit Windows rules. Preserve Linux behavior.

## Phase 2D validation and Phase 3 manager preview

Windows stress tests passed for v2, v3 and v4 with 900 randomized operations,
concurrent writes, large extensions, sharing checks, nine worker interruptions,
remount comparisons and Linux verification. Background cycles and idle
handling with an open file passed. Desktop shell root handles are exempt
from busy checks because Explorer watches persist. Other root opens by that
shell process cannot be distinguished. Process termination does not simulate
power loss. Isolated disk exhaustion tests remain outstanding.

The optional x64 GUI uses native Win32 dialogs, a tray icon and a per-session
user-restricted selection pipe. It reuses the CLI storage and worker routines.
The v4 preview supports creation, verification, passphrase changes, drive
selection, idle and read-only options, listing and unmounting. Exit leaves
independent workers running. Alpha 5 adds Open for the selected mounted
drive and checks the device and worker before launching Explorer.
Alpha 6 fixes the Windows launch error by using os/exec to supply the
standard handles. Add PQFS_TEST_EXPLORER=1 to the live native panel test
on an Explorer desktop to launch, verify and close the disposable drive window.
That opt-in test runs the panel on the interactive desktop. Other panel
tests continue to use a private desktop.
Private desktop tests covered prompts, cancellation,
verification and live read-only mount and detach. The user confirmed both writable
and read-only GUI mounts. The manager now supports optional per-user
Explorer registration with --register and --unregister. Alpha 7 handles
first launch and forwarded paths by opening the current mount or prompting
for a v4 passphrase and opening a new automatic drive after readiness.
Browse remains selection-only. The tray menu supports
per-drive unmount. Tests covered disposable registry keys, menu commands
and second-instance activation with spaces in the path. Check actual
Explorer double-clicks, tray interaction and scaling on a desktop.
The user confirmed Explorer double-click activation after registration.

The GUI now reuses the authenticated storage report and manual compaction
for v4. Compaction locks the unmounted source and requires an exclusive
destination. Tests exercised the information dialog, reopened both files,
and checked lock conflicts, failed authentication and destination collisions.
Next work includes migration, separate-key management, automatic drive
refresh and coordinated shutdown with an unmount-all option.

## Native GUI and driverless browser

- Handle double-clicks on .pqfs files through one per-user application
  instance. Forward validated paths only through user-restricted IPC.
  Use native passphrase dialogs and a tray list of mounted containers.
- Expose creation, verification, compaction, migration, key management,
  password changes, read-only mounting and drive selection. Support
  automatic locking with configurable idle timeouts. Release the volume
  mutex before unmounting. Report busy volumes and retry safely. Keep
  locks until shutdown completes and handles close.
- Provide a built-in browser usable without WinFsp, installation or
  administrator privileges, including from compatible removable media.
  Browse, import and export files and directories, create, rename and
  delete entries, and manage containers and keys through shared services.
  Validate every export path and collision before writing. Stream data
  directly to the requested destination without plaintext staging.

## V5 portable storage

The CLI and manager now create v5 by default. Embedded-key migrations
also produce v5. The CLI supports explicit legacy creation with init --v4.
Older formats remain readable and writable. Alpha.8 cannot open v5.
Use matching binaries and exit older tray managers before opening v5 files.

The [SQLite engine](internal/sqlitev5) uses modernc.org/sqlite v1.64.0
with CGO disabled. Both mount adapters share the verified namespace,
locking and mutation paths. Encrypted SQLite pages and the rollback journal
share one file. Database and journal capacity are each limited to 64 GiB.
The shared v5 engine upgrades the encrypted root when either exceeds
256 MiB at a checkpoint. Upgrade all readers before crossing that boundary.
Alpha.9 rejects upgraded roots. Individual files retain the 4 GiB limit.
The 16 KiB BLOB default follows the [storage benchmarks](V5_PLAN.md).
Check, info, compaction and password changes require unmounted v5 files.
Manual compaction rebuilds linked data using the same protected identity.
Test fixtures use a lower scrypt cost. CLI and manager creation use 18.

Windows foreground and background smoke tests passed for v5, including
read-only access, busy refusal, idle detach, fsync followed by worker
termination, Linux verification and opening a Linux-compacted copy.
Test real power loss and isolated disk exhaustion before wider deployment.
Review all SQLite dependency notices and corresponding source before
packaging a release.

## Distribution and licensing

[v0.1.0-alpha.7](https://github.com/jaigner-hub/pqfs/releases/tag/v0.1.0-alpha.7)
is the first public Windows x64 prerelease. Both Windows executables are
unsigned. The CLI ships with the manager in both binary packages.

| Published artifact | Scope |
| --- | --- |
| pqfs-source.zip | Release source, build scripts and Go dependency sources |
| SHA256SUMS.txt | SHA-256 digests for all three packages |
| pqfs-portable-x64.zip | Portable app and CLI, optional installed runtime for mounting |
| pqfs-setup-x64.exe | Windows x64 prerelease with bundled WinFsp 2.2 and optional shell integration |

The [upstream license](https://github.com/winfsp/winfsp/blob/master/License.txt)
uses GPLv3 with a conditional FLOSS exception covering DLL linking and
redistribution of unmodified official installer binaries. The exception
requires a qualifying project license, attribution and repository link in
the UI and user documentation, and restricts linking or distributing with
proprietary software. Commercial licensing is also available.

WinFsp - Windows File System Proxy, Copyright (C) Bill Zissimopoulos.
[WinFsp repository](https://github.com/winfsp/winfsp).

**Project license selected.** pqfs uses [GPL-3.0-only](LICENSE). Include
the license and notices with each distribution and provide corresponding
source for the exact binaries, including build and installation scripts,
in accordance with GPLv3 section 6.

Paid support and services fit the open-source plan. Before offering separate
commercial terms, verify rights to every included contribution and dependency.
Obtain any additional permissions needed, including for WinFsp.

The Inno Setup 7 preview targets the FLOSS exception in the
[2.2 license](https://github.com/winfsp/winfsp/blob/v2.2/License.txt).
package.ps1 checks the official unmodified winfsp-2.2.26323.msi digest
and NAVIMATICS LLC signature before embedding. Setup checks the extracted
digest before launching Windows Installer with consent. It checks the DLL
file version only. Mount still validates the runtime. Uninstall leaves
the shared driver alone. Login startup remains future work.

Alpha 8 preselects Explorer association and, when needed, WinFsp on
each setup run. Both can be deselected. The smoke test simulates a
missing runtime to check defaults and opt-out before testing local detection.

Run installer_smoke.ps1 after packaging. Its test build skips Explorer,
Start menu and uninstall registration and never launches the driver MSI.
Local tests covered MSI extraction, 2.2 reuse, reinstall and uninstall
with disposable keys and containers. Test missing and stale runtimes,
UAC, cancellation, reboot, and shell integration on clean VMs. Before
publishing, review notices and corresponding source for the exact release.

### Explorer busy reports

The installed alpha reported an intermittent file handle opened by desktop
Explorer. Its lifetime and cause remain unresolved. Alpha 2 workers report
whether only desktop Explorer blocks detach. Updated clients retry every
250 ms for up to six seconds in that case and one second otherwise, checking
the device each time. Older workers retain the shorter retry window.
Tests simulate delayed release, persistent handles and mixed openers.
Retest after upgrading and remounting. Only shell root handles are ignored.

Alpha 2 still hit this refusal. A later Explorer snapshot showed only
root handles. Alpha 3 enables WinFsp FlushOnCleanup to distinguish cleanup
from final release. A live read-only file mapping reproduced a delayed
release after handle closure. This does not establish the cause on the
reported drive. Keep mapped files pinned and busy until Release.

Alpha 3 confirmed pending release on the affected mount. A disposable
mapping with a page read stayed pending for seven seconds after unmapping.
A zero-access open and close cleared the delay. A metadata-only pass on
the affected drive also allowed normal unmount and worker exit.
Alpha 4 retries cleanup on manual detach for up to eight matching desktop
Explorer files per attempt using the original device outside the mutex.
Renamed paths that no longer match are skipped. Active mappings, other
openers and missing Release callbacks still block detach. Idle detach
does not reopen files. Live tests exercise both active and unmapped views.
