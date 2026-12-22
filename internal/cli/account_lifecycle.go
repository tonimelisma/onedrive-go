package cli

// selectableForLogout reports whether the account has a saved login that a
// logout could end.
func (v *accountView) selectableForLogout() bool {
	return v.SavedLoginReason == ""
}

func logoutSelectableAccountViews(views []accountView) []accountView {
	selectable := make([]accountView, 0, len(views))
	for i := range views {
		if !views[i].selectableForLogout() {
			continue
		}
		selectable = append(selectable, views[i])
	}

	return selectable
}
