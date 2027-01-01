package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Validates: R-3.6.4, R-3.6.6, R-3.6.7
func TestSharedList_JSON(t *testing.T) {
	setTestDriveHome(t)
	writeTestTokenFile(t, config.DefaultDataDir(), "token_personal_user-example-com.json")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case testDriveSearchAllPath:
			w.Header().Set("Content-Type", "application/json")
			writeTestResponse(t, w, `{
				"value": [
					{
						"id": "local-shared-1",
						"name": "Shared Folder",
						"size": 0,
						"createdDateTime": "2024-01-01T00:00:00Z",
						"lastModifiedDateTime": "2024-06-01T00:00:00Z",
						"folder": {"childCount": 3},
						"remoteItem": {
							"id": "source-item-folder",
							"parentReference": {"driveId": "b!drive1234567890"}
						}
					},
					{
						"id": "local-shared-2",
						"name": "shared-file.docx",
						"size": 2048,
						"createdDateTime": "2024-02-01T00:00:00Z",
						"lastModifiedDateTime": "2024-05-01T00:00:00Z",
						"file": {"mimeType": "application/vnd.openxmlformats-officedocument.wordprocessingml.document"},
						"remoteItem": {
							"id": "source-item-file",
							"parentReference": {"driveId": "b!drive1234567891"}
						}
					}
				]
			}`)
		case testSharedFolderGetItemPath:
			w.Header().Set("Content-Type", "application/json")
			writeTestResponse(t, w, `{
				"id": "source-item-folder",
				"name": "Shared Folder",
				"size": 0,
				"createdDateTime": "2024-01-01T00:00:00Z",
				"lastModifiedDateTime": "2024-06-01T00:00:00Z",
				"folder": {"childCount": 3},
				"parentReference": {"id": "parent", "driveId": "b!drive1234567890"},
				"shared": {"owner": {"user": {"email": "alice@example.com", "displayName": "Alice"}}}
			}`)
		case "/drives/b!drive1234567891/items/source-item-file":
			w.Header().Set("Content-Type", "application/json")
			writeTestResponse(t, w, `{
				"id": "source-item-file",
				"name": "shared-file.docx",
				"size": 2048,
				"createdDateTime": "2024-02-01T00:00:00Z",
				"lastModifiedDateTime": "2024-05-01T00:00:00Z",
				"parentReference": {"id": "parent", "driveId": "b!drive1234567891"},
				"file": {"mimeType": "application/vnd.openxmlformats-officedocument.wordprocessingml.document"},
				"shared": {"owner": {"user": {"email": "bob@example.com", "displayName": "Bob"}}}
			}`)
		default:
			assert.Failf(t, "unexpected path", "path=%s", r.URL.Path)
		}
	}))
	defer srv.Close()

	var out bytes.Buffer
	cc := &CLIContext{
		Flags:        CLIFlags{JSON: true},
		Logger:       testDriveLogger(t),
		OutputWriter: &out,
		StatusWriter: &out,
		CfgPath:      config.DefaultConfigPath(),
		GraphBaseURL: srv.URL,
	}

	err := runSharedList(context.Background(), cc)
	require.NoError(t, err)

	var parsed sharedListJSONOutput
	require.NoError(t, json.Unmarshal(out.Bytes(), &parsed))
	require.Len(t, parsed.Items, 2)
	assert.Empty(t, parsed.AccountsRequiringAuth)
	assert.Empty(t, parsed.AccountsDegraded)

	assert.Equal(t, "shared:user-example-com:b!drive1234567891:source-item-file", parsed.Items[0].Selector)
	assert.Equal(t, "file", parsed.Items[0].Type)
	assert.Equal(t, "bob@example.com", parsed.Items[0].SharedByEmail)
	assert.Equal(t, sharedOwnerIdentityStatusAvailable, parsed.Items[0].OwnerIdentityStatus)

	assert.Equal(t, "shared:user-example-com:b!drive1234567890:source-item-folder", parsed.Items[1].Selector)
	assert.Equal(t, "folder", parsed.Items[1].Type)
	assert.Equal(t, "alice@example.com", parsed.Items[1].SharedByEmail)
	assert.Equal(t, sharedOwnerIdentityStatusAvailable, parsed.Items[1].OwnerIdentityStatus)
}

// Validates: R-3.6.4, R-3.6.6, R-3.6.7
func TestSharedList_JSONIncludesRetryableOwnerIdentityStatusWhenEnrichmentFails(t *testing.T) {
	setTestDriveHome(t)
	writeTestTokenFile(t, config.DefaultDataDir(), "token_personal_user-example-com.json")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case testDriveSearchAllPath:
			w.Header().Set("Content-Type", "application/json")
			writeTestResponse(t, w, `{
				"value": [
					{
						"id": "local-shared-1",
						"name": "Shared Folder",
						"folder": {"childCount": 3},
						"remoteItem": {
							"id": "source-item-folder",
							"parentReference": {"driveId": "b!drive1234567890"}
						}
					}
				]
			}`)
		case testSharedFolderGetItemPath:
			w.WriteHeader(http.StatusNotFound)
			writeTestResponse(t, w, `{"error":{"code":"itemNotFound","message":"not found"}}`)
		default:
			assert.Failf(t, "unexpected path", "path=%s", r.URL.Path)
		}
	}))
	defer srv.Close()

	var out bytes.Buffer
	cc := &CLIContext{
		Flags:        CLIFlags{JSON: true},
		Logger:       testDriveLogger(t),
		OutputWriter: &out,
		StatusWriter: &out,
		CfgPath:      config.DefaultConfigPath(),
		GraphBaseURL: srv.URL,
	}

	err := runSharedList(context.Background(), cc)
	require.NoError(t, err)

	var parsed sharedListJSONOutput
	require.NoError(t, json.Unmarshal(out.Bytes(), &parsed))
	require.Len(t, parsed.Items, 1)
	assert.Empty(t, parsed.Items[0].SharedByEmail)
	assert.Empty(t, parsed.Items[0].SharedByName)
	assert.Equal(t, sharedOwnerIdentityStatusUnavailableRetryable, parsed.Items[0].OwnerIdentityStatus)
	assert.Empty(t, parsed.AccountsDegraded)
}

// Validates: R-3.6.6, R-3.6.7
func TestSharedList_JSONHonorsAccountFilter(t *testing.T) {
	setTestDriveHome(t)
	writeTestTokenFile(t, config.DefaultDataDir(), "token_personal_user-example-com.json")
	writeTestTokenFile(t, config.DefaultDataDir(), "token_personal_other-example-com.json")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case testDriveSearchAllPath:
			w.Header().Set("Content-Type", "application/json")
			writeTestResponse(t, w, `{
				"value": [{
					"id": "local-shared-1",
					"name": "Shared Folder",
					"folder": {"childCount": 3},
					"remoteItem": {
						"id": "source-item-folder",
						"parentReference": {"driveId": "b!drive1234567890"}
					}
				}]
			}`)
		case testSharedFolderGetItemPath:
			w.Header().Set("Content-Type", "application/json")
			writeTestResponse(t, w, `{
				"id": "source-item-folder",
				"name": "Shared Folder",
				"folder": {"childCount": 3},
				"parentReference": {"id": "parent", "driveId": "b!drive1234567890"},
				"shared": {"owner": {"user": {"email": "alice@example.com", "displayName": "Alice"}}}
			}`)
		default:
			assert.Failf(t, "unexpected path", "path=%s", r.URL.Path)
		}
	}))
	defer srv.Close()

	var out bytes.Buffer
	cc := &CLIContext{
		Flags:        CLIFlags{Account: "user@example.com", JSON: true},
		Logger:       testDriveLogger(t),
		OutputWriter: &out,
		StatusWriter: &out,
		CfgPath:      config.DefaultConfigPath(),
		GraphBaseURL: srv.URL,
	}

	err := runSharedList(context.Background(), cc)
	require.NoError(t, err)

	var parsed sharedListJSONOutput
	require.NoError(t, json.Unmarshal(out.Bytes(), &parsed))
	require.Len(t, parsed.Items, 1)
	assert.Equal(t, "shared:user-example-com:b!drive1234567890:source-item-folder", parsed.Items[0].Selector)
	assert.Empty(t, parsed.AccountsRequiringAuth)
	assert.Empty(t, parsed.AccountsDegraded)
}

// Validates: R-3.6.5, R-3.6.7
func TestSharedList_JSONIncludesDegradedAccountWhenSearchFails(t *testing.T) {
	setTestDriveHome(t)
	writeTestTokenFile(t, config.DefaultDataDir(), "token_personal_user-example-com.json")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case testDriveSearchAllPath:
			w.WriteHeader(http.StatusForbidden)
			writeTestResponse(t, w, `{"error":{"code":"accessDenied","message":"search unavailable"}}`)
		default:
			assert.Failf(t, "unexpected path", "path=%s", r.URL.Path)
		}
	}))
	defer srv.Close()

	var out bytes.Buffer
	cc := &CLIContext{
		Flags:        CLIFlags{JSON: true},
		Logger:       testDriveLogger(t),
		OutputWriter: &out,
		StatusWriter: &out,
		CfgPath:      config.DefaultConfigPath(),
		GraphBaseURL: srv.URL,
	}

	err := runSharedList(context.Background(), cc)
	require.NoError(t, err)

	var parsed sharedListJSONOutput
	require.NoError(t, json.Unmarshal(out.Bytes(), &parsed))
	assert.Empty(t, parsed.Items)
	assert.Empty(t, parsed.AccountsRequiringAuth)
	require.Len(t, parsed.AccountsDegraded, 1)
	assert.Equal(t, "user@example.com", parsed.AccountsDegraded[0].Email)
	assert.Equal(t, sharedDiscoveryUnavailableReason, parsed.AccountsDegraded[0].Reason)
}

func TestPrintSharedText_ExplainsRetryableOwnerIdentityGapAndShowsDegradedSection(t *testing.T) {
	var out bytes.Buffer

	err := printSharedText(&out, []sharedDiscoveryTarget{{
		ID:           synctest.CanonicalID("shared:user-example-com:drive:item"),
		IsFolder:     true,
		Name:         "Shared Folder",
		AccountEmail: "user@example.com",
		ModifiedAt:   time.Date(2024, time.January, 1, 0, 0, 0, 0, time.UTC),
	}}, nil, []accountDegradedNotice{
		degradedNotice(&accountView{Email: "user@example.com", DisplayName: "User", DriveType: driveid.DriveTypePersonal}, sharedDiscoveryUnavailableReason),
	})
	require.NoError(t, err)

	text := out.String()
	assert.Contains(t, text, "owner unavailable from Microsoft Graph; try again later")
	assert.NotContains(t, text, "unknown")
	assert.Contains(t, text, "Accounts with degraded shared discovery:")
	assert.Contains(t, text, "Couldn't finish loading live shared items for this account.")
}

// Validates: R-3.3.12
func TestDriveAdd_RejectsSharedFileSelector(t *testing.T) {
	setTestDriveHome(t)
	writeTestTokenFile(t, config.DefaultDataDir(), "token_personal_user-example-com.json")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/drives/b!drive1234567891/items/source-item-file", r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		writeTestResponse(t, w, `{
			"id": "source-item-file",
			"name": "shared-file.docx",
			"size": 2048,
			"createdDateTime": "2024-02-01T00:00:00Z",
			"lastModifiedDateTime": "2024-05-01T00:00:00Z",
			"parentReference": {"id": "parent", "driveId": "b!drive1234567891"},
			"file": {"mimeType": "application/pdf"}
		}`)
	}))
	defer srv.Close()

	cc := &CLIContext{
		Logger:       testDriveLogger(t),
		OutputWriter: &bytes.Buffer{},
		StatusWriter: &bytes.Buffer{},
		CfgPath:      config.DefaultConfigPath(),
		GraphBaseURL: srv.URL,
	}

	err := runDriveAddWithContext(context.Background(), cc, []string{"shared:user-example-com:b!drive1234567891:source-item-file"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "shared files are direct stat/get/put targets")
}

// Validates: R-1.6.2
func TestRunStat_SharedSelector_JSON(t *testing.T) {
	setTestDriveHome(t)
	writeTestTokenFile(t, config.DefaultDataDir(), "token_personal_user-example-com.json")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/drives/b!drive1234567891/items/source-item-file", r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		writeTestResponse(t, w, `{
			"id": "source-item-file",
			"name": "shared-file.docx",
			"size": 2048,
			"createdDateTime": "2024-02-01T00:00:00Z",
			"lastModifiedDateTime": "2024-05-01T00:00:00Z",
			"parentReference": {"id": "parent", "driveId": "b!drive1234567891"},
			"file": {"mimeType": "application/pdf"},
			"eTag": "etag-1"
		}`)
	}))
	defer srv.Close()

	var out bytes.Buffer
	cc := &CLIContext{
		Flags:        CLIFlags{JSON: true},
		Logger:       testDriveLogger(t),
		OutputWriter: &out,
		StatusWriter: &out,
		CfgPath:      config.DefaultConfigPath(),
		GraphBaseURL: srv.URL,
		SharedTarget: sharedTargetForTest(t, "shared:user-example-com:b!drive1234567891:source-item-file"),
	}

	cmd := newStatCmd()
	cmd.SetContext(context.WithValue(t.Context(), cliContextKey{}, cc))
	cmd.SetArgs([]string{"shared:user-example-com:b!drive1234567891:source-item-file"})

	require.NoError(t, cmd.Execute())

	var parsed statJSONOutput
	require.NoError(t, json.Unmarshal(out.Bytes(), &parsed))
	assert.Equal(t, "shared:user-example-com:b!drive1234567891:source-item-file", parsed.SharedSelector)
	assert.Equal(t, "user@example.com", parsed.AccountEmail)
	assert.Equal(t, "b!drive1234567891", parsed.RemoteDriveID)
	assert.Equal(t, "source-item-file", parsed.RemoteItemID)
}

// A shared item is an ordinary file or folder of its owner's drive, however it
// is reached.
//
// Validates: R-1.6.2, R-1.6.3
func TestRunStat_ASharedItemIsAFileOrAFolder(t *testing.T) {
	for want, facet := range map[string]string{
		typeFile:   `"file": {"mimeType": "application/pdf"}`,
		typeFolder: `"folder": {"childCount": 3}`,
	} {
		t.Run(want, func(t *testing.T) {
			setTestDriveHome(t)
			writeTestTokenFile(t, config.DefaultDataDir(), "token_personal_user-example-com.json")

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				writeTestResponse(t, w, `{
					"id": "source-item",
					"name": "Shared",
					"parentReference": {"id": "parent", "driveId": "b!drive1234567891"},
					`+facet+`
				}`)
			}))
			defer srv.Close()

			var out bytes.Buffer
			cc := &CLIContext{
				Logger:       testDriveLogger(t),
				OutputWriter: &out,
				StatusWriter: &out,
				CfgPath:      config.DefaultConfigPath(),
				GraphBaseURL: srv.URL,
				SharedTarget: sharedTargetForTest(t, "shared:user-example-com:b!drive1234567891:source-item"),
			}

			cmd := newStatCmd()
			cmd.SetContext(context.WithValue(t.Context(), cliContextKey{}, cc))
			cmd.SetArgs([]string{cc.SharedTarget.ID.String()})

			require.NoError(t, cmd.Execute())
			assert.Regexp(t, `(?m)^Type: +`+want+`$`, out.String())
		})
	}
}

// Validates: R-1.3.5
func TestRunPut_SharedFolderTargetRejected(t *testing.T) {
	setTestDriveHome(t)
	writeTestTokenFile(t, config.DefaultDataDir(), "token_personal_user-example-com.json")

	localFile := createTempFile(t, "upload.txt", "hello")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, testSharedFolderGetItemPath, r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		writeTestResponse(t, w, `{
			"id": "source-item-folder",
			"name": "Shared Folder",
			"size": 0,
			"createdDateTime": "2024-01-01T00:00:00Z",
			"lastModifiedDateTime": "2024-06-01T00:00:00Z",
			"folder": {"childCount": 3},
			"parentReference": {"id": "parent", "driveId": "b!drive1234567890"}
		}`)
	}))
	defer srv.Close()

	cc := &CLIContext{
		Logger:       testDriveLogger(t),
		OutputWriter: &bytes.Buffer{},
		StatusWriter: &bytes.Buffer{},
		CfgPath:      config.DefaultConfigPath(),
		GraphBaseURL: srv.URL,
		SharedTarget: sharedTargetForTest(t, "shared:user-example-com:b!drive1234567890:source-item-folder"),
	}

	cmd := newPutCmd()
	cmd.SetContext(context.WithValue(t.Context(), cliContextKey{}, cc))
	err := runPut(cmd, []string{localFile, "shared:user-example-com:b!drive1234567890:source-item-folder"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "run 'onedrive-go drive add shared:user-example-com:b!drive1234567890:source-item-folder' first")
}

// Someone else edits the shared file after put has read it and before its
// bytes go up: put refuses rather than replace that edit.
//
// Validates: R-5.6.2, R-1.3.5
func TestRunPut_SharedFileEditedMeanwhileIsNotReplaced(t *testing.T) {
	setTestDriveHome(t)
	writeTestTokenFile(t, config.DefaultDataDir(), "token_personal_user-example-com.json")

	const selector = "shared:user-example-com:b!drive1234567891:source-item-file"
	content := "their edit"
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET " + testSharedFileGetItemPath:
			writeTestResponse(t, w, `{"id": "source-item-file", "name": "report.txt", "size": 1, "eTag": "etag-1",
				"file": {"mimeType": "text/plain"}, "parentReference": {"id": "parent", "driveId": "b!drive1234567891"}}`)
		case "POST " + testSharedFileGetItemPath + "/createUploadSession":
			if ifMatch := r.Header.Get("If-Match"); ifMatch != "" && ifMatch != "etag-2" {
				w.WriteHeader(http.StatusPreconditionFailed)
				writeTestResponse(t, w, `{"error": {"code": "resourceModified"}}`)
				return
			}
			writeTestResponse(t, w, `{"uploadUrl": "`+srv.URL+`/session", "expirationDateTime": "2099-01-01T00:00:00Z"}`)
		case "PUT /session":
			content = string(body)
			w.WriteHeader(http.StatusTeapot)
		default:
			w.WriteHeader(http.StatusTeapot)
		}
	}))
	defer srv.Close()

	cmd := newPutCmd()
	cmd.SetContext(context.WithValue(t.Context(), cliContextKey{}, &CLIContext{
		Logger:       slog.New(slog.DiscardHandler),
		OutputWriter: &bytes.Buffer{},
		StatusWriter: &bytes.Buffer{},
		CfgPath:      config.DefaultConfigPath(),
		GraphBaseURL: srv.URL,
		SharedTarget: sharedTargetForTest(t, selector),
	}))

	err := runPut(cmd, []string{createTempFile(t, "report.txt", "mine"), selector})

	assert.Equal(t, "their edit", content, "the edit made after put read the file is still there")
	require.ErrorIs(t, err, graph.ErrPreconditionFailed)
}

// A shared folder downloads through the tree download every folder get uses,
// listed by item ID: the whole tree exists when the command returns, and
// folders_created counts the folders it made.
//
// Validates: R-1.2.5
func TestRunGet_SharedFolderDownloadsItsTree(t *testing.T) {
	setTestDriveHome(t)
	writeTestTokenFile(t, config.DefaultDataDir(), "token_personal_user-example-com.json")

	const selector = "shared:user-example-com:b!drive1234567890:source-item-folder"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case testSharedFolderGetItemPath:
			writeTestResponse(t, w, `{"id": "source-item-folder", "name": "Shared Folder", "folder": {"childCount": 1},
				"parentReference": {"id": "parent", "driveId": "b!drive1234567890"}}`)
		case testSharedFolderGetItemPath + "/children":
			writeTestResponse(t, w, `{"value": [{"id": "sub-1", "name": "Sub", "folder": {"childCount": 0}}]}`)
		case "/drives/b!drive1234567890/items/sub-1/children":
			writeTestResponse(t, w, `{"value": []}`)
		default:
			assert.Fail(t, "unexpected request", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	var out bytes.Buffer
	cc := &CLIContext{
		Flags:        CLIFlags{JSON: true},
		Logger:       testDriveLogger(t),
		OutputWriter: &out,
		StatusWriter: &bytes.Buffer{},
		CfgPath:      config.DefaultConfigPath(),
		GraphBaseURL: srv.URL,
		SharedTarget: sharedTargetForTest(t, selector),
	}
	target := filepath.Join(t.TempDir(), "Shared Folder")

	cmd := newGetCmd()
	cmd.SetContext(context.WithValue(t.Context(), cliContextKey{}, cc))
	require.NoError(t, runGet(cmd, []string{selector, target}))

	assert.DirExists(t, filepath.Join(target, "Sub"))
	var parsed folderTransferJSONOutput[getJSONOutput]
	require.NoError(t, json.Unmarshal(out.Bytes(), &parsed))
	assert.Equal(t, 2, parsed.FoldersCreated)
	assert.Empty(t, parsed.Errors)
}

// A shared folder whose remote name is not one plain local name is not
// downloaded under that name: the command refuses before it lists anything,
// and asks for a local folder instead.
//
// Validates: R-1.2.7, R-1.2.5
func TestRunGet_SharedFolderWithAnUnsafeNameIsRefused(t *testing.T) {
	setTestDriveHome(t)
	writeTestTokenFile(t, config.DefaultDataDir(), "token_personal_user-example-com.json")
	workDir := t.TempDir()
	t.Chdir(workDir)

	const selector = "shared:user-example-com:b!drive1234567890:source-item-folder"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != testSharedFolderGetItemPath {
			assert.Fail(t, "unexpected request", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		writeTestResponse(t, w, `{"id": "source-item-folder", "name": "a/b", "folder": {"childCount": 1},
			"parentReference": {"id": "parent", "driveId": "b!drive1234567890"}}`)
	}))
	defer srv.Close()

	cc := &CLIContext{
		Logger:       slog.New(slog.DiscardHandler),
		OutputWriter: &bytes.Buffer{},
		StatusWriter: &bytes.Buffer{},
		CfgPath:      config.DefaultConfigPath(),
		GraphBaseURL: srv.URL,
		SharedTarget: sharedTargetForTest(t, selector),
	}

	cmd := newGetCmd()
	cmd.SetContext(context.WithValue(t.Context(), cliContextKey{}, cc))
	err := runGet(cmd, []string{selector})

	var refused *driveops.RefusedNameError
	require.ErrorAs(t, err, &refused)
	assert.Equal(t, "a/b", refused.Name)
	assert.Contains(t, err.Error(), "name the local folder to download into")
	entries, readErr := os.ReadDir(workDir)
	require.NoError(t, readErr)
	assert.Empty(t, entries, "nothing is written under the refused name")
}

// A shared file downloads under its remote name into the folder it is given,
// through the downloader every get uses: the item's metadata, then the bytes
// its download URL serves. The fake is a loopback Graph, whose own
// pre-authenticated URLs the client follows; a client of a Graph host follows
// only Microsoft hosts (R-6.8.22).
//
// Validates: R-1.2.5, R-1.2.6
func TestRunGet_SharedFileDownloadsIntoTheGivenFolder(t *testing.T) {
	setTestDriveHome(t)
	writeTestTokenFile(t, config.DefaultDataDir(), "token_personal_user-example-com.json")

	const selector = "shared:user-example-com:b!drive1234567891:source-item-file"
	const content = "shared bytes"
	const contentPath = "/content/report"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case testSharedFileGetItemPath:
			w.Header().Set("Content-Type", "application/json")
			writeTestResponsef(t, w, `{"id": "source-item-file", "name": "report.txt", "size": %d, "eTag": "etag-1",
				"file": {"mimeType": "text/plain"}, "parentReference": {"id": "parent", "driveId": "b!drive1234567891"},
				"@microsoft.graph.downloadUrl": %q}`, len(content), "http://"+r.Host+contentPath)
		case contentPath:
			w.Header().Set("Content-Type", "application/octet-stream")
			writeTestResponse(t, w, content)
		default:
			assert.Fail(t, "unexpected request", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	var out, status bytes.Buffer
	cc := &CLIContext{
		Logger:       slog.New(slog.DiscardHandler),
		OutputWriter: &out,
		StatusWriter: &status,
		CfgPath:      config.DefaultConfigPath(),
		GraphBaseURL: srv.URL,
		SharedTarget: sharedTargetForTest(t, selector),
	}
	dir := t.TempDir()

	cmd := newGetCmd()
	cmd.SetContext(context.WithValue(t.Context(), cliContextKey{}, cc))
	require.NoError(t, runGet(cmd, []string{selector, dir}))

	target := filepath.Join(dir, "report.txt")
	data, err := os.ReadFile(filepath.Clean(target))
	require.NoError(t, err)
	assert.Equal(t, content, string(data))
	assert.Equal(t, "Downloaded "+target+" (12 B)\n", status.String())
	assert.Empty(t, out.String())
}

// A shared file whose remote name is not one plain local name is not
// downloaded under that name: with no local path the command refuses before
// it downloads anything, and asks for a local file instead.
//
// Validates: R-1.2.7, R-1.2.5
func TestRunGet_SharedFileWithAnUnsafeNameIsRefused(t *testing.T) {
	setTestDriveHome(t)
	writeTestTokenFile(t, config.DefaultDataDir(), "token_personal_user-example-com.json")

	const selector = "shared:user-example-com:b!drive1234567891:source-item-file"
	for _, name := range []string{"", ".", ".."} {
		workDir := t.TempDir()
		t.Chdir(workDir)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != testSharedFileGetItemPath {
				assert.Fail(t, "unexpected request", r.URL.Path)
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			writeTestResponsef(t, w, `{"id": "source-item-file", "name": %q, "size": 1, "file": {"mimeType": "text/plain"},
				"parentReference": {"id": "parent", "driveId": "b!drive1234567891"}}`, name)
		}))

		cc := &CLIContext{
			Logger:       slog.New(slog.DiscardHandler),
			OutputWriter: &bytes.Buffer{},
			StatusWriter: &bytes.Buffer{},
			CfgPath:      config.DefaultConfigPath(),
			GraphBaseURL: srv.URL,
			SharedTarget: sharedTargetForTest(t, selector),
		}
		cmd := newGetCmd()
		cmd.SetContext(context.WithValue(t.Context(), cliContextKey{}, cc))
		err := runGet(cmd, []string{selector})
		srv.Close()

		assertRefusedName(t, err, name, "name the local file to download to")
		assertLocalDirHolds(t, workDir)
	}
}

// A single get of a shared file that fails names the shared item once, by the
// selector the user typed, and the partial file once, through the open that
// failed.
//
// Validates: R-6.6.26
func TestRunGet_ASharedFileThatFailsNamesTheSelectorOnce(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("the superuser ignores folder modes")
	}
	setTestDriveHome(t)
	writeTestTokenFile(t, config.DefaultDataDir(), "token_personal_user-example-com.json")

	const selector = "shared:user-example-com:b!drive1234567891:source-item-file"
	workDir := t.TempDir()
	readOnlyFolder(t, workDir, "ro")
	t.Chdir(workDir)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != testSharedFileGetItemPath {
			assert.Fail(t, "unexpected request", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		writeTestResponse(t, w, `{"id": "source-item-file", "name": "b.txt", "size": 1, "file": {"mimeType": "text/plain"},
			"parentReference": {"id": "parent", "driveId": "b!drive1234567891"}}`)
	}))
	defer srv.Close()
	cc := &CLIContext{
		Logger:       slog.New(slog.DiscardHandler),
		OutputWriter: &bytes.Buffer{},
		StatusWriter: &bytes.Buffer{},
		CfgPath:      config.DefaultConfigPath(),
		GraphBaseURL: srv.URL,
		SharedTarget: sharedTargetForTest(t, selector),
	}
	cmd := newGetCmd()
	cmd.SetContext(context.WithValue(t.Context(), cliContextKey{}, cc))

	err := runGet(cmd, []string{selector, filepath.Join("ro", "b.txt")})

	require.ErrorIs(t, err, os.ErrPermission)
	_, details, found := strings.Cut(commandErrorText(err, true), "\nDetails: ")
	require.True(t, found)
	assert.Regexp(t, `^downloading "`+regexp.QuoteMeta(selector)+
		`": creating the partial file: opening ro/\.onedrive-go-get\.b\.txt[^ ]*\.partial: permission denied$`, details)
	assert.Equal(t, 1, strings.Count(details, selector), details)
}

// A single get of a shared file whose download OneDrive answers with not
// found names the shared item by its selector and suggests no folder to
// list: a selector has none.
//
// Validates: R-6.6.26
func TestRunGet_ASharedFileNotFoundSuggestsNoFolderToList(t *testing.T) {
	setTestDriveHome(t)
	writeTestTokenFile(t, config.DefaultDataDir(), "token_personal_user-example-com.json")

	const selector = "shared:user-example-com:b!drive1234567891:source-item-file"
	const contentPath = "/content/report"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case testSharedFileGetItemPath:
			w.Header().Set("Content-Type", "application/json")
			writeTestResponsef(t, w, `{"id": "source-item-file", "name": "report.txt", "size": 1, "eTag": "etag-1",
				"file": {"mimeType": "text/plain"}, "parentReference": {"id": "parent", "driveId": "b!drive1234567891"},
				"@microsoft.graph.downloadUrl": %q}`, "http://"+r.Host+contentPath)
		case contentPath:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			writeTestResponse(t, w, `{"error": {"code": "itemNotFound", "message": "Item not found"}}`)
		default:
			assert.Fail(t, "unexpected request", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	cc := &CLIContext{
		Logger:       slog.New(slog.DiscardHandler),
		OutputWriter: &bytes.Buffer{},
		StatusWriter: &bytes.Buffer{},
		CfgPath:      config.DefaultConfigPath(),
		GraphBaseURL: srv.URL,
		SharedTarget: sharedTargetForTest(t, selector),
	}
	cmd := newGetCmd()
	cmd.SetContext(context.WithValue(t.Context(), cliContextKey{}, cc))

	err := runGet(cmd, []string{selector, t.TempDir()})

	require.ErrorIs(t, err, graph.ErrNotFound)
	assert.Equal(t, "Error: "+selector+" was not found on OneDrive.", commandErrorText(err, false))
}

// sharedNotFoundServer answers the shared item's own lookup with item and
// every other request (an upload, a listing) with not found.
func sharedNotFoundServer(t *testing.T, itemPath, item string) *httptest.Server {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == itemPath {
			writeTestResponse(t, w, item)
			return
		}
		w.WriteHeader(http.StatusNotFound)
		writeTestResponse(t, w, `{"error": {"code": "itemNotFound", "message": "Item not found"}}`)
	}))
	t.Cleanup(srv.Close)

	return srv
}

// A put to a shared file and a get of a shared folder that OneDrive answers
// with not found name the shared item by its selector and suggest no folder
// to list: 'ls' of what a selector's parent would be lists the user's own
// drive, where the shared item is not.
//
// Validates: R-6.6.26
func TestSharedPutAndFolderGet_NotFoundSuggestsNoFolderToList(t *testing.T) {
	setTestDriveHome(t)
	writeTestTokenFile(t, config.DefaultDataDir(), "token_personal_user-example-com.json")

	newContext := func(graphURL, selector string) *CLIContext {
		return &CLIContext{
			Logger:       slog.New(slog.DiscardHandler),
			OutputWriter: &bytes.Buffer{},
			StatusWriter: &bytes.Buffer{},
			CfgPath:      config.DefaultConfigPath(),
			GraphBaseURL: graphURL,
			SharedTarget: sharedTargetForTest(t, selector),
		}
	}

	t.Run("put to a shared file", func(t *testing.T) {
		const selector = "shared:user-example-com:b!drive1234567891:source-item-file"
		srv := sharedNotFoundServer(t, testSharedFileGetItemPath, `{"id": "source-item-file", "name": "report.txt",
			"size": 1, "eTag": "etag-1", "file": {"mimeType": "text/plain"},
			"parentReference": {"id": "parent", "driveId": "b!drive1234567891"}}`)
		cmd := newPutCmd()
		cmd.SetContext(context.WithValue(t.Context(), cliContextKey{}, newContext(srv.URL, selector)))

		err := runPut(cmd, []string{createTempFile(t, "report.txt", "new"), selector})

		require.ErrorIs(t, err, graph.ErrNotFound)
		assert.Equal(t, "Error: "+selector+" was not found on OneDrive.", commandErrorText(err, false))
	})

	t.Run("get of a shared folder", func(t *testing.T) {
		const selector = "shared:user-example-com:b!drive1234567890:source-item-folder"
		srv := sharedNotFoundServer(t, testSharedFolderGetItemPath, `{"id": "source-item-folder", "name": "Shared Folder",
			"folder": {"childCount": 1}, "parentReference": {"id": "parent", "driveId": "b!drive1234567890"}}`)
		cmd := newGetCmd()
		cmd.SetContext(context.WithValue(t.Context(), cliContextKey{}, newContext(srv.URL, selector)))

		err := runGet(cmd, []string{selector, filepath.Join(t.TempDir(), "Shared Folder")})

		require.ErrorIs(t, err, graph.ErrNotFound)
		assert.Equal(t, "Error: "+selector+" was not found on OneDrive.", commandErrorText(err, false))
	})
}

func createTempFile(t *testing.T, name, content string) string {
	t.Helper()

	dir := t.TempDir()
	path := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}
