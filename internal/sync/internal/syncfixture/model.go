package syncfixture

import (
	"testing"
)

// PlannerSeedVars are the planner model's variables.
func PlannerSeedVars() SeedVars {
	return SeedVars{Single: PlannerModelSeedEnv, Count: plannerModelSeedsEnv, Start: plannerModelSeedStartEnv}
}

// PlannerModelSeeds is the planner model's seeds: the ones the environment
// names, else the first plannerModelDefaultSeeds (one under -race).
func PlannerModelSeeds(t *testing.T) []uint64 {
	t.Helper()

	count := plannerModelDefaultSeeds
	if RaceDetectorEnabled {
		// The planner model is single-goroutine apart from the store; one
		// seed covers what the race detector can find (see modelRaceSeeds).
		count = 1
	}

	return SeedsFromEnv(t, PlannerSeedVars(), count)
}

const (
	// plannerModelDefaultSeeds is what a plain full-tier run plans: a seed
	// costs about 0.07 s without the race detector (November 2026), so fifty
	// cost a few seconds; the test is exhaustive and never runs under -short.
	plannerModelDefaultSeeds = 50
	PlannerModelSeedEnv      = "ONEDRIVE_GO_PLANNER_SEED"
	plannerModelSeedsEnv     = "ONEDRIVE_GO_PLANNER_SEEDS"
	plannerModelSeedStartEnv = "ONEDRIVE_GO_PLANNER_SEED_START"
)

// DecideModelSeedEnv names the one seed the decision model plays.
const DecideModelSeedEnv = "ONEDRIVE_GO_DECIDE_SEED"

// DecideSeedVars are the variables of the model that knows items by identity.
func DecideSeedVars() SeedVars {
	return SeedVars{Single: DecideModelSeedEnv, Count: "ONEDRIVE_GO_DECIDE_SEEDS", Start: "ONEDRIVE_GO_DECIDE_SEED_START"}
}

// DecideModelSeeds is that model's seeds: the ones the environment names, else
// the first 300, which cost about a second for each of its mixes. It runs in
// one goroutine, so the race detector sees all it can in a few.
func DecideModelSeeds(t *testing.T) []uint64 {
	t.Helper()

	count := 300
	if RaceDetectorEnabled {
		count = 20
	}

	return SeedsFromEnv(t, DecideSeedVars(), count)
}
