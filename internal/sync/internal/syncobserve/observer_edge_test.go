package syncobserve

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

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

// sizedFile is a regular file of any size, as a stat describes it.
type sizedFile struct {
	os.FileInfo
	size int64
}

func (sizedFile) IsDir() bool       { return false }
func (sizedFile) Mode() os.FileMode { return 0o600 }
func (sizedFile) Sys() any          { return nil }
func (f sizedFile) Size() int64     { return f.size }

// OneDrive takes files of up to 250 GB, that size included.
func TestAdmitInfo_FileSizeLimit(t *testing.T) {
	t.Parallel()

	obs := NewLocalObserver(&LocalObserverInputs{
		Baseline: syncfixture.EmptyBaseline(),
		Logger:   synctest.TestLogger(t),
	})

	for size, want := range map[int64]admissionVerdict{
		0:                       entryAdmitted,
		maxOneDriveFileSize:     entryAdmitted,
		maxOneDriveFileSize + 1: entryIsOversized,
	} {
		assert.Equal(t, want, obs.admitInfo("video.bin", sizedFile{size: size}).verdict, "a file of %d bytes", size)
	}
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
