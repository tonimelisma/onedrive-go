package syncverify

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/synctree"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
	"github.com/tonimelisma/onedrive-go/pkg/quickxorhash"
)

type fakeVerifyTree struct {
	statFn func(rel string) (os.FileInfo, error)
	absFn  func(rel string) (string, error)
}

func (t fakeVerifyTree) Stat(rel string) (os.FileInfo, error) {
	if t.statFn == nil {
		return nil, fmt.Errorf("unexpected Stat(%q)", rel)
	}

	return t.statFn(rel)
}

func (t fakeVerifyTree) Spelling(rel string) string { return rel }

func (t fakeVerifyTree) Abs(rel string) (string, error) {
	if t.absFn == nil {
		return "", fmt.Errorf("unexpected Abs(%q)", rel)
	}

	return t.absFn(rel)
}

type fakeFileInfo struct {
	name string
	size int64
	dir  bool
}

func (i fakeFileInfo) Name() string       { return i.name }
func (i fakeFileInfo) Size() int64        { return i.size }
func (i fakeFileInfo) Mode() os.FileMode  { return 0o644 }
func (i fakeFileInfo) ModTime() time.Time { return time.Unix(0, 0) }
func (i fakeFileInfo) IsDir() bool        { return i.dir }
func (i fakeFileInfo) Sys() any           { return nil }

// writeTestFile creates a file with the given content under dir/relPath,
// creating parent directories as needed.
func writeTestFile(t *testing.T, dir, relPath, content string) {
	t.Helper()

	fullPath := filepath.Join(dir, relPath)
	require.NoError(t, os.MkdirAll(filepath.Dir(fullPath), 0o700), "MkdirAll(%s)", filepath.Dir(fullPath))
	require.NoError(t, os.WriteFile(fullPath, []byte(content), 0o600), "WriteFile(%s)", fullPath)
}

// hashContent computes the QuickXorHash of a string, returning the
// base64-encoded digest. Matches the output of driveops.ComputeQuickXorHashContext
// for the same content written to a file.
func hashContent(t *testing.T, content string) string {
	t.Helper()

	h := quickxorhash.New()
	_, err := h.Write([]byte(content))
	require.NoError(t, err, "hash.Write")

	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}

func newTestLogger() *slog.Logger {
	return slog.New(slog.DiscardHandler)
}

// Validates: R-2.7
func TestVerifyBaseline_AllMatch(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	content := "hello verify"

	writeTestFile(t, dir, "docs/readme.md", content)
	writeTestFile(t, dir, "notes.txt", content)

	hash := hashContent(t, content)
	bl := syncdomain.NewBaselineSnapshot([]*syncdomain.BaselineEntry{
		{
			Path: "docs/readme.md", DriveID: driveid.New("d"), ItemID: "i1",
			ItemType: syncdomain.ItemTypeFile, LocalHash: hash, LocalSize: int64(len(content)), LocalSizeKnown: true,
		},
		{
			Path: "notes.txt", DriveID: driveid.New("d"), ItemID: "i2",
			ItemType: syncdomain.ItemTypeFile, LocalHash: hash, LocalSize: int64(len(content)), LocalSizeKnown: true,
		},
	})

	tree, err := synctree.Open(dir)
	require.NoError(t, err)

	report, err := VerifyBaseline(t.Context(), bl, tree, newTestLogger())
	require.NoError(t, err)
	assert.Equal(t, 2, report.Verified)
	assert.Empty(t, report.Mismatches)
}

// Validates: R-2.7
func TestVerifyBaseline_MissingFile(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	tree, err := synctree.Open(dir)
	require.NoError(t, err)

	bl := syncdomain.NewBaselineSnapshot([]*syncdomain.BaselineEntry{
		{
			Path: "ghost.txt", DriveID: driveid.New("d"), ItemID: "i1",
			ItemType: syncdomain.ItemTypeFile, LocalHash: "somehash", LocalSize: 100, LocalSizeKnown: true,
		},
	})

	report, err := VerifyBaseline(t.Context(), bl, tree, newTestLogger())
	require.NoError(t, err)
	assert.Equal(t, 0, report.Verified)
	require.Len(t, report.Mismatches, 1)
	assert.Equal(t, VerifyMissing, report.Mismatches[0].Status)
}

// Validates: R-2.7
func TestVerifyBaseline_HashMismatch(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	content := "modified content"

	writeTestFile(t, dir, "changed.txt", content)
	tree, err := synctree.Open(dir)
	require.NoError(t, err)

	bl := syncdomain.NewBaselineSnapshot([]*syncdomain.BaselineEntry{
		{
			Path: "changed.txt", DriveID: driveid.New("d"), ItemID: "i1",
			ItemType: syncdomain.ItemTypeFile, LocalHash: "wrong-hash", LocalSize: int64(len(content)), LocalSizeKnown: true,
		},
	})

	report, err := VerifyBaseline(t.Context(), bl, tree, newTestLogger())
	require.NoError(t, err)
	assert.Equal(t, 0, report.Verified)
	require.Len(t, report.Mismatches, 1)
	assert.Equal(t, VerifyHashMismatch, report.Mismatches[0].Status)
	assert.Equal(t, hashContent(t, content), report.Mismatches[0].Actual)
}

// Validates: R-2.7
func TestVerifyBaseline_EmptyBaseline(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	tree, err := synctree.Open(dir)
	require.NoError(t, err)

	bl := syncdomain.NewBaselineSnapshot(nil)

	report, err := VerifyBaseline(t.Context(), bl, tree, newTestLogger())
	require.NoError(t, err)
	assert.Equal(t, 0, report.Verified)
	assert.Empty(t, report.Mismatches)
}

// Validates: R-2.7
func TestVerifyBaseline_SkipsFolders(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	content := "file content"

	writeTestFile(t, dir, "docs/file.txt", content)
	tree, err := synctree.Open(dir)
	require.NoError(t, err)

	hash := hashContent(t, content)
	bl := syncdomain.NewBaselineSnapshot([]*syncdomain.BaselineEntry{
		{
			Path: "docs", DriveID: driveid.New("d"), ItemID: "folder1",
			ItemType: syncdomain.ItemTypeFolder,
		},
		{
			Path: "docs/file.txt", DriveID: driveid.New("d"), ItemID: "i1",
			ItemType: syncdomain.ItemTypeFile, LocalHash: hash, LocalSize: int64(len(content)), LocalSizeKnown: true,
		},
	})

	report, err := VerifyBaseline(t.Context(), bl, tree, newTestLogger())
	require.NoError(t, err)
	assert.Equal(t, 1, report.Verified)
	assert.Empty(t, report.Mismatches)
}

// Validates: R-2.7
func TestVerifyBaseline_SizeMismatch(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	content := "short"

	writeTestFile(t, dir, "size.txt", content)
	tree, err := synctree.Open(dir)
	require.NoError(t, err)

	bl := syncdomain.NewBaselineSnapshot([]*syncdomain.BaselineEntry{
		{
			Path: "size.txt", DriveID: driveid.New("d"), ItemID: "i1",
			ItemType: syncdomain.ItemTypeFile, LocalHash: "somehash", LocalSize: 99999, LocalSizeKnown: true,
		},
	})

	report, err := VerifyBaseline(t.Context(), bl, tree, newTestLogger())
	require.NoError(t, err)
	require.Len(t, report.Mismatches, 1)
	assert.Equal(t, VerifySizeMismatch, report.Mismatches[0].Status)
}

// Validates: R-2.7
func TestVerifyBaseline_SortsMismatchesByPath(t *testing.T) {
	t.Parallel()

	bl := syncdomain.NewBaselineSnapshot([]*syncdomain.BaselineEntry{
		{
			Path: "zeta.txt", DriveID: driveid.New("d"), ItemID: "i3",
			ItemType: syncdomain.ItemTypeFile, LocalHash: "hash-z",
		},
		{
			Path: "alpha.txt", DriveID: driveid.New("d"), ItemID: "i1",
			ItemType: syncdomain.ItemTypeFile, LocalHash: "hash-a",
		},
		{
			Path: "mid.txt", DriveID: driveid.New("d"), ItemID: "i2",
			ItemType: syncdomain.ItemTypeFile, LocalHash: "hash-m",
		},
	})

	report, err := verifyBaselineWithHasher(
		t.Context(),
		bl,
		fakeVerifyTree{
			statFn: func(string) (os.FileInfo, error) {
				return nil, os.ErrNotExist
			},
		},
		func(context.Context, string) (string, error) {
			return "", nil
		},
		newTestLogger(),
	)
	require.NoError(t, err)
	require.Len(t, report.Mismatches, 3)
	assert.Equal(t, []string{"alpha.txt", "mid.txt", "zeta.txt"}, []string{
		report.Mismatches[0].Path,
		report.Mismatches[1].Path,
		report.Mismatches[2].Path,
	})
}

// A verification's log names each file that differs and what the run covered.
//
// Validates: R-6.6.42
func TestVerifyBaseline_LogsMismatchesAndSummary(t *testing.T) {
	t.Parallel()

	capture, logger := synctest.NewLogCapture()
	bl := syncdomain.NewBaselineSnapshot([]*syncdomain.BaselineEntry{{
		Path: "gone.txt", DriveID: driveid.New("d"), ItemID: "i1",
		ItemType: syncdomain.ItemTypeFile, LocalHash: "hash-a",
	}})
	_, err := verifyBaselineWithHasher(t.Context(), bl,
		fakeVerifyTree{statFn: func(string) (os.FileInfo, error) { return nil, os.ErrNotExist }},
		func(context.Context, string) (string, error) { return "", nil }, logger)
	require.NoError(t, err)

	records := capture.Records()
	require.Len(t, records, 2)
	assert.Equal(t, "verify: file does not match the baseline", records[0].Message)
	assert.Equal(t, "gone.txt", records[0].Attrs["path"])
	assert.Equal(t, VerifyMissing, records[0].Attrs["status"])
	assert.Equal(t, "verified local files against the baseline", records[1].Message)
	assert.Equal(t, "1", records[1].Attrs["mismatches"])
	assert.Equal(t, "false", records[1].Attrs["canceled"])
	assert.Contains(t, records[1].Attrs, "duration")
}

// Validates: R-2.7
func TestVerifyBaseline_CanceledContextReturnsWrappedCancellation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	bl := syncdomain.NewBaselineSnapshot([]*syncdomain.BaselineEntry{{
		Path: "alpha.txt", DriveID: driveid.New("d"), ItemID: "i1",
		ItemType: syncdomain.ItemTypeFile, LocalHash: "hash-a",
	}})

	report, err := verifyBaselineWithHasher(
		ctx,
		bl,
		fakeVerifyTree{
			statFn: func(string) (os.FileInfo, error) {
				return fakeFileInfo{name: "alpha.txt", size: 1}, nil
			},
		},
		func(context.Context, string) (string, error) {
			return "", nil
		},
		newTestLogger(),
	)
	require.Error(t, err)
	assert.Nil(t, report)
	require.ErrorIs(t, err, context.Canceled)
	assert.Contains(t, err.Error(), "verify canceled")
}

// Validates: R-2.7
// Validates: R-2.7
//
// A baseline entry with no local hash cannot be checked, and reporting it as
// verified answers "is my data intact" with evidence that does not exist. It
// is still not hashed, because there is nothing to compare the result against.
func TestVerifyBaseline_EmptyLocalHashIsReportedUnverifiable(t *testing.T) {
	t.Parallel()

	bl := syncdomain.NewBaselineSnapshot([]*syncdomain.BaselineEntry{{
		Path: "sharepoint.docx", DriveID: driveid.New("d"), ItemID: "i1",
		ItemType: syncdomain.ItemTypeFile, LocalHash: "", LocalSize: 42, LocalSizeKnown: true,
	}})

	hashCalled := false
	report, err := verifyBaselineWithHasher(
		t.Context(),
		bl,
		fakeVerifyTree{
			statFn: func(string) (os.FileInfo, error) {
				return fakeFileInfo{name: "sharepoint.docx", size: 42}, nil
			},
		},
		func(context.Context, string) (string, error) {
			hashCalled = true
			return "", nil
		},
		newTestLogger(),
	)
	require.NoError(t, err)
	assert.Zero(t, report.Verified, "nothing was compared, so nothing is verified")
	assert.Empty(t, report.Mismatches, "an unchecked file is not a mismatch")
	require.Len(t, report.Unverifiable, 1)
	assert.Equal(t, "sharepoint.docx", report.Unverifiable[0].Path)
	assert.Equal(t, VerifyUnverifiable, report.Unverifiable[0].Status)
	assert.False(t, hashCalled, "verify should skip hashing when the baseline has no local hash")
}

// Validates: R-2.7
func TestVerifyBaseline_ClassifiesStatErrorsAsUnreadable(t *testing.T) {
	t.Parallel()

	report, err := verifyBaselineWithHasher(
		t.Context(),
		syncdomain.NewBaselineSnapshot([]*syncdomain.BaselineEntry{{
			Path: "problem.txt", DriveID: driveid.New("d"), ItemID: "i1",
			ItemType: syncdomain.ItemTypeFile, LocalHash: "expected-hash",
		}}),
		fakeVerifyTree{
			statFn: func(string) (os.FileInfo, error) {
				return nil, errors.New("disk I/O failed")
			},
		},
		func(context.Context, string) (string, error) {
			return "", nil
		},
		newTestLogger(),
	)
	require.NoError(t, err)
	require.Len(t, report.Mismatches, 1)
	assert.Equal(t, VerifyUnreadable, report.Mismatches[0].Status)
	assert.Equal(t, "expected-hash", report.Mismatches[0].Expected)
	assert.Equal(t, "disk I/O failed", report.Mismatches[0].Reason)
	assert.Empty(t, report.Mismatches[0].Actual, "an I/O error is not a hash")
}

// Validates: R-2.7
func TestVerifyBaseline_ClassifiesRootedPathErrorsAsUnreadable(t *testing.T) {
	t.Parallel()

	report, err := verifyBaselineWithHasher(
		t.Context(),
		syncdomain.NewBaselineSnapshot([]*syncdomain.BaselineEntry{{
			Path: "problem.txt", DriveID: driveid.New("d"), ItemID: "i1",
			ItemType: syncdomain.ItemTypeFile, LocalHash: "expected-hash",
		}}),
		fakeVerifyTree{
			statFn: func(string) (os.FileInfo, error) {
				return fakeFileInfo{name: "problem.txt", size: 42}, nil
			},
			absFn: func(string) (string, error) {
				return "", errors.New("root join failed")
			},
		},
		func(context.Context, string) (string, error) {
			return "", nil
		},
		newTestLogger(),
	)
	require.NoError(t, err)
	require.Len(t, report.Mismatches, 1)
	assert.Equal(t, VerifyUnreadable, report.Mismatches[0].Status)
	assert.Equal(t, "expected-hash", report.Mismatches[0].Expected)
	assert.Equal(t, "root join failed", report.Mismatches[0].Reason)
	assert.Empty(t, report.Mismatches[0].Actual, "an I/O error is not a hash")
}

// Validates: R-2.7
func TestVerifyBaseline_ClassifiesHashComputationErrorsAsUnreadable(t *testing.T) {
	t.Parallel()

	report, err := verifyBaselineWithHasher(
		t.Context(),
		syncdomain.NewBaselineSnapshot([]*syncdomain.BaselineEntry{{
			Path: "problem.txt", DriveID: driveid.New("d"), ItemID: "i1",
			ItemType: syncdomain.ItemTypeFile, LocalHash: "expected-hash",
		}}),
		fakeVerifyTree{
			statFn: func(string) (os.FileInfo, error) {
				return fakeFileInfo{name: "problem.txt", size: 42}, nil
			},
			absFn: func(string) (string, error) {
				return "/sync/problem.txt", nil
			},
		},
		func(context.Context, string) (string, error) {
			return "", errors.New("hash reader failed")
		},
		newTestLogger(),
	)
	require.NoError(t, err)
	require.Len(t, report.Mismatches, 1)
	assert.Equal(t, VerifyUnreadable, report.Mismatches[0].Status)
	assert.Equal(t, "expected-hash", report.Mismatches[0].Expected)
	assert.Equal(t, "hash reader failed", report.Mismatches[0].Reason)
	assert.Empty(t, report.Mismatches[0].Actual, "an I/O error is not a hash")
}

// Validates: R-2.7, R-2.13.2
//
// A baseline path is NFC; a file whose name is NFD on disk is verified by
// its own spelling, not reported missing. macOS finds either spelling, so
// the premise only holds on byte-exact filesystems.
func TestVerifyBaseline_FindsAnNFDNamedFile(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "darwin" {
		t.Skip("macOS volumes are normalization-insensitive")
	}

	dir := t.TempDir()
	content := "nfd verify"
	writeTestFile(t, dir, filepath.Join("café", "café.txt"), content)
	stored := "café/café.txt"
	bl := syncdomain.NewBaselineSnapshot([]*syncdomain.BaselineEntry{
		{
			Path: stored, DriveID: driveid.New("d"), ItemID: "i1",
			ItemType: syncdomain.ItemTypeFile, LocalHash: hashContent(t, content),
			LocalSize: int64(len(content)), LocalSizeKnown: true,
		},
	})
	tree, err := synctree.Open(dir)
	require.NoError(t, err)

	report, err := VerifyBaseline(t.Context(), bl, tree, newTestLogger())
	require.NoError(t, err)
	assert.Equal(t, 1, report.Verified)
	assert.Empty(t, report.Mismatches)
}
