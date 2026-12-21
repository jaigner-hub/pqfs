# pqfs

A small, experimental Linux filesystem in one encrypted file. Tested on Ubuntu under WSL2. Use disposable data while the format and implementation are under development.

## Try it

Use a Linux filesystem such as your WSL home directory. You need Go 1.26.12 or newer, FUSE 3 (`sudo apt install fuse3` on Ubuntu), and access to `/dev/fuse`. A local Go toolchain is available in this workspace.

```bash
export PATH="$PWD/.tools/go/bin:$PATH"
go build .
go test ./...
bash smoke.sh
```

Create a key and container once. Keep the secret key separate from the container and back it up securely. The key is an unencrypted age hybrid identity. Losing it means losing access.

```bash
mkdir -m 700 -p ~/.config/pqfs ~/pqfs-mnt
./pqfs keygen ~/.config/pqfs/demo.key
./pqfs init ~/.config/pqfs/demo.key ~/demo.pqfs
./pqfs mount ~/.config/pqfs/demo.key ~/demo.pqfs ~/pqfs-mnt
```

The mount runs in the foreground. In a second terminal in this project directory, try the following.

```bash
echo hello > ~/pqfs-mnt/greeting
cat ~/pqfs-mnt/greeting
fusermount3 -u ~/pqfs-mnt
./pqfs check ~/.config/pqfs/demo.key ~/demo.pqfs
```

Repeat just the mount command to reopen. Ctrl+C also requests unmount. Close open files and leave the mount directory first.

## Design and limits

- [age hybrid identities](https://pkg.go.dev/filippo.io/age#HybridIdentity) use ML-KEM-768 and X25519 together to protect the file key. The Go library handles authenticated payload encryption. No standalone age executable is needed.
- [go-fuse](https://pkg.go.dev/github.com/hanwen/go-fuse/v2/fs) exposes the decrypted tree in memory. Each mutation serializes a versioned JSON snapshot, encrypts to a temporary file, syncs it, and atomically replaces the container. A directory sync failure logs a durability warning after publication. A series of writes is not a single transaction.
- The serialized limit is 32 MiB including base64 and metadata, leaving under 24 MiB for raw files. Memory use can be several times that. Each write costs time proportional to the whole tree. The next design step for larger volumes is authenticated chunk storage with crash-consistent metadata.
- Only regular files and directories are supported. Names must be UTF-8 and nesting is limited to 128 levels. Permissions are fixed at 0600 and 0700. Timestamps, ownership changes, links, and extended attributes are not persisted.
- Use one local path in a trusted directory. Keep the adjacent .lock file in place. Avoid hard links, concurrent external modifications, and cloud sync during use. The lock coordinates pqfs mounts by path.
- File names and contents are encrypted at rest. Container size and update timing remain visible. Plaintext can reach swap, crash dumps, or application caches. The host and mounting user must be trusted.
- age does not authenticate the sender or prevent rollback. Anyone with the recipient public key can construct a replacement. The check command verifies decryption and format, not provenance or freshness. This prototype has not undergone a security audit.
