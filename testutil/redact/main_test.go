package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
	"github.com/tonimelisma/onedrive-go/testutil"
)

// Invented values in the shapes a live job meets.
const (
	firstDrive     = "personal:plantedoneaa"
	secondDrive    = "business:plantedtwoaa"
	allowedDrive   = "personal:plantedthree"
	firstGraphID   = "00a1b2c3d4e5f607"
	secondGraphID  = "b!PlantedBusinessDrive_2-x"
	firstUserID    = "planted-user-0001"
	secondUserID   = "11112222-3333-4444-5555-666677778888"
	firstEmail     = "planted.one@example.test"
	secondEmail    = "planted_two@example.test"
	outsideEmail   = "outside.sharer@example.test"
	firstPerson    = "Plänted Person-One"
	secondPerson   = "Secondly \"Two\" Planted"
	organization   = "Planted & Sons Org"
	writableFolder = "shared:plantedoneaa:b!PlantedSharerDrive_1-y:01PLANTEDWRITABLEITEM0000000000000"
	readOnlyFolder = "shared:plantedoneaa:0f1e2d3c4b5a6978:0F1E2D3C4B5A6978!123"
	folderLink     = "https://1drv.ms/f/s!PlantedFolderLink"
	fileLink       = "https://1drv.ms/t/s!PlantedFileLink"
	recordedName   = "Planted album (first)"
)

// plantedValues are the values the bundle, its fixtures and the recorded names
// hold; none may leave the filter in any spelling.
func plantedValues() []string {
	return []string{
		firstDrive, secondDrive, allowedDrive, "plantedoneaa", "plantedtwoaa", "plantedthree",
		firstGraphID, "a1b2c3d4e5f607", secondGraphID, firstUserID, secondUserID,
		firstEmail, secondEmail, outsideEmail, firstPerson, "Plänted", secondPerson, organization,
		writableFolder, "b!PlantedSharerDrive_1-y", "01PLANTEDWRITABLEITEM0000000000000",
		readOnlyFolder, "0f1e2d3c4b5a6978", "0F1E2D3C4B5A6978!123", folderLink, fileLink,
		"Planted Writable Shortcut", "Planted Read-only Shortcut", "Planted Standalone Folder",
		"planted-sentinel.txt", recordedName,
	}
}

// plantBundle writes a module whose credential bundle holds the planted
// values, and the job's variables that name its drives.
func plantBundle(t *testing.T) string {
	t.Helper()

	root := t.TempDir()
	bundle := filepath.Join(root, ".testdata")
	require.NoError(t, config.UpdateCatalogForDataDir(t.Context(), bundle, func(catalog *config.Catalog) error {
		catalog.Accounts[synctest.CanonicalID(firstDrive)] = config.CatalogAccount{
			Email: firstEmail, UserID: firstUserID, DisplayName: firstPerson,
		}
		catalog.Drives[synctest.CanonicalID(firstDrive)] = config.CatalogDrive{RemoteDriveID: firstGraphID}
		catalog.Accounts[synctest.CanonicalID(secondDrive)] = config.CatalogAccount{
			Email: secondEmail, UserID: secondUserID, DisplayName: secondPerson,
			OrgName: organization,
		}
		catalog.Drives[synctest.CanonicalID(secondDrive)] = config.CatalogDrive{RemoteDriveID: secondGraphID}

		return nil
	}))
	fixtures := map[string]string{
		"ONEDRIVE_TEST_SHARED_LINK":                     fileLink,
		"ONEDRIVE_TEST_SHARED_FOLDER_LINK":              folderLink,
		"ONEDRIVE_TEST_WRITABLE_SHARED_FOLDER":          writableFolder,
		"ONEDRIVE_TEST_READONLY_SHARED_FOLDER":          readOnlyFolder,
		"ONEDRIVE_TEST_SHORTCUT_WRITABLE_PARENT_DRIVE":  firstDrive,
		"ONEDRIVE_TEST_SHORTCUT_WRITABLE_NAME":          "Planted Writable Shortcut",
		"ONEDRIVE_TEST_SHORTCUT_WRITABLE_SHARER_EMAIL":  secondEmail,
		"ONEDRIVE_TEST_SHORTCUT_WRITABLE_SENTINEL_PATH": "planted-sentinel.txt",
		"ONEDRIVE_TEST_SHORTCUT_READONLY_PARENT_DRIVE":  secondDrive,
		"ONEDRIVE_TEST_SHORTCUT_READONLY_NAME":          "Planted Read-only Shortcut",
		"ONEDRIVE_TEST_SHORTCUT_READONLY_SHARER_EMAIL":  outsideEmail,
		"ONEDRIVE_TEST_SHORTCUT_READONLY_SENTINEL_PATH": "planted-sentinel.txt",
		"ONEDRIVE_TEST_STANDALONE_SHARED_FOLDER_NAME":   "Planted Standalone Folder",
	}
	var file strings.Builder
	for name, value := range fixtures {
		t.Setenv(name, "")
		file.WriteString(name + "=" + value + "\n")
	}
	require.NoError(t, os.WriteFile(filepath.Join(bundle, "fixtures.env"), []byte(file.String()), 0o600))
	t.Setenv("ONEDRIVE_TEST_DRIVE", firstDrive)
	t.Setenv("ONEDRIVE_TEST_DRIVE_2", secondDrive)
	t.Setenv("ONEDRIVE_ALLOWED_TEST_ACCOUNTS", firstDrive+","+secondDrive+", "+allowedDrive)

	return root
}

func filtered(t *testing.T, root, input string) string {
	t.Helper()

	var out bytes.Buffer
	require.NoError(t, run(root, "", strings.NewReader(input), &out))

	return out.String()
}

func inJSON(t *testing.T, value any) string {
	t.Helper()

	encoded, err := json.Marshal(value)
	require.NoError(t, err)

	return string(encoded)
}

// spellings are the ways a live job can print value, each in the text around
// it that a failure still needs.
func spellings(t *testing.T, value string) map[string]string {
	t.Helper()

	document := inJSON(t, map[string]string{"text": value})

	return map[string]string{
		"plain":                      "start " + value + " end",
		"lower case":                 "start " + strings.ToLower(value) + " end",
		"upper case":                 "start " + strings.ToUpper(value) + " end",
		"percent-encoded":            "start " + url.QueryEscape(value) + " end",
		"percent-encoded lower case": "start " + strings.ToLower(url.QueryEscape(value)) + " end",
		"URL path":                   "start GET https://graph.example.test/v1.0/x/" + url.PathEscape(value) + "/children end",
		"URL query":                  "start GET https://graph.example.test/v1.0/x?q=" + url.QueryEscape(value) + "&top=1 end",
		"JSON document":              "start " + document + " end",
		"JSON in JSON":               "start " + inJSON(t, map[string]string{"body": document}) + " end",
		"JSON quoted three times":    "start " + inJSON(t, inJSON(t, document)) + " end",
		"Go quoted":                  "start " + strconv.Quote("a line\n"+value+"\nanother") + " end",
		"Go quoted in ASCII":         "start " + strconv.QuoteToASCII(value) + " end",
		"a file's name":              "start /logs/" + strings.NewReplacer(":", "_", " ", "_", "/", "_").Replace(value) + ".log end",
		"a vault secret's name":      "start x-" + strings.NewReplacer(":", "-", "@", "-", ".", "-", "_", "-").Replace(value) + "-y end",
		"log attribute":              "start level=INFO text=" + strconv.Quote(value) + " end",
	}
}

// Validates: R-6.10.27
//
// Every value the credential bundle, the fixtures and the recorded names give
// is replaced in every spelling a live job can print it in, and what stands
// around it stays.
func TestRun_ReplacesEveryValueInEverySpelling(t *testing.T) {
	root := plantBundle(t)
	require.NoError(t, testutil.NewNameRecorder(root).Record(recordedName))

	for _, value := range plantedValues() {
		for spelling, input := range spellings(t, value) {
			output := filtered(t, root, input+"\n")
			assert.True(t, strings.HasPrefix(output, "start ") && strings.HasSuffix(output, " end\n"),
				"%s of %q: the text around it stays: %s", spelling, value, output)
			assertHoldsNone(t, output, "%s of %q", spelling, value)
		}
	}
}

// assertHoldsNone fails when output holds a planted value in any way that can
// be read back: unquoted, percent-decoded and in any case.
func assertHoldsNone(t *testing.T, output, message string, args ...any) {
	t.Helper()

	readBack := []string{output}
	for quotings := range 4 {
		readBack = append(readBack,
			strings.NewReplacer(`\\`, `\`, `\"`, `"`, `\u0026`, "&", `\u00e4`, "ä", `\u00c4`, "Ä").Replace(readBack[quotings]))
	}
	if decoded, err := url.QueryUnescape(output); err == nil {
		readBack = append(readBack, decoded)
	}
	text := strings.ToLower(strings.Join(readBack, "\n"))
	for _, value := range plantedValues() {
		if strings.Contains(text, strings.ToLower(value)) {
			assert.Fail(t, "a planted value left the filter", "%q in %s: %s", value, fmt.Sprintf(message, args...), output)
			return
		}
	}
}

// Validates: R-6.10.27
//
// A printer that cuts a long text can cut a value in two; both parts of it go.
func TestRun_ReplacesWhatACutLeftOfAValue(t *testing.T) {
	root := plantBundle(t)

	for _, value := range []string{firstEmail, secondGraphID, "plantedoneaa", "Planted Standalone Folder", "0f1e2d3c4b5a6978"} {
		for _, mark := range []string{"...", "<... truncated>"} {
			for cut := 4; cut <= len(value)-4; cut++ {
				output := filtered(t, root, "start "+value[:cut]+mark+value[cut:]+" end\n")
				assert.NotContains(t, output, value[:cut]+mark, "cut at %d of %q", cut, value)
				assert.NotContains(t, output, mark+value[cut:], "cut at %d of %q", cut, value)
				assert.True(t, strings.HasPrefix(output, "start ") && strings.HasSuffix(output, " end\n"), output)
			}
		}
	}
}

// Validates: R-6.10.27
//
// What an unmasked integration test prints of an account and what a failed
// assertion prints of a command's output leave the filter with roles and
// masks alone, whatever variable held them.
func TestRun_FiltersWhatATestPrintsRaw(t *testing.T) {
	root := plantBundle(t)
	listing := `[{"name":"e2e-folder","id":"00A1B2C3D4E5F607!987","email":"stranger@example.test"}]`

	output := filtered(t, root, strings.Join([]string{
		"    integration_test.go:220: user: id=" + firstUserID + " displayName=" + firstPerson + " email=" + firstEmail,
		"    integration_test.go:240: drive[0]: id=" + firstGraphID + " name=OneDrive type=personal",
		"        	Error:      	" + strconv.Quote(listing) + " does not contain \"id\"",
		"        	            	ID:       00A1B2C3D4E5F607!s0f1e2d3c4b5a69788796a5b4c3d2e1f0",
		"--- FAIL: TestPlanted (0.01s)",
	}, "\n"))

	assertHoldsNone(t, output, "a raw print")
	assert.NotContains(t, output, "!987")
	assert.NotContains(t, output, "stranger@")
	assert.NotContains(t, output, "s0f1e2d3c4b5a6978")
	assert.Contains(t, output, "id=drive-1-account-id displayName=drive-1-account-name email=drive-1-account\n")
	assert.Contains(t, output, "id=drive-1-id name=OneDrive type=personal\n")
	assert.Contains(t, output, "e2e-folder")
	assert.True(t, strings.HasSuffix(output, "--- FAIL: TestPlanted (0.01s)"), "a last line without a newline is printed too")
}

// Validates: R-6.10.27
//
// Every way a test has of printing a value goes: formatted alone, in a list, a
// decoded listing, a path, an error that quotes a path, a command line, and
// under a verb that does not fit it.
func TestRun_FiltersEveryWayOfPrinting(t *testing.T) {
	root := plantBundle(t)
	var listing []map[string]any
	require.NoError(t, json.Unmarshal([]byte(`[{"name":"Planted Writable Shortcut","id":"`+
		firstGraphID+`!987","shared_by_email":"`+outsideEmail+`"}]`), &listing))
	tokenPath := filepath.Join(t.TempDir(), testutil.TokenFileName(secondDrive))
	_, missing := os.Stat(tokenPath)
	require.Error(t, missing)

	for name, printed := range map[string]string{
		"a drive":                 fmt.Sprintln("drive:", secondDrive),
		"lists":                   fmt.Sprintf("%v %v %q", []string{firstDrive, secondDrive}, []string{firstEmail}, []string{writableFolder, folderLink}),
		"a decoded listing":       fmt.Sprintf("%v %#v", listing, listing),
		"an element":              fmt.Sprintf("%d %t %v", listing[0]["name"], listing[0]["id"], &listing[0]),
		"a path":                  "/sync/Planted Read-only Shortcut/planted-sentinel.txt",
		"an error with a path":    fmt.Sprintf("%v %q %#v", missing, missing.Error(), missing),
		"a command line":          fmt.Sprint([]string{"--account", firstEmail, "drive", "add", "Planted Standalone Folder"}),
		"a subtest's name":        "--- FAIL: TestPlanted/" + strings.ReplaceAll(firstPerson, " ", "_") + " (0.00s)",
		"a struct":                fmt.Sprintf("%+v", struct{ Email, Selector string }{Email: secondEmail, Selector: readOnlyFolder}),
		"an unknown item's shape": "item " + strings.ToUpper(firstGraphID) + "!987",
	} {
		output := filtered(t, root, printed)
		assertHoldsNone(t, output, "%s", name)
		assert.NotContains(t, output, "!987", name)
	}
}

// Validates: R-6.10.27
//
// Without its values the filter prints nothing of its input and fails, names
// no value in its error, and still reads the input to its end.
func TestRun_PrintsNothingWithoutItsValues(t *testing.T) {
	for _, tc := range []struct {
		name  string
		spoil func(t *testing.T, bundle string)
	}{
		{name: "no drive is configured", spoil: func(t *testing.T, _ string) {
			t.Helper()
			t.Setenv("ONEDRIVE_TEST_DRIVE", "")
		}},
		{name: "the catalog is missing", spoil: func(t *testing.T, bundle string) {
			t.Helper()
			require.NoError(t, os.Remove(filepath.Join(bundle, "catalog.json")))
		}},
		{name: "the catalog is damaged", spoil: func(t *testing.T, bundle string) {
			t.Helper()
			require.NoError(t, os.WriteFile(filepath.Join(bundle, "catalog.json"), []byte(`{"`+firstEmail), 0o600))
		}},
		{name: "the fixtures are missing", spoil: func(t *testing.T, bundle string) {
			t.Helper()
			require.NoError(t, os.Remove(filepath.Join(bundle, "fixtures.env")))
		}},
		{name: "a drive's account is unknown", spoil: func(t *testing.T, _ string) {
			t.Helper()
			t.Setenv("ONEDRIVE_TEST_DRIVE_2", allowedDrive)
		}},
		{name: "a test account's own drive has no recorded ID", spoil: func(t *testing.T, bundle string) {
			t.Helper()
			forgetDriveID(t, bundle, secondDrive)
		}},
		{name: "the recorded names are damaged", spoil: func(t *testing.T, bundle string) {
			t.Helper()
			require.NoError(t, os.WriteFile(filepath.Join(bundle, "recorded-names"), []byte(firstPerson+"\n"), 0o600))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := plantBundle(t)
			tc.spoil(t, filepath.Join(root, ".testdata"))
			input := strings.NewReader("a line\nof " + firstEmail + "\n")
			folder := t.TempDir()
			file := filepath.Join(folder, "a.log")
			require.NoError(t, os.WriteFile(file, []byte(firstEmail), 0o600))

			var out bytes.Buffer
			err := run(root, "", input, &out)
			require.Error(t, err)
			assert.Empty(t, out.String())
			assert.Zero(t, input.Len(), "the command before the filter can finish")
			assertHoldsNone(t, err.Error(), "the error")
			assert.NotContains(t, err.Error(), root)

			err = run(root, folder, nil, nil)
			require.Error(t, err, "nor is a folder taken for clean")
			assertHoldsNone(t, err.Error(), "the error")
		})
	}
}

// forgetDriveID takes the drive ID out of a drive's record in the bundle.
func forgetDriveID(t *testing.T, bundle, drive string) {
	t.Helper()

	require.NoError(t, config.UpdateCatalogForDataDir(t.Context(), bundle, func(catalog *config.Catalog) error {
		catalog.Drives[synctest.CanonicalID(drive)] = config.CatalogDrive{}
		return nil
	}))
}

// Validates: R-6.10.27
//
// An account's own drive without a recorded ID is named by its role, one that
// no variable names too: the filter could not hide an ID it does not know.
func TestLoadLiveValues_NamesTheRoleOfADriveWithoutARecordedID(t *testing.T) {
	for name, tc := range map[string]struct {
		drive, second, role string
	}{
		"the first drive":            {drive: firstDrive, second: secondDrive, role: "drive-1"},
		"the second drive":           {drive: secondDrive, second: secondDrive, role: "drive-2"},
		"a drive the job never uses": {drive: secondDrive, role: "drive-3"},
	} {
		t.Run(name, func(t *testing.T) {
			root := plantBundle(t)
			t.Setenv("ONEDRIVE_TEST_DRIVE_2", tc.second)
			forgetDriveID(t, filepath.Join(root, ".testdata"), tc.drive)

			_, err := testutil.LoadLiveValues(root)

			require.ErrorContains(t, err, "has no drive ID of "+tc.role+",")
			assertHoldsNone(t, err.Error(), "the error")
		})
	}
}

type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, errors.New("planted write failure") }

func TestRun_AFailedWriteFailsAndDrainsTheInput(t *testing.T) {
	root := plantBundle(t)
	input := strings.NewReader("a line\nanother\n")

	require.ErrorContains(t, run(root, "", input, brokenWriter{}), "planted write failure")
	assert.Zero(t, input.Len())
}

// Validates: R-6.10.27
//
// A name a run records is replaced from the next line on, in the same process
// that has been filtering all along.
func TestRun_ReplacesANameRecordedWhileItRuns(t *testing.T) {
	root := plantBundle(t)
	recorder := testutil.NewNameRecorder(root)
	reader, writer := io.Pipe()
	var out bytes.Buffer
	done := make(chan error, 1)
	go func() { done <- run(root, "", reader, &out) }()

	_, err := io.WriteString(writer, "before\n")
	require.NoError(t, err)
	require.NoError(t, recorder.RecordListing(
		`{"items":[{"name":"Garden plans","shared_selector":"shared:x","owner_name":"Outsider Person"},`+
			`{"name":"e2e-made","shared_selector":"shared:y"},{"name":"plain.txt"}]}`,
		func(name string) bool { return strings.HasPrefix(name, "e2e-") }))
	require.NoError(t, recorder.RecordListing("Outsider Person, not JSON", nil))
	_, err = io.WriteString(writer, "Garden plans by Outsider Person, Outsider's e2e-made and plain.txt\n")
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	require.NoError(t, <-done)

	assert.Equal(t, "before\nrecorded-name by recorded-name, recorded-name's e2e-made and plain.txt\n", out.String())
}

// Validates: R-6.10.27
//
// A name of a few letters would replace ordinary words, so it stays, and the
// log says by role that it does.
func TestRun_SaysWhichNamesAreTooShortToReplace(t *testing.T) {
	root := plantBundle(t)
	require.NoError(t, testutil.NewNameRecorder(root).Record("Bo", "abc", "Longer name"))

	assert.Equal(t, "Bo and recorded-name\nredact: too short to be replaced: recorded-name\n",
		filtered(t, root, "Bo and Longer name\n"))
}

func TestNameRecorder_AFailureNamesNoPath(t *testing.T) {
	root := t.TempDir()

	err := testutil.NewNameRecorder(root).Record(recordedName)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), root)
	assert.NotContains(t, err.Error(), recordedName)
}

// Validates: R-6.10.27
//
// Every file of an artifact is rewritten and every file's and folder's name
// that holds a value is changed; a folder that is not there is nothing to
// clean.
func TestRun_RedactsAFoldersFilesAndNames(t *testing.T) {
	root := plantBundle(t)
	folder := t.TempDir()
	nested := filepath.Join(folder, "logs-of-"+strings.ReplaceAll(firstDrive, ":", "_"))
	require.NoError(t, os.MkdirAll(nested, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(nested, secondEmail+".log"), []byte("by "+firstPerson+"\nend"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(folder, "summary.json"), []byte(`{"drive":"`+firstDrive+`"}`+"\n"), 0o600))

	require.NoError(t, run(root, folder, nil, nil))
	require.NoError(t, run(root, filepath.Join(folder, "missing"), nil, nil))

	left := map[string]string{}
	require.NoError(t, filepath.WalkDir(folder, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		content, readErr := os.ReadFile(path) //nolint:gosec // a file this test wrote
		left[strings.TrimPrefix(path, folder)] = string(content)

		assert.NoError(t, readErr)

		return nil
	}))
	assert.Equal(t, map[string]string{
		"/logs-of-drive-1/drive-2-account.log": "by drive-1-account-name\nend",
		"/summary.json":                        `{"drive":"drive-1"}` + "\n",
	}, left)
}

// Validates: R-6.10.27
func TestRun_AFolderItCannotCleanFails(t *testing.T) {
	root := plantBundle(t)

	t.Run("two names become one", func(t *testing.T) {
		folder := t.TempDir()
		// Two spellings that are two files also where a volume folds case.
		for _, name := range []string{firstEmail, url.QueryEscape(firstEmail)} {
			require.NoError(t, os.WriteFile(filepath.Join(folder, name), nil, 0o600))
		}
		err := run(root, folder, nil, nil)
		require.ErrorContains(t, err, "the same name")
		assertHoldsNone(t, err.Error(), "the error")
		left, listErr := os.ReadDir(folder)
		require.NoError(t, listErr)
		assert.Len(t, left, 2, "neither file is lost")
	})
	t.Run("a link", func(t *testing.T) {
		folder := t.TempDir()
		require.NoError(t, os.Symlink(root, filepath.Join(folder, "link")))
		require.ErrorContains(t, run(root, folder, nil, nil), "neither a file nor a folder")
	})
}
