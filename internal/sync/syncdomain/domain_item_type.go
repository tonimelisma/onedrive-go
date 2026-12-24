package syncdomain

// ResolveItemType is the type of the item an action works on, from the side
// its view names: OneDrive's, then the one here, then what a move here checks
// the entry against. A nil view is a file.
func ResolveItemType(view *PathView) ItemType {
	switch {
	case view == nil:
		return ItemTypeFile
	case view.Remote != nil:
		return view.Remote.ItemType
	case view.Local != nil:
		return view.Local.ItemType
	case view.Baseline != nil:
		return view.Baseline.ItemType
	default:
		return ItemTypeFile
	}
}
