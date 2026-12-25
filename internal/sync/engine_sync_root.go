package sync

import (
	"context"
	"errors"
	"fmt"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// errStoreOfAnotherFolder is a shared folder's store that is not known to be of
// the folder its parent gives it. What is missing there was never deleted here, so
// the store is rebuilt.
var errStoreOfAnotherFolder = errors.New("sync: this sync state is of another folder")

// resolveExpectedSyncRoot is the folder identity the engine works by: the one its
// store knows. A shared folder's engine syncs the folder its parent issues, and its
// store has to be of that one. A copy has the marker too, so there the marker alone
// does not say so.
func resolveExpectedSyncRoot(
	ctx context.Context,
	store *syncstore.SyncStore,
	tree *synctree.Root,
	parentIssued *synctree.RootIdentity,
) (syncdomain.ResolvedSyncRoot, error) {
	if parentIssued != nil {
		if err := syncdomain.ValidateExpectedSyncRootIdentity(tree, parentIssued, ""); err != nil {
			return syncdomain.ResolvedSyncRoot{}, err
		}
	}

	state, err := store.ReadObservationState(ctx)
	if err != nil {
		return syncdomain.ResolvedSyncRoot{}, fmt.Errorf("sync: reading recorded sync folder identity: %w", err)
	}
	if state.SyncRootIdentity != nil {
		recorded := *state.SyncRootIdentity
		err = syncdomain.ValidateExpectedSyncRootIdentity(tree, &recorded, errSyncRootRebindHint)
		switch {
		case err == nil && (parentIssued == nil || isMarkedFolder(recorded, *parentIssued)):
			return syncdomain.ResolvedSyncRoot{Expected: &recorded}, nil
		case parentIssued != nil:
			return syncdomain.ResolvedSyncRoot{}, errStoreOfAnotherFolder
		}

		return syncdomain.ResolvedSyncRoot{}, err
	}

	if !state.SyncRootRebind {
		synced, countErr := store.BaselineEntryCount(ctx)
		if countErr != nil {
			return syncdomain.ResolvedSyncRoot{}, fmt.Errorf("sync: counting synced items before binding the sync folder: %w", countErr)
		}
		if synced > 0 && parentIssued != nil {
			return syncdomain.ResolvedSyncRoot{}, errStoreOfAnotherFolder
		}
		if synced > 0 {
			// A state that already holds synced items but never recorded
			// its folder cannot prove the folder now at the sync path is
			// the one those items came from. Binding it silently would
			// accept exactly the unmounted or replaced folder this check
			// exists to refuse.
			return syncdomain.ResolvedSyncRoot{}, fmt.Errorf("%w: this sync state has no record of its sync folder; %s",
				syncdomain.ErrMountRootUnavailable, errSyncRootRebindHint)
		}
	}

	current, err := tree.RootIdentity()
	if err != nil {
		return syncdomain.ResolvedSyncRoot{}, fmt.Errorf("%w: %w", syncdomain.ErrMountRootUnavailable, err)
	}
	// A marker already on the folder belongs to a binding this state no
	// longer has (a reset-sync-state or rebind-root): the bind writes a new
	// one, so the stale token must not become the in-memory expectation.
	current.Token = ""

	return syncdomain.ResolvedSyncRoot{Expected: &current, BindPending: true}, nil
}

// errSyncRootRebindHint is appended to a primary-root mismatch so the user
// learns the one explicit way out.
const errSyncRootRebindHint = "if you moved or restored the sync folder on purpose, run " +
	"'onedrive-go drive rebind-root' to sync with the folder that is there now"

// isMarkedFolder reports whether found is the recorded folder, whatever its marker.
func isMarkedFolder(recorded, found synctree.RootIdentity) bool {
	recorded.Token = ""

	return synctree.SameFolder(recorded, found)
}
