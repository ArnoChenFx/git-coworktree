# Contributing

## Reflink tests

`internal/reflink` tests need real filesystems, so some of them skip until I set them up.

| Platform | Needs | Tests |
|---|---|---|
| macOS | Nothing, if `TMPDIR` is on APFS | File and directory clones |
| Linux | Loop mounts, set up below | File clones on XFS and btrfs, "unsupported" on ext4 and tmpfs |

Run them with:

```sh
go test -race ./internal/reflink
```

### macOS: APFS

The default `TMPDIR` is on APFS. The tests skip, naming the filesystem, when `TMPDIR` isn't.

### Linux: loop mounts

I need `xfsprogs`, `btrfs-progs` and `e2fsprogs` (which also ships `filefrag`). On Debian or Ubuntu:

```sh
sudo apt-get install xfsprogs btrfs-progs e2fsprogs
```

The images are sparse files, and `mkfs` writes to them as a regular user. `mount`, `chown` and `umount` need `sudo`. The `chown` hands each mount to me, so the tests run without root. 512 MiB is above the 300 MiB minimum that recent `mkfs.xfs` enforces.

```sh
base=$HOME/reflink-test
mkdir -p "$base"/{img,xfs,btrfs,ext4,tmpfs}

truncate -s 512M "$base"/img/{xfs,btrfs,ext4}.img
mkfs.xfs -q -m reflink=1 "$base/img/xfs.img"
mkfs.btrfs -q "$base/img/btrfs.img"
mkfs.ext4 -q -F "$base/img/ext4.img"

for fs in xfs btrfs ext4; do
	sudo mount -o loop "$base/img/$fs.img" "$base/$fs"
done
sudo mount -t tmpfs -o size=256m tmpfs "$base/tmpfs"

sudo chown "$(id -u):$(id -g)" "$base"/{xfs,btrfs,ext4,tmpfs}
```

Check that XFS has reflink on:

```sh
xfs_info "$base/xfs" | grep -o 'reflink=[01]'
```

The tests read two variables, each a list of directories separated like `PATH`. They skip a test whose variable is unset.

| Variable | Directories on | Checks |
|---|---|---|
| `COWORKTREE_TEST_REFLINK_DIRS` | Filesystems with reflink: XFS with `reflink=1`, btrfs | The clone has the same content, and `filefrag -v` marks both files' extents as shared. The shared-extent check is skipped when `filefrag` is missing. |
| `COWORKTREE_TEST_NOREFLINK_DIRS` | Filesystems without it: ext4, tmpfs | The clone fails with an "unsupported" error and leaves no file behind. |

```sh
export COWORKTREE_TEST_REFLINK_DIRS="$base/xfs:$base/btrfs"
export COWORKTREE_TEST_NOREFLINK_DIRS="$base/ext4:$base/tmpfs"
go test -race ./internal/reflink
```

Each test makes its own directory under the ones listed and removes it afterwards.

To tear down:

```sh
for fs in xfs btrfs ext4 tmpfs; do sudo umount "$base/$fs"; done
rm -rf "$base"
```
