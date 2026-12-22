package syncsched

import (
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

const localScopeTrialInterval = 60 * time.Second

// TrialInterval is how long a block scope waits for its next trial: exactly
// as long as the server asked for, or a fixed minute when it did not say.
func TrialInterval(retryAfter time.Duration) time.Duration {
	if retryAfter > 0 {
		return retryAfter
	}

	return localScopeTrialInterval
}

// TrialOutcome is what the result of a scope's trial does to the scope.
type TrialOutcome int

const (
	TrialOutcomeRelease TrialOutcome = iota
	TrialOutcomeExtend
	// TrialOutcomeRearmOrDiscard: the trial told nothing about the scope,
	// which tries again while it still blocks work, and is dropped otherwise.
	TrialOutcomeRearmOrDiscard
	TrialOutcomeShutdown
	TrialOutcomeFatal
)

// EvaluateTrialOutcome is the outcome of a trial of trialScopeKey that ended
// in decision.
func EvaluateTrialOutcome(trialScopeKey syncdomain.ScopeKey, decision *syncdomain.ResultDecision) TrialOutcome {
	switch decision.TrialHint {
	case syncdomain.TrialHintRelease:
		return TrialOutcomeRelease
	case syncdomain.TrialHintExtendOnMatchingScope:
		if !decision.ScopeEvidence.IsZero() && decision.ScopeEvidence == trialScopeKey {
			return TrialOutcomeExtend
		}

		return TrialOutcomeRearmOrDiscard
	case syncdomain.TrialHintReclassify:
		return TrialOutcomeRearmOrDiscard
	case syncdomain.TrialHintShutdown:
		return TrialOutcomeShutdown
	case syncdomain.TrialHintFatal:
		return TrialOutcomeFatal
	}

	panic("unknown trial hint")
}
