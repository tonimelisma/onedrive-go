package syncdecide

import "github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"

// FolderIDAt is the ID on OneDrive of the folder that stands at a path here, empty when
// none is known there or OneDrive does not have it.
func (f *Foresight) FolderIDAt(path string) string {
	item, at := f.now.StandsHere(path)
	if item == nil || at != path || item.Type != syncdomain.ItemTypeFolder || item.Sides[OneDrive].Presence != Has {
		return ""
	}

	return item.Sides[OneDrive].Facts.ID
}
