package syncfixture

import (
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

func TestBlockScope(
	scopeKey syncdomain.ScopeKey,
	trialInterval time.Duration,
	nextTrialAt time.Time,
) *syncdomain.BlockScope {
	return &syncdomain.BlockScope{
		Key:           scopeKey,
		TrialInterval: trialInterval,
		NextTrialAt:   nextTrialAt,
	}
}
