package sync

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/text/unicode/norm"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// nameOf258Bytes is a name of 86 letters, three bytes each: too long for a disk that takes
// 255 bytes, as those of Linux do, and not for one that takes 255 letters, as APFS does.
func nameOf258Bytes() string { return strings.Repeat("日", 86) }

// diskHolds reports whether the disk of the tests can hold a file of that name.
func diskHolds(t *testing.T, name string) bool {
	t.Helper()
	err := os.WriteFile(filepath.Join(t.TempDir(), name), nil, 0o600)
	if err != nil {
		require.ErrorIs(t, err, syscall.ENAMETOOLONG)
	}
	return err == nil
}

// Validates: R-5.2.5, R-2.4.15, R-2.11.11
//
// A file whose name is so long that no name made from it by adding to it fits on the disk
// syncs as any other: it comes from OneDrive, changes on each side, moves to such a name on
// each side, changes on both at once, and goes.
func TestRunOnce_AFileWithTheLongestNameSyncsAsAnyOther(t *testing.T) {
	t.Parallel()

	const keep = "keep"
	names := map[string]string{
		"247 bytes":                    strings.Repeat("a", 243) + ".txt",
		"248 bytes":                    strings.Repeat("a", 244) + ".txt",
		"255 bytes":                    strings.Repeat("a", 251) + ".txt",
		"255 bytes, no extension":      strings.Repeat("a", 255),
		"255 bytes, two to a letter":   strings.Repeat("é", 125) + "a.txt",
		"255 bytes, three to a letter": strings.Repeat("日", 83) + "ab.txt",
		"254 bytes, four to a letter":  strings.Repeat("😀", 62) + "ab.txt",
		"255 bytes, all but one of them the extension, with a space at every other": "a." + strings.Repeat("b ", 126) + "b",
		"255 bytes, all but one of them the extension, the other way round":         "a." + strings.Repeat(" b", 126) + "b",
	}
	if diskHolds(t, nameOf258Bytes()) {
		names["258 bytes, on a disk that counts letters"] = nameOf258Bytes()
	}
	for kind, name := range names {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			remote.putFileAt(t, keep, keep)
			remote.putFileAt(t, name, "one")
			eng, root := newTestEngineInDir(t, t.Context(), remote.client(t), t.TempDir())
			at := func(name string) string { return filepath.Join(root, name) }
			requireBoth := func(what string, want map[string]string) {
				t.Helper()
				want[keep] = keep
				runScenarioPassTwice(t, eng)
				require.Equal(t, want, harnessLocalTree(t, root), "%s: here", what)
				require.Equal(t, want, remote.tree(), "%s: OneDrive", what)
			}
			requireBoth("downloaded", map[string]string{name: "one"})
			remote.putFileAt(t, name, "edited on OneDrive")
			requireBoth("edited on OneDrive", map[string]string{name: "edited on OneDrive"})
			syncfixture.WriteLocalFile(t, root, name, "edited here")
			requireBoth("edited here", map[string]string{name: "edited here"})

			other := "X" + name[1:]
			if name[0] >= 0x80 {
				other = "X" + strings.TrimPrefix(name, string([]rune(name)[:1]))
			}
			remote.moveAt(t, name, other)
			requireBoth("moved on OneDrive", map[string]string{other: "edited here"})
			require.NoError(t, os.Rename(at(other), at(name)))
			requireBoth("moved here", map[string]string{name: "edited here"})

			remote.putFileAt(t, name, "of OneDrive")
			syncfixture.WriteLocalFile(t, root, name, "of this computer")
			runScenarioPassTwice(t, eng)
			tree := harnessLocalTree(t, root)
			require.Equal(t, tree, remote.tree(), "edited on both sides")
			require.Len(t, tree, 3)
			assert.Equal(t, "of OneDrive", tree[name])
			for copied, content := range tree {
				if copied != name && copied != keep {
					assert.Contains(t, copied, syncdomain.ConflictMark)
					assert.Equal(t, "of this computer", content)
					remote.deleteAt(t, copied)
				}
			}
			requireBoth("the copy deleted on OneDrive", map[string]string{name: "of OneDrive"})
			require.NoError(t, os.Remove(at(name)))
			requireBoth("deleted here", map[string]string{})
		})
	}
}

// Validates: R-2.13.2, R-5.2.5
//
// A name that fits on the disk as it is spelled there, and not in the NFC form it is
// stored under, belongs to a file that is there all the same: it goes up, and an edit after it.
func TestRunOnce_AFileWhoseStoredNameIsTooLongForTheDiskGoesUp(t *testing.T) {
	t.Parallel()
	syncfixture.SkipUnlessByteExactNames(t)

	here := strings.Repeat("\u0958", 85) // 255 bytes, and 510 in NFC
	stored := norm.NFC.String(here)
	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	eng, root := newTestEngineInDir(t, t.Context(), remote.client(t), t.TempDir())
	for _, content := range []string{"one", "two, edited"} {
		syncfixture.WriteLocalFile(t, root, here, content)
		runScenarioPassTwice(t, eng)
		require.Equal(t, map[string]string{stored: content}, remote.tree())
		require.Equal(t, map[string]string{here: content}, harnessLocalTree(t, root))
	}
}

// Validates: R-2.11.8
//
// A OneDrive file whose own name the disk cannot hold is still reported so, and stays there.
func TestRunOnce_AFileWhoseOwnNameTheDiskCannotHoldIsReported(t *testing.T) {
	t.Parallel()

	name := nameOf258Bytes()
	if diskHolds(t, name) {
		name = strings.Repeat("日", 256)
	}
	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.putFileAt(t, name, "one")
	eng, root := newTestEngineInDir(t, t.Context(), remote.client(t), t.TempDir())
	report, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err)
	require.Equal(t, 1, report.Failed)
	require.ErrorIs(t, report.Errors[0], syscall.ENAMETOOLONG)
	assert.Empty(t, harnessLocalTree(t, root))
	assert.Equal(t, map[string]string{name: "one"}, remote.tree())
}
