package cli

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// libraryGraph is the site listing's fake, which also answers a site read by its
// path: Harbor is at /sites/harbor. An answer of answers, by its path, comes before
// the fake's.
func libraryGraph(t *testing.T, fake siteListingFake, answers map[string]string) string {
	t.Helper()

	listing := siteListingHandler(t, fake)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer, found := answers[r.URL.Path]
		switch {
		case found:
			writeTestResponse(t, w, answer)
		case r.URL.Path == "/sites/root":
			writeTestResponse(t, w, `{"id":"site-root","displayName":"Example","webUrl":"https://example.com"}`)
		case r.URL.Path == "/sites/example.com:/sites/harbor":
			writeTestResponse(t, w,
				`{"id":"site-harbor","displayName":"Harbor Team","name":"harbor","webUrl":"https://example.com/sites/harbor"}`)
		case strings.HasPrefix(r.URL.Path, "/sites/example.com:/"):
			w.WriteHeader(http.StatusNotFound)
		default:
			listing(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	return srv.URL
}

// addLibrary runs `drive add` for library against graphURL.
func addLibrary(t *testing.T, graphURL, library string) error {
	t.Helper()

	_, cc := startSiteListing(t, graphURL, CLIFlags{})
	cc.CfgPath = config.DefaultConfigPath()

	return runDriveAddWithContext(t.Context(), cc, []string{library})
}

// A SharePoint library has a drive ID of its own, which nothing but OneDrive
// can tell. drive add asks for it and records it, so the drive it adds can be
// opened.
//
// Validates: R-3.2.3, R-3.3.5
func TestDriveAdd_RecordsTheDriveIDOfASharePointLibrary(t *testing.T) {
	signInSiteListingAccount(t)
	library := synctest.CanonicalID(siteListingTestHarborLibrary)

	require.NoError(t, addLibrary(t, libraryGraph(t, siteListingFake{}, nil), siteListingTestHarborLibrary))

	resolved, err := config.ResolveDrive(config.EnvOverrides{},
		config.CLIOverrides{ConfigPath: config.DefaultConfigPath(), Drive: library.String()}, testDriveLogger(t))
	require.NoError(t, err)
	assert.Equal(t, driveid.New("library-harbor"), resolved.DriveID)

	// The record holds it now, so adding the drive again asks nothing.
	offline := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Fail(t, "unexpected request", r.URL.Path)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer offline.Close()
	require.NoError(t, addLibrary(t, offline.URL, siteListingTestHarborLibrary))
	record, found := loadCatalogDrive(t, library)
	require.True(t, found)
	assert.Equal(t, driveid.New("library-harbor").String(), record.RemoteDriveID, "the record keeps the ID")
}

// Microsoft Graph does not promise one spelling of a site's ID. A site that its
// path and the search give in two is still one site with one library.
//
// Validates: R-3.2.3
func TestDriveAdd_ASiteInTwoSpellingsHasOneLibrary(t *testing.T) {
	signInSiteListingAccount(t)

	graphURL := libraryGraph(t, siteListingFake{}, map[string]string{
		testGraphSitesPath:          `{"value":[{"id":"SITE-Harbor","name":"harbor","webUrl":"https://example.com/sites/harbor"}]}`,
		"/sites/SITE-Harbor/drives": `{"value":[{"id":"LIBRARY-Harbor","name":"Documents","driveType":"documentLibrary"}]}`,
	})
	require.NoError(t, addLibrary(t, graphURL, siteListingTestHarborLibrary))

	record, found := loadCatalogDrive(t, synctest.CanonicalID(siteListingTestHarborLibrary))
	require.True(t, found)
	assert.Equal(t, driveid.New("library-harbor").String(), record.RemoteDriveID)
}

// The site search is a free text search, and which properties it reads is not
// documented. A site it does not give for its URL name is found by its path.
//
// Validates: R-3.2.3
func TestDriveAdd_FindsALibraryWhoseSiteTheSearchDoesNotGive(t *testing.T) {
	signInSiteListingAccount(t)

	graphURL := libraryGraph(t, siteListingFake{}, map[string]string{testGraphSitesPath: `{"value":[]}`})
	require.NoError(t, addLibrary(t, graphURL, siteListingTestHarborLibrary))

	record, found := loadCatalogDrive(t, synctest.CanonicalID(siteListingTestHarborLibrary))
	require.True(t, found)
	assert.Equal(t, driveid.New("library-harbor").String(), record.RemoteDriveID)
}

// A library whose drive ID cannot be told is not added: nothing could open it,
// and of two that go by the same names the wrong one could be synced.
//
// Validates: R-3.2.3, R-3.3.5
func TestDriveAdd_AddsNoSharePointLibraryItCannotTell(t *testing.T) {
	const (
		otherLibraries = "/sites/site-other-harbor/drives"
		otherDocuments = `{"value":[{"id":"library-other","name":"Documents","driveType":"documentLibrary"}]}`
	)

	for name, tc := range map[string]struct {
		library string
		fake    siteListingFake
		answers map[string]string
		want    string
	}{
		"no such library": {
			library: "sharepoint:user-example-com:harbor:Reports", want: "found no library Reports in a SharePoint site harbor",
		},
		"a site of another name": {
			library: "sharepoint:user-example-com:harb:Documents", want: "found no library Documents in a SharePoint site harb;",
		},
		"libraries not listed": {
			library: siteListingTestHarborLibrary, fake: siteListingFake{refuseHarbor: true},
			want: "could not list the libraries of SharePoint site Harbor Team: access denied",
		},
		"search refused": {
			library: siteListingTestHarborLibrary, fake: siteListingFake{refuseSiteSearch: true},
			want: "find SharePoint site harbor",
		},
		"another of the same names below a site": {
			library: siteListingTestHarborLibrary, answers: map[string]string{
				testGraphSitesPath: `{"value":[{"id":"site-other-harbor","name":"harbor","webUrl":"https://example.com/teams/port/harbor"}]}`,
				otherLibraries:     otherDocuments,
			},
			want: "more than one library is named Documents in a SharePoint site named harbor",
		},
		"two of the same names": {
			library: siteListingTestHarborLibrary, answers: map[string]string{
				"/sites/example.com:/teams/harbor": `{"id":"site-other-harbor","name":"harbor","webUrl":"https://example.com/teams/harbor"}`,
				otherLibraries:                     otherDocuments,
			},
			want: "more than one library is named Documents in a SharePoint site named harbor",
		},
	} {
		t.Run(name, func(t *testing.T) {
			signInSiteListingAccount(t)

			require.ErrorContains(t, addLibrary(t, libraryGraph(t, tc.fake, tc.answers), tc.library), tc.want)

			assert.NoFileExists(t, config.DefaultConfigPath())
			_, found := loadCatalogDrive(t, synctest.CanonicalID(tc.library))
			assert.False(t, found)
		})
	}
}
