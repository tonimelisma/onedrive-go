package cli

// known reports whether the view names an account.
func (v *accountView) known() bool {
	return v.Email != ""
}

// selectableForLogout reports whether the account has a saved login that a
// logout could end.
func (v *accountView) selectableForLogout() bool {
	return v.known() && v.SavedLoginReason == ""
}

func knownAccountViews(views []accountView) []accountView {
	known := make([]accountView, 0, len(views))
	for i := range views {
		if !views[i].known() {
			continue
		}
		known = append(known, views[i])
	}

	return known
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
