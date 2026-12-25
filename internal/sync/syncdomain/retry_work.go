package syncdomain

// RetryWorkKey is what makes two pieces of work the same: what is done, to
// which item. Work stays the same when its item, or a folder above it, gets
// another name.
type RetryWorkKey struct {
	Item       int64
	ActionType ActionType
}

// RetryWork is work that may be retried, across plans too, and where its item
// was when it was last planned or tried.
type RetryWork struct {
	Item       int64
	Path       string
	OldPath    string
	ActionType ActionType
}

// Key is what the work is, wherever it is.
func (w RetryWork) Key() RetryWorkKey {
	return RetryWorkKey{Item: w.Item, ActionType: w.ActionType}
}

func RetryWorkForAction(action *Action) RetryWork {
	return RetryWork{Item: action.Item, Path: action.Path, OldPath: action.OldPath, ActionType: action.Type}
}

func RetryWorkForCompletion(completion *ActionCompletion) RetryWork {
	return RetryWork{
		Item: completion.Item, Path: completion.Path, OldPath: completion.OldPath, ActionType: completion.ActionType,
	}
}
