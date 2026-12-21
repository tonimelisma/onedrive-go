package e2e

import (
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
)

// syncLeftWorkErrorPattern matches the command error of a one-shot sync that
// left work, for one mount ("sync left 2 files unsynced") or for several,
// however the closing count names its drives and shared folders. Only the
// error line counts: the --debug log on the same stream quotes the error too,
// and stays when a settled standing condition takes the error line away.
var syncLeftWorkErrorPattern = regexp.MustCompile(
	`(?m)^Error: .*(?:left \d+ files? unsynced|left files unsynced \(see above\))`)

func TestSyncLeftWorkErrorPattern_ReadsOnlyTheErrorLine(t *testing.T) {
	const record = `time=2026-01-01T00:00:00Z level=INFO msg="command finished" exit_code=1 ` +
		`error="1 of 2 shared folders in 1 selected drive left files unsynced (see above)"` + "\n"

	assert.NotRegexp(t, syncLeftWorkErrorPattern, record)
	assert.Regexp(t, syncLeftWorkErrorPattern,
		record+"Error: 1 of 2 shared folders in 1 selected drive left files unsynced (see above)\n")
	assert.Regexp(t, syncLeftWorkErrorPattern, record+"Error: sync left 2 files unsynced\n")
}
