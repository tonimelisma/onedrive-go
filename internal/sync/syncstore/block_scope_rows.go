package syncstore

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

const sqlSelectBlockScopeRows = `SELECT scope_key, trial_interval, last_try_at, wait, slow_start_threshold
	FROM block_scopes`

// scanBlockScopeRow is a scope without a key for a row whose key is none this
// version knows.
func scanBlockScopeRow(rows *sql.Rows) (*syncdomain.BlockScope, error) {
	var (
		wireKey            string
		intervalNano       int64
		lastTryNano        int64
		waitNano           int64
		slowStartThreshold int
	)

	if err := scanRow(rows, &wireKey, &intervalNano, &lastTryNano, &waitNano, &slowStartThreshold); err != nil {
		return nil, err
	}

	key := syncdomain.ParseScopeKey(wireKey)
	if key.IsZero() {
		return &syncdomain.BlockScope{}, nil
	}
	if syncdomain.DescribeScopeKey(key).IsZero() {
		return nil, fmt.Errorf("unknown scope key %q", wireKey)
	}
	if !key.PersistsInBlockScopes() {
		return nil, fmt.Errorf("read boundary scope %q belongs in observation_issues, not block_scopes", wireKey)
	}

	nextTrialAt := time.Time{}
	if syncdomain.StoredTimeIsSet(lastTryNano) {
		nextTrialAt = time.Unix(0, lastTryNano+waitNano).UTC()
	}

	return &syncdomain.BlockScope{
		Key:                key,
		TrialInterval:      time.Duration(intervalNano),
		NextTrialAt:        nextTrialAt,
		SlowStartThreshold: slowStartThreshold,
	}, nil
}

func queryBlockScopeRowsWithRunner(ctx context.Context, runner sqlTxRunner) ([]*syncdomain.BlockScope, error) {
	scopes := []*syncdomain.BlockScope{}
	err := forEachRow(ctx, runner, "block_scopes", sqlSelectBlockScopeRows, nil, func(rows *sql.Rows) error {
		scope, err := scanBlockScopeRow(rows)
		if err == nil && !scope.Key.IsZero() {
			scopes = append(scopes, scope)
		}

		return err
	})
	if err != nil {
		return nil, err
	}

	return scopes, nil
}
