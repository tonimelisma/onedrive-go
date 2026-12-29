# One path per folder

- Date: 2026-12-28
- Status: research record; it describes what was weighed then, not current behavior.
- Outcome: not built. Folders that share a file identity are told apart from the top down
  ([sync-decision.md](../design/sync-decision.md), Recognize).

## Question

With `follow_symlinks` a folder can be reached at several paths, its own and one for each
link that leads to it (a folder mounted a second time is the same). Sync has an item on
OneDrive for each, and must tell apart entries here that share one file identity. Would it
be simpler if a folder were synced at one path only?

## The rule tried

A folder is synced at its own path when it has one in the sync folder, else at one of the
links to it: the one it is synced at, else the first by name. The scan walks the tree
without the links first, then the links, and claims each folder by device and inode. A
folder that is synced at another path which still leads to it is left to that path.

## What it would remove and add

Code lines and conditions, counted without tests, comments and blank lines:

| Part | Lines | Conditions | |
|---|---|---|---|
| Top-down rules of the matcher | 101 | 34 | goes |
| `FolderIDAt` | 9 | 4 | goes |
| Preference for a folder's own path | 10 | 1 | goes, with its uses |
| `folderChain` | 38 | 9 | goes |
| `leadToOneFolder`, `isWatchedElsewhere` | 14 | 3 | goes |
| `leadsTo` | 8 | 3 | stays |
| `otherNames` | 8 | 1 | stays |
| `isElsewhere`, `syncedAs` | 35 | 10 | stays |

About 170 lines and 51 conditions go. 92 lines and 22 conditions come in one new file, and
about 35 lines of wiring: about 40 lines and 25 conditions fewer, before the two open
parts below. Hard-linked files, and links to single files, keep two names either way, so
the rules for files stay.

## Better

- What moves from the folder's own path to a link's, or back, is one move on OneDrive.
- Two links to one folder outside, and nested links, are stable.
- A folder renamed while a link to it breaks is right.

The matcher from before it worked from the top down was enough for 14 written scenarios.

## Worse

- The second place on OneDrive is lost, which `configuration.md` promises, and what is
  there goes stale. It stays only when it is explicitly let go. With the finding that it is
  kept, and no more, it is deleted once the link goes; when it was let go, removing the link
  downloads the stale copy.
- At the update itself, with the link gone or the folder renamed since the last sync, the
  second copy is deleted or taken over. A new generation of the store might cure that; it
  was not tried.
- Open: a link becomes the only path while OneDrive has an old copy at its name. The
  content goes to `a/l.conflict-…`, the name stays wrong after the folder is back, and
  nothing says why. Later edits do sync.
- Open: a folder's own path is ignored, and then no longer. Both sides get
  `c/x.conflict-…`; with an item per path the same steps end clean.
- `status` would have to list every further path of a folder.
- Where a filesystem gives two folders one number, one of them would not sync.

## Tests with the prototype

- `internal/multisync`, short: pass.
- `internal/sync`, short: 6 fail, 3 that state the second copy and 3 for the coarse way in
  which the prototype let it go.
- `internal/sync/internal/syncobserve`: 9 fail.
- `internal/sync/internal/syncdecide`, with the matcher of before: the written test of
  followed links and 11 random seeds fail.

Not measured: speed, macOS and FreeBSD, a long watch.

## Conclusion

It trades one set of cases for another, for about 40 lines, takes back documented
behavior, and adds a way to lose OneDrive's second copy at the update.
