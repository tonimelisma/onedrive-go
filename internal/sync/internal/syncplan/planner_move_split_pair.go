package syncplan

import (
	"log/slog"
	"slices"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// dropPairsAMoveSplits removes each record of two new items as one
// (pairsNewItems) that a folder move of the plan tears apart, with what the plan
// does in them. SQLite pairs a new item here with a new one on OneDrive by
// their path, but the folders above them can be two items: here p moved into x
// and a new p got a g, while OneDrive made a g in the p it still has. p's move
// on OneDrive carries its g to x/p/g and leaves the one here at p/g. Recorded as
// one, the folder here took the place of OneDrive's: a file made in it was
// uploaded into a folder that was not there, or, with p moved on OneDrive, went
// along into the moved folder's place. The next pass, with p moved, finds each at
// its own path and plans it as the new item it is. It logs each pair at Debug.
func dropPairsAMoveSplits(logger *slog.Logger, actions []syncdomain.Action) (kept, dropped []syncdomain.Action) {
	var split []string
	for i := range actions {
		if !pairsNewItems(&actions[i]) {
			continue
		}
		p := actions[i].Path
		here, there := carriedBy(actions, syncdomain.ActionLocalMove, p), carriedBy(actions, syncdomain.ActionRemoteMove, p)
		if here == there {
			continue
		}
		split = append(split, p)
		if logger != nil {
			logger.Debug("two new items at one path are in two folders and wait for the move of one",
				slog.String("path", p), slog.String("here_goes_to", here), slog.String("onedrive_goes_to", there))
		}
	}
	if len(split) == 0 {
		return actions, nil
	}

	kept = actions[:0:0]
	for i := range actions {
		if worksInAPair(&actions[i], split) {
			dropped = append(dropped, actions[i])
			continue
		}
		kept = append(kept, actions[i])
	}

	return kept, dropped
}

// pairsNewItems reports a record of an item here and one on OneDrive, neither
// synced before, as one item at the path both have.
func pairsNewItems(a *syncdomain.Action) bool {
	return a.Type == syncdomain.ActionBaselineUpdate && a.OldPath == "" && a.View != nil &&
		a.View.Baseline == nil && a.View.Local != nil && a.View.Remote != nil
}

// carriedBy is the path the nearest folder move of moveType above p takes the
// entry at p to, or p itself.
func carriedBy(actions []syncdomain.Action, moveType syncdomain.ActionType, p string) string {
	source, target := "", ""
	for i := range actions {
		a := &actions[i]
		if a.Type == moveType && a.OldPath != "" && strings.HasPrefix(p, a.OldPath+"/") && len(a.OldPath) > len(source) {
			source, target = a.OldPath, a.Path
		}
	}

	return target + strings.TrimPrefix(p, source)
}

// worksInAPair reports the record of a pair in split, and a create of an item
// inside one, by the path SQLite reconciled it at.
func worksInAPair(a *syncdomain.Action, split []string) bool {
	if _, isCreate := createSide(a); !isCreate && !pairsNewItems(a) {
		return false
	}

	return slices.ContainsFunc(split, func(p string) bool { return syncdomain.PathAtOrBelow(syncdomain.ActionViewPath(a), p) })
}
