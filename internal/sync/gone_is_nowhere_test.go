package sync

import (
	"context"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncstoretest"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// goneIsNowhere is the OneDrive of a test engine, which holds each delete there against the disk:
// what sync takes for deleted here is nowhere in the sync folder. It goes by nothing but the
// numbers of the files and folders, so it knows nothing of how a scan comes to its answer. Where the
// disk does not say when a file was made, a number proves nothing, and it says nothing.
//
// Four things are there and are deleted on OneDrive all the same:
//   - a file that is another item as well: a hard link, or what a followed link leads to;
//   - what is in an ignored folder now that it was not in where sync last found it. The way there does
//     not matter. Where sync last found it need not be where it was last synced: an item that it found
//     out of reach in a folder goes with that folder, and is kept (R-6.2.14). So is one moved into a
//     synced folder just before that got the ignored name, but this check lets that pass;
//   - what is in a folder that was out of sight already when sync last found it, and still is
//     (docs/safety.md, Known gaps);
//   - what got a name that cannot go up, when a new one of its kind took its place (R-6.2.14).
type goneIsNowhere struct {
	ItemClient

	t   *testing.T
	eng *Engine
	// syncs counts the syncs that ended, and entries is what the last one left here.
	syncs   int
	entries map[synctree.FileIdentity]entryHere
	// synced are the entries that OneDrive had an item for then.
	synced map[synctree.FileIdentity]bool
}

// entryHere is a file or folder here, as a sync left it.
type entryHere struct {
	path string
	// hiddenSince is the first sync that did not go as far as to it, or none.
	hiddenSince int
	// known is the last sync that found it, or the folder it was in, and above are the folders that it
	// was in then.
	known int
	above []synctree.FileIdentity
	// isGivenUp says that it is in another folder now, in which sync does not look for it.
	isGivenUp bool
}

// numbers are the entries of the items that a condition holds for.
func (g *goneIsNowhere) numbers(ctx context.Context, where string, args ...any) map[synctree.FileIdentity]bool {
	g.t.Helper()
	rows, err := syncstoretest.RawDB(g.t, g.eng.store).QueryContext(context.WithoutCancel(ctx),
		`SELECT l_device, l_inode, l_birth FROM items WHERE l_has_identity AND `+where, args...)
	require.NoError(g.t, err)
	defer rows.Close()
	numbers := map[synctree.FileIdentity]bool{}
	for rows.Next() {
		var is synctree.FileIdentity
		require.NoError(g.t, rows.Scan(&is.Device, &is.Inode, &is.BirthTime))
		numbers[is] = true
	}
	require.NoError(g.t, rows.Err())

	return numbers
}

// look is what is here now, with what is remembered of each entry.
func (g *goneIsNowhere) look(ctx context.Context) map[synctree.FileIdentity]entryHere {
	g.t.Helper()
	inSight, away := g.numbers(ctx, `l_presence = 1 AND l_away IS NULL`), g.numbers(ctx, `l_presence = 1 AND l_away IS NOT NULL`)
	here, in := map[synctree.FileIdentity]entryHere{}, map[string][]synctree.FileIdentity{}
	root := g.eng.syncTree.Path()
	require.NoError(g.t, filepath.WalkDir(root, func(at string, _ fs.DirEntry, err error) error {
		rel, relErr := filepath.Rel(root, at)
		if err != nil || relErr != nil || rel == "." {
			return nil //nolint:nilerr // what cannot be read says nothing
		}
		found, err := g.eng.syncTree.IdentityNoFollow(rel)
		if err != nil || found.BirthTime == 0 {
			return nil //nolint:nilerr // what cannot be read says nothing
		}
		is := synctree.FileIdentity{Device: found.Device, Inode: found.Inode, BirthTime: found.BirthTime}
		above := in[filepath.Dir(rel)]
		in[rel] = append(slices.Clone(above), is)
		e, isOld := g.entries[is]
		e.path = rel
		isHidden := slices.ContainsFunc(in[rel], func(is synctree.FileIdentity) bool { return !inSight[is] })
		if !isHidden {
			e.hiddenSince = 0
		} else if e.hiddenSince == 0 {
			e.hiddenSince = g.syncs + 1
		}
		// Of a folder that it knows to be elsewhere, sync knows where all is that was in it.
		k := slices.IndexFunc(in[rel], func(is synctree.FileIdentity) bool { return away[is] })
		isWithIt := k == len(above) || k >= 0 && !slices.ContainsFunc(above[k:], func(folder synctree.FileIdentity) bool {
			return !slices.Contains(e.above, folder)
		})
		if !isOld || !isHidden || isWithIt {
			e.known, e.above, e.isGivenUp = g.syncs+1, above, false
		} else {
			e.isGivenUp = slices.ContainsFunc(above, func(folder synctree.FileIdentity) bool {
				return !slices.Contains(e.above, folder) && g.isNotLookedInto(here[folder], e.known)
			})
		}
		here[is] = e

		return nil
	}))

	return here
}

// isNotLookedInto reports whether a folder is ignored, or has been out of sight since a sync.
func (g *goneIsNowhere) isNotLookedInto(folder entryHere, sync int) bool {
	return folder.hiddenSince > 0 && folder.hiddenSince <= sync ||
		!syncdomain.NewContentFilter(g.eng.contentFilter).Visible(filepath.ToSlash(folder.path), syncdomain.ItemTypeFolder)
}

// RunOnce runs a sync, and remembers what it leaves.
func (te *testEngine) RunOnce(ctx context.Context, mode syncdomain.SyncMode, opts RunOptions) (*Report, error) {
	report, err := te.Engine.RunOnce(ctx, mode, opts)
	if g, isHeld := te.itemsClient.(*goneIsNowhere); isHeld {
		g.entries = g.look(ctx)
		g.synced = g.numbers(ctx, `r_presence = 1`)
		g.syncs++
	}

	return report, err
}

// DeleteItemIfMatch deletes an item on OneDrive, if what is in it is nowhere here.
func (g *goneIsNowhere) DeleteItemIfMatch(ctx context.Context, driveID driveid.ID, itemID, ifMatch string) error {
	assert.Empty(g.t, g.stillHere(ctx, itemID), "sync deletes on OneDrive what is here")

	return g.ItemClient.DeleteItemIfMatch(ctx, driveID, itemID, ifMatch) //nolint:wrapcheck // the engine gets what OneDrive says
}

// stillHere are the places here of what is missing here in an item, but for what may be there.
func (g *goneIsNowhere) stillHere(ctx context.Context, itemID string) (places []string) {
	g.t.Helper()
	const isIn = ` key IN (WITH RECURSIVE below(key) AS (SELECT key FROM items WHERE r_id = ?
		UNION SELECT i.key FROM items i JOIN below b ON i.r_parent = b.key WHERE i.r_presence = 1) SELECT key FROM below)`
	here, others := g.look(ctx), g.numbers(ctx, `l_presence = 1`)
	for is := range g.numbers(ctx, `l_presence = 2 AND`+isIn, itemID) {
		e, isHere := here[is]
		if _, isOld := g.entries[is]; !isHere || !isOld || e.isGivenUp || others[is] {
			continue
		}
		inPlace := g.numbers(ctx, `l_presence = 1 AND (l_parent, l_name, item_type) IN
			(SELECT l_parent, l_name, item_type FROM items WHERE l_presence = 2 AND l_inode = ? AND`+isIn+`)`, int64(is.Inode), itemID)
		maps.DeleteFunc(inPlace, func(is synctree.FileIdentity, _ bool) bool { return g.synced[is] })
		if len(inPlace) == 0 {
			places = append(places, e.path)
		}
	}

	return places
}

// The check finds what it is for: a synced file under a name that cannot go up, which the store
// takes for deleted. In an ignored folder it may be.
func TestGoneIsNowhere_FindsWhatIsHere(t *testing.T) {
	t.Parallel()

	for to, want := range map[string][]string{"a|b": {"a|b"}, ".x/f": nil} {
		t.Run(to, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			eng, root := newTestEngineInDirWith(t, t.Context(), remote.client(t), t.TempDir(), func(in *engineInputs) {
				in.ContentFilter = syncdomain.ContentFilterConfig{IgnoreDotfiles: true}
				in.hooks.interposeSyncTree = synctest.NewIdentityShim().Wrap
			})
			syncfixture.WriteLocalFile(t, root, "f", "of f")
			runScenarioPass(t, eng)
			require.NoError(t, os.Mkdir(filepath.Join(root, ".x"), 0o700))
			require.NoError(t, os.Rename(filepath.Join(root, "f"), filepath.Join(root, to)))
			var itemID string
			require.NoError(t, syncstoretest.RawDB(t, eng.store).QueryRowContext(t.Context(),
				`UPDATE items SET l_presence = 2 WHERE l_name = 'f' RETURNING r_id`).Scan(&itemID))

			held, isHeld := eng.itemsClient.(*goneIsNowhere)
			require.True(t, isHeld)
			assert.Equal(t, want, held.stillHere(t.Context(), itemID))
		})
	}
}
