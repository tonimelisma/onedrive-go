package syncfixture

import (
	"path"
	"strings"
)

// SyncHistory is one history of a synced tree (SyncHistories has the notation).
//
// What must hold has three kinds. Data safety, for every history: the content
// of Keep and Want is on a side at every moment, and on both at the end, and
// the syncs settle with equal sides. A product choice, named in Choices
// (SyncHistoryChoices): where Want puts the content, and which items Same and
// Different say it is. An accident of today's planner, named in Accidents
// (SyncHistoryAccidents), is written down and not checked.
type SyncHistory struct {
	Name string `json:"name"`
	// Sources are the fixes the history comes from: "<commit> <test>".
	Sources []string `json:"sources"`
	// Needs are the filesystem's traits the history depends on: birth-times,
	// no-birth-times or folds-case.
	Needs []string `json:"needs,omitempty"`
	Start string   `json:"start"`
	Steps []string `json:"steps"`
	// Want is the tree both sides end with; empty where no fix stated one.
	Want string `json:"want,omitempty"`
	// Holds are the entries one side ends with where the sides cannot be
	// equal: "<side>: <entry>".
	Holds []string `json:"holds,omitempty"`
	// Keep is the content that must survive, where Want does not say it.
	Keep []string `json:"keep,omitempty"`
	// Gone are the start's entries that a side deleted and the other left as
	// they were: the content of a file, the path of a folder ("x/").
	Gone []string `json:"gone,omitempty"`
	// Same are the OneDrive items that stay what they were: "<path>><path at
	// the end>". Different are the paths whose item is another one.
	Same      string   `json:"same,omitempty"`
	Different string   `json:"different,omitempty"`
	Choices   []string `json:"choices,omitempty"`
	Accidents []string `json:"accidents,omitempty"`
	// RenameClashes has OneDrive's user rename an item whose name differs
	// from another's here in case only, once the syncs have nothing else to do.
	RenameClashes bool `json:"rename_clashes,omitempty"`
	// RefuseEachCreate says the history also holds when OneDrive refuses any
	// one create once.
	RefuseEachCreate bool `json:"refuse_each_create,omitempty"`
	// Unsettled says the sides stay different until the user acts.
	Unsettled bool   `json:"unsettled,omitempty"`
	Note      string `json:"note,omitempty"`
}

// SyncHistoryChoices is what each product choice named in SyncHistories says.
func SyncHistoryChoices() map[string]string {
	return map[string]string{
		"mirror":                    "what one side alone changed, the other side gets",
		"compose":                   "two different changes to one item, a move and an edit or two moves of different folders above it, both hold",
		"same-item":                 "a move here is a move on OneDrive, so the item keeps its sharing links and versions",
		"onedrive-place":            "when both sides moved an item, it goes where OneDrive has it",
		"onedrive-nesting":          "when the sides moved two folders into each other, OneDrive's move stands and the one here is undone",
		"onedrive-keeps-name":       "of two things at one name, OneDrive's keeps the name and the one here becomes a conflict copy",
		"move-over-respelling":      "a move here stands against a rename on OneDrive that changes only the case",
		"move-over-delete":          "an item one side moved and the other deleted stays",
		"edit-over-delete":          "a file edited here and deleted on OneDrive is made there again",
		"delete-stays":              "a file deleted below a folder both sides moved stays deleted",
		"used-folder-stays":         "a folder one side deleted stays when the other put something in it",
		"deleted-folder-only-new":   "such a folder holds only what the other side put in it",
		"deleted-folder-kept-whole": "such a folder keeps its old files too, in a conflict copy",
		"follow-folder":             "what is made in a folder goes where that folder goes, not to the folder at its old path",
		"folders-merge":             "two folders that end at one path become one",
		"empty-folder-gives-way":    "a new folder with nothing left in it goes when a synced folder comes to its path",
		"empty-folder-kept-aside":   "a new folder with nothing left in it is kept as a conflict copy",
		"folder-with-content-aside": "a new folder with something in it becomes a conflict copy when a synced folder comes to its path",
		"remade-is-same":            "a folder made again under its old name, in any case, is the folder it was",
		"birth-time-proof":          "a file moved and edited here is the item it was only when its birth time proves it",
		"hard-links-separate":       "each name of a hard-linked file is a file of its own, and keeps its item when renamed",
		"own-name-is-new-file":      "a name the user gave the old version of a file that sync has replaced is a new file",
		"clash-waits":               "two names OneDrive takes for one are reported, and what depends on them waits for the user's rename",
		"no-local-copy":             "sync keeps no copy here of what it deletes or replaces",
	}
}

// SyncHistoryAccidents is what each accident named in SyncHistories says.
func SyncHistoryAccidents() map[string]string {
	return map[string]string{
		"one-sync":              "one sync finishes it",
		"no-transfer":           "nothing is uploaded or downloaded again",
		"one-upload":            "one upload",
		"one-download":          "one download",
		"no-onedrive-moves":     "nothing is moved on OneDrive",
		"one-conflict-copy":     "the conflict copy's name carries one conflict mark",
		"new-item-allowed":      "the item may be uploaded anew instead of moved",
		"empty-folder-left":     "an empty folder is made again at a path both sides left",
		"upload-session-closed": "the cut upload's session on OneDrive is closed",
	}
}

// SyncHistoryTree reads a tree in the notation of SyncHistories, as path to
// content, with the folders above every entry.
func SyncHistoryTree(entries string) map[string]string {
	tree := map[string]string{}
	for entry := range strings.FieldsSeq(entries) {
		name, content, given := strings.Cut(entry, "=")
		for dir := path.Dir(strings.TrimSuffix(name, "/")); dir != "."; dir = path.Dir(dir) {
			tree[dir] = ModelFolderSentinel
		}
		switch {
		case strings.HasSuffix(name, "/"):
			tree[strings.TrimSuffix(name, "/")] = ModelFolderSentinel
		case given:
			tree[name] = content
		default:
			tree[name] = name
		}
	}

	return tree
}
