package syncobserve

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// ---------------------------------------------------------------------------
// §7: Observer Edge Cases
// ---------------------------------------------------------------------------

// TestRacilyClean_SameSecondDetection validates that files modified in
// the same second as the scan start are not trusted by the mtime+size
// fast path. The racily-clean guard forces a hash check.
func TestRacilyClean_SameSecondDetection(t *testing.T) {
	syncRoot := t.TempDir()

	content := "original content"
	filePath := filepath.Join(syncRoot, "racily-clean.txt")
	syncfixture.WriteTestFile(t, syncRoot, "racily-clean.txt", content)

	hash := hashContent(t, content)

	// Set the baseline with mtime very close to "now" (within 1 second).
	info, err := os.Stat(filePath)
	require.NoError(t, err)

	baseline := syncfixture.BaselineWith(&syncdomain.BaselineEntry{
		Path:           "racily-clean.txt",
		ItemType:       syncdomain.ItemTypeFile,
		LocalHash:      hash,
		LocalSize:      info.Size(),
		LocalSizeKnown: true,
		LocalMtime:     info.ModTime().UnixNano(),
	})

	obs := NewLocalObserver(&LocalObserverInputs{Baseline: baseline, Logger: synctest.TestLogger(t)})

	// Immediately scan — the file's mtime is within 1 second of now.
	result, err := obs.FullScan(t.Context(), syncfixture.MustOpenSyncTree(t, syncRoot))
	require.NoError(t, err)

	// The file is UNCHANGED, but the racily-clean guard forces a hash check.
	// Since the hash matches, no change event should be emitted.
	assert.Nil(t, syncfixture.FindEvent(result.Events, "racily-clean.txt"),
		"a racily-clean file with matching hash is not a change")
}

// TestMtimeChangeWithoutContentChange validates that when a file's mtime
// differs from baseline but the hash matches, no change
// is emitted (content didn't actually change).
func TestMtimeChangeWithoutContentChange(t *testing.T) {
	syncRoot := t.TempDir()

	content := "unchanged content"
	syncfixture.WriteTestFile(t, syncRoot, "touched.txt", content)

	hash := hashContent(t, content)
	filePath := filepath.Join(syncRoot, "touched.txt")

	info, err := os.Stat(filePath)
	require.NoError(t, err)

	// Create baseline with a DIFFERENT mtime but same hash.
	baseline := syncfixture.BaselineWith(&syncdomain.BaselineEntry{
		Path:           "touched.txt",
		ItemType:       syncdomain.ItemTypeFile,
		LocalHash:      hash,
		LocalSize:      info.Size(),
		LocalSizeKnown: true,
		LocalMtime:     info.ModTime().UnixNano() - 2*int64(time.Second), // 2 seconds earlier
	})

	obs := NewLocalObserver(&LocalObserverInputs{Baseline: baseline, Logger: synctest.TestLogger(t)})

	result, err := obs.FullScan(t.Context(), syncfixture.MustOpenSyncTree(t, syncRoot))
	require.NoError(t, err)

	// Mtime differs but hash matches → no event should be emitted.
	assert.Nil(t, syncfixture.FindEvent(result.Events, "touched.txt"),
		"an mtime change without a content change is not a change")
}

// TestDotfileStemExt validates filepath.Ext behavior on dotfiles.
// Go treats the entire ".bashrc" as an extension (everything from the last dot),
// which means conflict rename stem/ext splitting must handle this case.
func TestDotfileStemExt(t *testing.T) {
	// filepath.Ext returns everything from the last dot, including the dot.
	assert.Equal(t, ".bashrc", filepath.Ext(".bashrc"),
		"Go stdlib: .bashrc extension is the whole name")
	assert.Equal(t, ".txt", filepath.Ext(".bashrc.txt"),
		"Go stdlib: .bashrc.txt extension is .txt")
	assert.Equal(t, ".txt", filepath.Ext("file.txt"),
		"Go stdlib: file.txt extension is .txt")
}

func TestFullScan_NosyncMarkerDoesNotGuardSync(t *testing.T) {
	syncRoot := t.TempDir()

	syncfixture.WriteTestFile(t, syncRoot, "file1.txt", "content1")
	syncfixture.WriteTestFile(t, syncRoot, "file2.txt", "content2")
	syncfixture.WriteTestFile(t, syncRoot, ".nosync", "")

	obs := NewLocalObserver(&LocalObserverInputs{
		Baseline: syncfixture.EmptyBaseline(),
		Logger:   synctest.TestLogger(t),
	})

	result, err := obs.FullScan(t.Context(), syncfixture.MustOpenSyncTree(t, syncRoot))
	require.NoError(t, err)
	assert.Len(t, result.Events, 3)
	assert.Contains(t, eventPaths(result.Events), ".nosync")
}

// TestOneDriveInvalidNames_Rejected validates that all OneDrive-invalid
// name patterns are correctly rejected by ValidateOneDriveName.
func TestOneDriveInvalidNames_Rejected(t *testing.T) {
	invalidNames := []struct {
		name   string
		reason string
	}{
		{"CON", "reserved device name"},
		{"PRN", "reserved device name"},
		{"AUX", "reserved device name"},
		{"NUL", "reserved device name"},
		{"COM0", "reserved device name with digit"},
		{"COM9", "reserved device name with digit"},
		{"LPT0", "reserved device name with digit"},
		{"LPT9", "reserved device name with digit"},
		{"con", "case-insensitive reserved"},
		{"file.lock", ".lock extension"},
		{"desktop.ini", "desktop.ini"},
		{"~$document.docx", "~$ prefix (Office temp)"},
		{"_vti_cnf", "_vti_ substring"},
		{"folder_vti_test", "_vti_ substring"},
		{"file\".txt", "contains double quote"},
		{"file*.txt", "contains asterisk"},
		{"file:.txt", "contains colon"},
		{"file<.txt", "contains less-than"},
		{"file>.txt", "contains greater-than"},
		{"file?.txt", "contains question mark"},
		{"file|.txt", "contains pipe"},
		{"trailing.", "trailing dot"},
		{"trailing ", "trailing space"},
		{" leading", "leading space"},
		// Device names are reserved with any extension (verified against Graph).
		{"NUL.txt", "device name with extension"},
		{"con.txt", "device name with extension"},
		{"com1.txt", "device name with extension"},
		{"nul.tar.gz", "device name with double extension"},
		{"tab\tname.txt", "control character"},
		{"new\nline.txt", "control character"},
		{"del\x7f.txt", "DEL"},
		{"bad-\xff.txt", "invalid UTF-8"},
		{"my_vti_file.txt", "_vti_"},
	}

	for _, tt := range invalidNames {
		t.Run(tt.name+"_"+tt.reason, func(t *testing.T) {
			reason, _ := validateOneDriveName(tt.name)
			assert.NotEmpty(t, reason,
				"%q should be rejected (%s)", tt.name, tt.reason)
		})
	}
}

// TestOneDriveValidNames_Accepted validates that normal filenames pass
// the OneDrive name validation.
func TestOneDriveValidNames_Accepted(t *testing.T) {
	validNames := []string{
		"document.txt",
		"photo.jpg",
		"my file.txt",
		"café.txt",
		"日本語.doc",
		".hidden",
		"COM10", // 5 chars, not a reserved device name
		"COMX",  // Not COM + digit
		"LPT",   // 3 chars, not LPT + digit
		"console.txt",
		"COM¹.txt",
	}

	for _, name := range validNames {
		t.Run(name, func(t *testing.T) {
			reason, _ := validateOneDriveName(name)
			assert.Empty(t, reason,
				"%q should be accepted", name)
		})
	}
}

// A name is never refused for its own length: OneDrive limits only the path,
// which counts the name in UTF-16 units (oneDrivePathLength).
//
// Validates: R-2.11.12
func TestValidateOneDriveName_NoLimitOnASingleName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		label string
		name  string
	}{
		{label: "256 ASCII bytes", name: strings.Repeat("a", 256)},
		// U+4E2D CJK UNIFIED IDEOGRAPH-4E2D: three bytes, one unit each.
		{label: "100 BMP characters of 300 bytes", name: strings.Repeat("\u4e2d", 100)},
		// U+1F600 GRINNING FACE: four bytes, two units each.
		{label: "361 units of supplementary-plane characters", name: strings.Repeat("\U0001F600", 180) + "a"},
	}
	for _, tt := range tests {
		reason, detail := validateOneDriveName(tt.name)
		assert.Empty(t, reason, "%s: %s", tt.label, detail)
	}
}

// TestValidateOneDriveName_Empty validates that empty names are rejected.
func TestValidateOneDriveName_Empty(t *testing.T) {
	reason, _ := validateOneDriveName("")
	assert.NotEmpty(t, reason, "empty name should be invalid")
}

// TestIsOversizedFile validates the boundary behavior of the Stage 2
// observation filter at the 250 GB OneDrive file size limit.
func TestIsOversizedFile(t *testing.T) {
	t.Parallel()

	obs := NewLocalObserver(&LocalObserverInputs{
		Baseline: syncfixture.EmptyBaseline(),
		Logger:   synctest.TestLogger(t),
	})

	// Exactly at the limit — should NOT be oversized.
	assert.False(t, obs.IsOversizedFile(maxOneDriveFileSize, "exactly-250gb.bin"),
		"file exactly at MaxOneDriveFileSize should not be oversized")

	// One byte over the limit — should be oversized.
	assert.True(t, obs.IsOversizedFile(maxOneDriveFileSize+1, "over-250gb.bin"),
		"file one byte over MaxOneDriveFileSize should be oversized")

	// Zero-length file — should NOT be oversized.
	assert.False(t, obs.IsOversizedFile(0, "empty.txt"),
		"zero-length file should not be oversized")
}

// Validates: R-2.11.6
func TestValidateOneDriveNameFor_PersonalAcceptsNamesWorkDrivesReserve(t *testing.T) {
	t.Parallel()

	// Verified against Graph on a Personal drive: all of these upload.
	for _, name := range []string{"yarn.lock", "Cargo.lock", ".lock", "x.LOCK", "desktop.ini", "~$Report.docx"} {
		reason, _ := validateOneDriveNameFor(name, true)
		assert.Empty(t, reason, "%q is accepted by OneDrive Personal", name)

		reason, _ = validateOneDriveNameFor(name, false)
		assert.Equal(t, syncdomain.IssueInvalidFilename, reason, "%q stays reserved for work or school drives", name)
	}

	for _, name := range []string{"my_vti_file.txt", "con.txt", "bad\tname"} {
		reason, _ := validateOneDriveNameFor(name, true)
		assert.Equal(t, syncdomain.IssueInvalidFilename, reason, "%q is rejected by every drive type", name)
	}
}

// Validates: R-2.11.2, R-2.11.3
//
// OneDrive matches reserved names on the name as spelled, case-insensitively,
// not on its name key (live probe L-37): a spelling the key makes equal to a
// reserved name by dropping characters OneDrive ignores when comparing names
// (an emoji, a zero-width joiner), and a look-alike in another script or in
// full width, are ordinary names that upload, so the client accepts them too.
func TestValidateOneDriveNameFor_ReservedNamesMatchTheSpellingNotTheNameKey(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"con.txt", "Con.txt", "NUL", "aux.tar.gz", "COM1.txt", "lpt9", "a_vti_b.txt", "A_VTI_B.txt"} {
		for _, personal := range []bool{true, false} {
			reason, _ := validateOneDriveNameFor(name, personal)
			assert.Equal(t, syncdomain.IssueInvalidFilename, reason, "%+q is reserved", name)
		}
	}

	for _, name := range []string{
		"con\U0001F600.txt", // an emoji is outside the name key (L-30)
		"\U0001F600nul.txt",
		"aux\U0001F600",
		"lpt\U0001F6001.txt",
		"a_v\U0001F600ti_b.txt",
		"CON\u200d.txt", // ZERO WIDTH JOINER, also outside the key
		"com1\u200d.txt",
		"a_vti\u200d_b.txt",
		"con\ufe0f.txt",          // VARIATION SELECTOR-16
		"c\u2060on.txt",          // WORD JOINER
		"NUL\u180b",              // MONGOLIAN FREE VARIATION SELECTOR ONE
		"aux\u2061.txt",          // FUNCTION APPLICATION
		"\uff23\uff2f\uff2e.txt", // FULLWIDTH CON
		"\u0441on.txt",           // CYRILLIC SMALL LETTER ES
		"cons.txt",
	} {
		for _, personal := range []bool{true, false} {
			reason, detail := validateOneDriveNameFor(name, personal)
			assert.Empty(t, reason, "%+q uploads to OneDrive: %s", name, detail)
		}
	}
}
