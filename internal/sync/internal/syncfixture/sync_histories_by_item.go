package syncfixture

// SyncHistoryEnd is an end one of the decision by item's own choices gives a
// history, in place of the one its fix promised.
type SyncHistoryEnd struct {
	Choice, Want, Same string
	// Moot is the step of the history that has nothing to act on then.
	Moot string
}

const (
	choiceEmptyYields = "a new folder with nothing in it gives way"
	choiceTwoCases    = "one name in two cases, one from each side: one gets a conflict name"
	choiceOnlyNew     = "a deleted folder that got a new file comes back with only that file"
)

// SyncHistoryEndsByItem are those ends, by the history's name.
func SyncHistoryEndsByItem() map[string]SyncHistoryEnd {
	const renameX2 = "onedrive: mv X2 r1"

	return map[string]SyncHistoryEnd{
		"a folder moved back out of a new folder at its path that has nothing else in it": {
			Choice: choiceEmptyYields, Want: "x/xf.txt x/new.txt=new x/Q/qf.txt=Q/qf.txt", Same: "x/>x/ Q/>x/Q/",
		},
		"a file made here in a folder OneDrive replaced by a moved file": {
			Choice: choiceOnlyNew, Want: "archive=notes.txt archive.conflict-*/new.txt=new", Same: "notes.txt>archive",
		},
		"name clash: a file of a held move leaves its folder, which is deleted here": {
			Choice: choiceTwoCases, Want: "x2.conflict-*/keep.txt=x/keep.txt x/ r1/f=P/f z", Same: "P/f>r1/f x/>x2.conflict-*/",
		},
		"name clash on a volume that folds case: a file of a held move leaves its folder, which is deleted here": {
			Choice: choiceTwoCases, Want: "x2.conflict-*/keep.txt=x/keep.txt x/ r1/f=P/f z", Same: "P/f>r1/f x/>x2.conflict-*/",
		},
		"name clash: a file of a held move leaves its folder, another takes its path on OneDrive": {
			Choice: choiceTwoCases, Want: "x2.conflict-*/keep.txt=x/keep.txt x/ r1/f=P/f P/f=z", Same: "P/f>r1/f z>P/f",
		},
		"name clash: another file takes the path here and moves into the held folder on OneDrive": {
			Choice: choiceEmptyYields, Moot: renameX2,
			Want: "x2/keep.txt=x/keep.txt x2/z=z x/f=P/f P/", Same: "P/f>x/f z>x2/z",
		},
		"name clash: a file made on OneDrive in the held folder, one of the same name here in the new one": {
			Choice: choiceEmptyYields, Moot: "onedrive: rm X2",
			Want: "x2/keep.txt=x/keep.txt x2/g=online x/g=here x/f/c.txt=f/c.txt", Same: "x/>x2/",
		},
		"name clash: a file edited in the new folder here and moved into the held one on OneDrive": {
			Choice: choiceEmptyYields, Moot: renameX2, Want: "P/ x/ x2/f=edited z", Same: "P/f>x2/f",
		},
		"name clash on a volume that folds case: a file edited in the new folder here and moved into the held one on OneDrive": {
			Choice: choiceEmptyYields, Moot: renameX2, Want: "P/ x/ x2/f=edited z", Same: "P/f>x2/f",
		},
		"a folder replaced by a file here, another moved onto its path on OneDrive": {
			Choice: "none needed: the past fix left an empty folder behind, which OneDrive had moved away",
			Want:   "moved-a.txt=d/a.txt e/b.txt=new-b e.conflict-*=file-e", Same: "d/>e/",
		},
	}
}
