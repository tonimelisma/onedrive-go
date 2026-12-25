package syncfixture

import (
	"testing"
)

// DecideModelSeedEnv names the one seed the decision model plays.
const DecideModelSeedEnv = "ONEDRIVE_GO_DECIDE_SEED"

// DecideSeedVars are the decision model's variables.
func DecideSeedVars() SeedVars {
	return SeedVars{Single: DecideModelSeedEnv, Count: "ONEDRIVE_GO_DECIDE_SEEDS", Start: "ONEDRIVE_GO_DECIDE_SEED_START"}
}

// DecideModelSeeds is the decision model's seeds: the ones the environment
// names, else the first 300, which cost about five seconds with all its mixes.
// A run of one is one goroutine, so the race detector sees all it can in a few.
func DecideModelSeeds(t *testing.T) []uint64 {
	t.Helper()

	count := 300
	if RaceDetectorEnabled {
		count = 20
	}

	return SeedsFromEnv(t, DecideSeedVars(), count)
}
