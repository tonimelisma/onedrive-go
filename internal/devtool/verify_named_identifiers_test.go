package devtool

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Validates: R-6.10.13, R-6.10.44
//
// A design doc or a Go comment that names Go code which was renamed or
// deleted explains the program by something a reader cannot find. A test cited
// as evidence for a requirement is such a name, and a string that spells it
// does not make it exist.
func TestNamedIdentifiers_ALeftoverNameIsFound(t *testing.T) {
	t.Parallel()

	const source = `package watch

import (
	"net/http"

	"github.com/tonimelisma/onedrive-go/internal/other"
)

type fileWatcher struct {
	DownloadURL string ` + "`json:\"downloadUrl\"`" + `
}

func (w *fileWatcher) startLoop() { http.NewRequest("GET", "itemNotFound", nil); other.Do() }
`
	const watchTest = "package watch\n\nfunc TestStartLoop_Ends(t *testing.T) {}\n"
	for name, tc := range map[string]struct {
		path, text string
		want       string
	}{
		"a doc's function": {
			path: "docs/design/watch.md", text: "# Watch\n\nThe loop starts in `startOldLoop`.\n",
			want: "docs/design/watch.md:3: startOldLoop",
		},
		"a doc's method": {
			path: "docs/design/watch.md", text: "See `fileWatcher.stopLoop()`.\n",
			want: "docs/design/watch.md:1: stopLoop",
		},
		"a doc's type behind a pointer": {
			path: "docs/design/watch.md", text: "A `*oldWatcher` owns it.\n",
			want: "docs/design/watch.md:1: oldWatcher",
		},
		"a comment's call": {
			path: "internal/watch/more.go", text: "package watch\n\n// The timer is armed by stopLoop(ctx).\nvar x = 1\n",
			want: "internal/watch/more.go:3: stopLoop",
		},
		"a comment's name in parentheses": {
			path: "internal/watch/more_test.go", text: "package watch\n\n/*\nThe loop is ours\n(fileWatcher.runOldLoop).\n*/\nvar x = 1\n",
			want: "internal/watch/more_test.go:5: runOldLoop",
		},
		"a name only a test's string still holds": {
			path: "internal/watch/more_test.go", text: "package watch\n\n// It ends (stopLoop).\nvar x = \"stopLoop\"\n",
			want: "internal/watch/more_test.go:3: stopLoop",
		},
		"a doc's cited test": {
			path: "docs/design/watch.md", text: "# Watch\n\n| Behavior | Evidence |\n| a | `TestStartLoop_Ends`, `TestStartLoop_Gone` |\n",
			want: "docs/design/watch.md:4: TestStartLoop_Gone",
		},
		"a comment's cited test": {
			path: "internal/watch/more.go", text: "package watch\n\n// The loop ends (TestStartLoop_Gone).\nvar x = 1\n",
			want: "internal/watch/more.go:3: TestStartLoop_Gone",
		},
		"a cited test only a string still holds": {
			path: "internal/watch/more.go", text: "package watch\n\n// The loop ends (TestStartLoop_Gone).\nvar x = \"TestStartLoop_Gone\"\n",
			want: "internal/watch/more.go:3: TestStartLoop_Gone",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			writeOutputBoundaryFixture(t, root, "internal/watch/watch.go", source)
			writeOutputBoundaryFixture(t, root, "internal/watch/watch_test.go", watchTest)
			writeOutputBoundaryFixture(t, root, tc.path, tc.text)

			var out bytes.Buffer
			err := runNamedIdentifiers(t.Context(), nil, root, nil, &out, &out)

			require.ErrorContains(t, err, "  "+tc.want+"\n")
		})
	}
}

// Validates: R-6.10.44
//
// What is no Go name of this repository is none of the rule's business.
func TestNamedIdentifiers_OtherNamesAreLeftAlone(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeOutputBoundaryFixture(t, root, "internal/watch/watch.go", `package watch

import "net/http"

// startLoop follows @odata.nextLink (startLoop), as http.ResponseController(w)
// does on macOS, and Graph answers "itemNotFound" (itemNotFound).
func startLoop() { http.NewRequest("GET", "itemNotFound", nil) }
`)
	writeOutputBoundaryFixture(t, root, "docs/design/watch.md",
		"`startLoop` and `startLoop()` read `itemNotFound`, `http.ResponseController`, `retry_work.blocked`,\n"+
			"`vMAJOR.MINOR.PATCH`, `ignore_dotfiles`, `--dry-run`, `Test`, `Testing`, `ExecReload=` and `...NoFollow`; oldLoop is prose.\n")
	for _, record := range []string{"docs/adr/0001-loop.md", "docs/research/2026-01-01-loop.md", "docs/reference/live-incidents.md"} {
		writeOutputBoundaryFixture(t, root, record, "`stopLoop()` was here.\n")
	}

	var out bytes.Buffer
	require.NoError(t, runNamedIdentifiers(t.Context(), nil, root, nil, &out, &out), out.String())
}

// Validates: R-6.10.44
func TestNamedIdentifiers_OfTheRepositoryExist(t *testing.T) {
	t.Parallel()

	violations, err := findDeadNames(repoRootForTest(t))
	require.NoError(t, err)
	assert.Empty(t, violations)
}
