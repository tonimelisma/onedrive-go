package syncdomain

// RetryWorkKey identifies semantic work that may be retried across replans.
// It intentionally stays smaller than a runtime action because retry_work
// persists only delayed obligations, not the executable action set.
//
// It is domain vocabulary rather than a persistence row: the runtime keys held
// work by it in memory, and it was declared beside the *Row types only because
// the store is what writes it down.
type RetryWorkKey struct {
	// Item is the item of the work in a plan by item, 0 otherwise. Work of an
	// item stays the same work when it, or a folder above it, gets another
	// name; Path and OldPath say where it is.
	Item       int64
	Path       string
	OldPath    string
	ActionType ActionType
}

// RetryWorkID is what makes two keys the same work, and what a map of work is
// keyed by.
type RetryWorkID struct{ key RetryWorkKey }

// ID is what the work is, wherever it is.
func (k RetryWorkKey) ID() RetryWorkID {
	if k.Item != 0 {
		k.Path, k.OldPath = "", ""
	}

	return RetryWorkID{key: k}
}

// retryWorkKey constructs the exact semantic identity for one retryable unit
// of work. All retry-state persistence and runtime reconciliation flows must
// derive identity through this helper family so OldPath-aware work stays exact.
func retryWorkKey(item int64, path string, oldPath string, actionType ActionType) RetryWorkKey {
	return RetryWorkKey{
		Item:       item,
		Path:       path,
		OldPath:    oldPath,
		ActionType: actionType,
	}
}

func RetryWorkKeyForAction(action *Action) RetryWorkKey {
	if action == nil {
		return RetryWorkKey{}
	}

	return retryWorkKey(action.Item, action.Path, action.OldPath, action.Type)
}

func RetryWorkKeyForCompletion(completion *ActionCompletion) RetryWorkKey {
	return retryWorkKey(completion.Item, completion.Path, completion.OldPath, completion.ActionType)
}
