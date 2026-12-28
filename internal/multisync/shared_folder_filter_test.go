package multisync

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	syncengine "github.com/tonimelisma/onedrive-go/internal/sync"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// syncIgnoring syncs with these patterns in ignored_paths, often enough to finish. It does
// not compare the sides as sync does, since a hidden file may be on one only.
func (s *sharedFolders) syncIgnoring(patterns ...string) {
	s.t.Helper()
	s.cfg.StandaloneMounts[0].ContentFilter.IgnoredPaths = patterns
	for range 3 {
		s.syncOnce(syncdomain.SyncBidirectional, syncengine.RunOptions{})
	}
}

// Validates: R-2.4.1, R-2.4.8
//
// A pattern with "/" is matched against the path from the drive root, in a shared folder as
// in any other. It hides nothing deeper in the shared folder that has the same name.
func TestRunOnce_APatternHidesOnlyItsOwnPathInASharedFolder(t *testing.T) {
	for name, pattern := range map[string]string{"a name": "Red/tmp", "a wildcard": "Red/t*", "any folder": "*/tmp"} {
		t.Run(name, func(t *testing.T) {
			s := newSyncedSharedFolders(t)
			s.write("Red/tmp", "red-hidden")
			s.write("Red/a/tmp", "red-mine")
			s.cloud.edit(func() {
				s.cloud.put(&friendsItem{id: "red-b", drive: redDrive, parent: "red", name: "b", folder: true})
				s.cloud.put(&friendsItem{drive: redDrive, parent: "red-b", name: "tmp", content: "of-red-b"})
			})

			s.syncIgnoring(pattern)

			assert.Equal(t, "a/ a/tmp=red-mine b/ b/tmp=of-red-b red.txt=of-red", s.cloud.tree("red"))
			assert.Equal(t, "Blue/ Blue/blue.txt=of-blue Red/ Red/a/ Red/a/tmp=red-mine Red/b/ Red/b/tmp=of-red-b "+
				"Red/red.txt=of-red Red/tmp=red-hidden docs/ docs/a.txt=own", s.here())
		})
	}
}

// Validates: R-2.4.1, R-2.4.18
//
// What a pattern hides in a shared folder changes with the filter, and when the folder is
// moved. What comes to be hidden is deleted on neither side, and neither is what is shown
// again: what is the same on both sides is synced, and of a file that changed meanwhile
// both versions stay, as in the drive's own folders.
func TestRunOnce_WhatComesAndGoesFromSightInASharedFolderStays(t *testing.T) {
	s := newSyncedSharedFolders(t)
	s.write("Red/tmp", "red-1")
	s.write("Red/a/tmp", "red-2")
	s.syncIgnoring()
	assert.Equal(t, "a/ a/tmp=red-2 red.txt=of-red tmp=red-1", s.cloud.tree("red"))

	s.syncIgnoring("Red/a", "docs/Red/tmp")
	assert.Equal(t, "a/ a/tmp=red-2 red.txt=of-red tmp=red-1", s.cloud.tree("red"))
	assert.Contains(t, s.here(), "Red/a/tmp=red-2 Red/red.txt=of-red Red/tmp=red-1")

	s.move("Red", "docs/Red") // which shows a and hides tmp
	s.syncIgnoring("Red/a", "docs/Red/tmp")
	assert.Equal(t, "a/ a/tmp=red-2 red.txt=of-red tmp=red-1", s.cloud.tree("red"))
	assert.Contains(t, s.here(), "docs/Red/a/tmp=red-2 docs/Red/red.txt=of-red docs/Red/tmp=red-1")

	s.write("docs/Red/a/tmp", "red-2-new")
	s.cloud.edit(func() {
		hidden := s.cloud.named("red", "tmp")
		hidden.content = "of-red-new"
		s.cloud.changed(hidden)
	})
	s.syncIgnoring("Red/a", "docs/Red/tmp")
	assert.Equal(t, "a/ a/tmp=red-2-new red.txt=of-red tmp=of-red-new", s.cloud.tree("red"))
	assert.Contains(t, s.here(), "docs/Red/tmp=red-1")

	s.syncIgnoring()
	const both = `a/ a/tmp=red-2-new red.txt=of-red tmp=of-red-new tmp\.conflict-[0-9-]+=red-1`
	assert.Regexp(t, "^"+both+"$", s.cloud.tree("red"))
	assert.Regexp(t, strings.NewReplacer("a/ a/", "docs/Red/a/ docs/Red/a/", " ", " docs/Red/").Replace(both), s.here())
}

// Validates: R-2.4.1, R-2.4.8
//
// The path from the drive root goes through every folder above the shared folder, another
// shared folder too.
func TestRunOnce_APatternFindsASharedFolderInAnother(t *testing.T) {
	s := newSyncedSharedFolders(t)
	s.move("Red", "Blue/Red")
	s.sync()
	s.write("Blue/Red/tmp", "red-hidden")
	s.write("Blue/Red/a/tmp", "red-mine")

	s.syncIgnoring("Blue/Red/tmp")

	assert.Equal(t, "a/ a/tmp=red-mine red.txt=of-red", s.cloud.tree("red"))
	assert.Contains(t, s.here(), "Blue/Red/tmp=red-hidden")
}
