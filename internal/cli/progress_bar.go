package cli

import (
	"fmt"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/humanunit"
)

const (
	// progressBarCells is a bar's width, and shortBarCells one's that shares
	// an 80-column line with a path.
	progressBarCells = 20
	shortBarCells    = 10
	wholePercent     = 100
)

// percentDone is done of total in whole percent, 100 only when all of it is
// done. A total of zero is an empty file: all of it is done.
func percentDone(done, total int64) int {
	switch {
	case done >= total:
		return wholePercent
	case done <= 0:
		return 0
	default:
		return min(wholePercent-1, int(float64(done)/float64(total)*wholePercent))
	}
}

// progressBar is a bar of cells columns inside its brackets,
// "[=======>            ]". It is ASCII, which every terminal and font has.
func progressBar(done, total int64, cells int) string {
	filled := percentDone(done, total) * cells / wholePercent
	bar := strings.Repeat("=", filled)
	if filled < cells {
		bar += ">"
	}

	return "[" + bar + strings.Repeat(" ", cells-len(bar)) + "]"
}

// bytesOfTotal is "43%  12.0 MB of 28.0 MB", or only the bytes moved when the
// total is not known.
func bytesOfTotal(done, total int64) string {
	if total <= 0 {
		return humanunit.Size(done)
	}

	return fmt.Sprintf("%3d%%  %s of %s", percentDone(done, total), humanunit.Size(done), humanunit.Size(total))
}

// fileProgress redraws one line with a bar for the transfer of one file:
// "Uploading: [=====>       ]  43%  12.0 MB of 28.0 MB".
func (cc *CLIContext) fileProgress(verb string) graph.ProgressFunc {
	return func(done, total int64) {
		cc.Progressf("%s: %s %s", verb, progressBar(done, total, progressBarCells), bytesOfTotal(done, total))
	}
}
