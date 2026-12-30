# What identifies a mounted disk

Date: 2026-12-28

## Question

Another folder is at the place of a synced one when a disk is mounted or unmounted there. What
that a program can read of a folder tells it from the synced one, and from a folder that
the user deleted and made anew? The rule that came of it is R-6.2.15, described in
[sync-decision.md](../design/sync-decision.md) (Not seen is not gone).

## Method

Linux 6.18, real mounts in a mount namespace of their own (`unshare -m`): ext4 and XFS images on
loop devices, tmpfs, bind mounts, overlay and `/proc`. Each was mounted, unmounted, mounted again on another
loop device, and covered by another. Read with `statx` (`STATX_BTIME`, `STATX_ATTR_MOUNT_ROOT`,
`STATX_MNT_ID`) and `statfs`. macOS and FreeBSD were not run: what is said of them comes from
their sources and manuals.

## Measured

| What | Inode of the top | Birth time | Device number | Filesystem ID |
| --- | --- | --- | --- | --- |
| ext4, mounted again on another loop device | 2, the same | the same, whole seconds | 7:0, then 7:1 | the same |
| XFS, mounted again on another loop device | 128, the same | the same, nanoseconds | 7:0, then 7:1 | another: it contains the device number |
| A copy of the ext4 image | the same | the same | - | the same |
| tmpfs, mounted twice | 1 both times | another | - | - |
| Overlay | that of the upper folder, stable | that of the upper folder | - | - |
| `/proc` | - | none | - | - |

A dash is what was not noted.

- A folder of a tmpfs can have inode 2 like the top of the ext4 disk that was mounted on it. The birth
  time tells them apart.
- **The mount ID is given again.** Several mounts, one after the other, had the same one (84).
- **A bind mount has the device number and the filesystem ID of the folder below it.** The folder
  mounted had inode 4 with the bit `STATX_ATTR_MOUNT_ROOT`; unmounted, inode 3 without it. `rm` and
  `mkdir` of an ordinary folder gave inode 3, then 5, on the same device. Without the bit the two
  histories look the same, and one of them is a delete.
- A followed link to the mount point: inode 2, device 7:1, then the folder below with inode 12 on 7:0. Neither is the
  device of the folder that the link is in (0:42), so that comparison says "into another mount" both
  times, and the inode that the folder is another one. The folder around the one the link leads to
  says "no mount" of a link to a folder inside the disk, so it cannot tell that the disk went.
- A disk mounted again without the one mounted in it: the outer top kept inode and birth time, the
  inner place went from inode 2 to 12.
- A folder above the mount point renamed: it kept its inode and birth time, and the mount point in it had
  another folder (2, then 14).
- A disk mounted over a synced folder: inode 15, then 2 with the bit, then 15 again after it was unmounted.
- A descriptor opened before `umount -l` goes on showing the disk.
- One more `statx` for each folder costs nothing that can be measured: a tree of 2,001 folders and 22,000
  entries on tmpfs took 19 to 25 ms without it, and 19 to 21 ms with it.

## Read

- The Linux kernel sets `STATX_ATTR_MOUNT_ROOT` (`fs/stat.c`) since 5.8, for bind mounts too.
- SMB (Linux client): the birth time is the server's creation time. Without server inode numbers the client
  makes them up for each mount, and it can switch to that by itself. NFS: the inode is the server's file ID,
  and there is a birth time only if the server gives one. FUSE: a birth time only where the server answers `statx`.
- exFAT (Linux 6.12, `exfat_read_root`): the top folder gets the time of mounting as its birth time, and inode 1. The
  disk records none for it. Every other folder has the one of its entry on the disk. Not tried: the machine had no exFAT driver.
- FAT (`fat_read_root`, `fat_getattr`): the top folder has no birth time (zero), and inode 1.
- NTFS (`ntfs3`), HFS+ and f2fs: the top folder has the birth time that the disk records for it. HFS, UDF and ISO 9660 give none.
- FUSE programs such as `ntfs-3g` and `exfat-fuse` give one only where they answer `statx`, which libfuse passes on.
- macOS FAT (`msdosfs_denode.c`): that of the volume label, or 1980-01-01, the same at each mount. The source of its exFAT driver
  is not published, so what the top folder of an exFAT disk has there is not known.
- btrfs: the place of a subvolume that is not mounted, or was left out of a snapshot, is an empty folder with inode 2.
- FreeBSD (`vfs_getnewfsid`) and macOS (XNU, the same name) give filesystem IDs from a counter; FFS on FreeBSD takes
  its own from the disk unless it is taken already. macOS has `DIR_MNTSTATUS_MNTPOINT` for a mount point, and its creation
  time can be set by a program. No statement of Apple's was found on what stays the same from one mount to the next.

## Result

- The inode and the birth time stay when a disk is mounted again. The device number, the filesystem ID and the
  mount ID do not, or not on every filesystem, so none of them can say that a disk is the same.
- That another folder is there does not say why. One bit does: whether the synced folder, or the one
  that is there now, is the top of a mount, or is in another mount than the link to it. A mount ID answers
  that when both folders are read together (Linux 5.8), and the device numbers do, but for a bind mount, elsewhere.
- A filesystem that makes the number of its top folder up at each mount, as the documentation of the Linux SMB
  client allows, looks like another disk every time. That was not measured. Sync then waits for the user at each mount.
- The birth time that Linux makes up for the top of an exFAT disk is read as none. Two such disks at one place look like one.
- Nothing has to be kept of mounts besides that bit on the synced folder.

What this cannot tell apart is in [safety.md](../safety.md), Known gaps: a copy of a disk in its place, two disks without
birth times, and a bind mount on Linux before 5.8.
