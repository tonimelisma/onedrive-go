package syncstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

const (
	sqlReadObservationState = `SELECT
				content_drive_id,
				cursor,
				next_full_remote_refresh_at,
				local_truth_complete,
				local_truth_recovery_reason,
				sync_root_bound,
				sync_root_device,
				sync_root_inode,
				sync_root_fsid,
				sync_root_birth_time,
				sync_root_token,
				sync_root_rebind,
				undecided_refresh_streak
			FROM observation_state
			LIMIT 1`
	sqlEnsureObservationStateRow = `INSERT INTO observation_state
		(content_drive_id, cursor, next_full_remote_refresh_at, local_truth_complete, local_truth_recovery_reason)
		SELECT '', '', 0, 0, ''
		WHERE NOT EXISTS (SELECT 1 FROM observation_state)`
)

const (
	RemoteRefreshEnumerateInterval = time.Hour
)

func remoteRefreshIntervalForMode(mode syncdomain.RemoteObservationMode) time.Duration {
	switch mode {
	case syncdomain.RemoteObservationModeDelta:
		return syncdomain.FullRemoteRefreshInterval
	case syncdomain.RemoteObservationModeEnumerate:
		return RemoteRefreshEnumerateInterval
	default:
		return syncdomain.FullRemoteRefreshInterval
	}
}

func applyRemoteRefreshSchedule(state *syncdomain.ObservationState, at time.Time, mode syncdomain.RemoteObservationMode) {
	state.NextFullRemoteRefreshAt = syncdomain.StoredTimeNano(at.Add(remoteRefreshIntervalForMode(mode)))
}

func (s *SyncStore) contentDriveIDForRead(
	ctx context.Context,
	fallback driveid.ID,
) (driveid.ID, error) {
	if cached := s.contentDriveID(); !cached.IsZero() {
		return cached, nil
	}

	contentDriveID, err := contentDriveIDForDB(ctx, s.db)
	if err != nil {
		return driveid.ID{}, err
	}
	if !contentDriveID.IsZero() {
		s.rememberContentDriveID(contentDriveID)
		return contentDriveID, nil
	}

	if !fallback.IsZero() {
		s.rememberContentDriveID(fallback)
		return fallback, nil
	}

	return driveid.ID{}, nil
}

func contentDriveIDForDB(ctx context.Context, runner sqlTxRunner) (driveid.ID, error) {
	var raw string
	if err := runner.QueryRowContext(ctx,
		`SELECT content_drive_id FROM observation_state LIMIT 1`,
	).Scan(&raw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return driveid.ID{}, nil
		}
		return driveid.ID{}, fmt.Errorf("syncstore: reading content drive ID: %w", err)
	}
	if raw == "" {
		return driveid.ID{}, nil
	}

	return driveid.New(raw), nil
}

func ensureMatchingContentDriveID(expected, actual driveid.ID) error {
	if expected.IsZero() || actual.IsZero() {
		return nil
	}
	if expected.Equal(actual) {
		return nil
	}

	return fmt.Errorf("syncstore: the saved sync state belongs to a different OneDrive drive (stored %s, now %s); "+
		"reset it with onedrive-go drive reset-sync-state", actual, expected)
}

func (s *SyncStore) ReadObservationState(ctx context.Context) (*syncdomain.ObservationState, error) {
	state, err := readObservationStateFromTx(ctx, s.db)
	if err != nil {
		return nil, err
	}
	s.rememberContentDriveID(state.ContentDriveID)

	return state, nil
}

func (s *SyncStore) CommitObservationCursor(
	ctx context.Context,
	driveID driveid.ID,
	cursor string,
) (err error) {
	tx, err := beginPerfTx(ctx, s.db)
	if err != nil {
		return fmt.Errorf("syncstore: beginning observation cursor transaction: %w", err)
	}
	defer func() {
		err = finalizeTxRollback(err, tx, "syncstore: rollback observation cursor transaction")
	}()

	state, err := readObservationStateFromTx(ctx, tx)
	if err != nil {
		return err
	}
	if ensureErr := s.ensureContentDriveIDTx(ctx, tx, driveID, state); ensureErr != nil {
		return ensureErr
	}

	previousCursor := state.Cursor
	state.Cursor = cursor
	if writeErr := s.writeObservationStateTx(ctx, tx, state); writeErr != nil {
		return writeErr
	}

	if err = tx.Commit(); err != nil {
		return fmt.Errorf("syncstore: committing observation cursor transaction: %w", err)
	}
	// The cursor is a delta link, which can carry a token: never its value.
	if previousCursor != cursor {
		s.logger.Debug("observation cursor saved",
			slog.String("drive_id", driveID.String()),
			slog.Bool("first", previousCursor == ""),
		)
	}

	return nil
}

func (s *SyncStore) ClearObservationCursor(ctx context.Context) error {
	state, err := s.ReadObservationState(ctx)
	if err != nil {
		return err
	}
	state.Cursor = ""
	return s.replaceObservationState(ctx, state)
}

func (s *SyncStore) MarkFullRemoteRefresh(
	ctx context.Context,
	driveID driveid.ID,
	at time.Time,
	mode syncdomain.RemoteObservationMode,
) error {
	var nextRefresh int64
	err := s.markObservationRefresh(
		ctx,
		driveID,
		"syncstore: beginning full remote refresh transaction",
		"syncstore: rollback full remote refresh transaction",
		"syncstore: committing full remote refresh transaction",
		func(state *syncdomain.ObservationState) {
			applyRemoteRefreshSchedule(state, at, mode)
			nextRefresh = state.NextFullRemoteRefreshAt
		},
	)
	if err != nil {
		return err
	}
	s.logger.Debug("full remote refresh recorded",
		slog.String("drive_id", driveID.String()),
		slog.String("mode", string(mode)),
		storedTimeAttr("next_refresh_at", nextRefresh),
	)

	return nil
}

// RecordFullRefreshOrphans records whether a full refresh left an orphan it
// could not confirm, after MarkFullRemoteRefresh. An undecided orphan makes
// the next full refresh due after undecidedRefreshDelay of the streak of such
// refreshes, so a lookup that keeps failing does not re-enumerate the drive
// every 15 minutes forever; a refresh that decides every orphan ends the
// streak. It reports whether the deadline moved.
func (s *SyncStore) RecordFullRefreshOrphans(
	ctx context.Context,
	driveID driveid.ID,
	at time.Time,
	undecided bool,
) (bool, error) {
	changed := false
	var streakBefore, streak int
	var nextRefresh int64
	err := s.markObservationRefresh(
		ctx,
		driveID,
		"syncstore: beginning undecided-orphan refresh transaction",
		"syncstore: rollback undecided-orphan refresh transaction",
		"syncstore: committing undecided-orphan refresh transaction",
		func(state *syncdomain.ObservationState) {
			streakBefore = state.UndecidedRefreshStreak
			if !undecided {
				state.UndecidedRefreshStreak = 0
				return
			}
			state.UndecidedRefreshStreak++
			streak = state.UndecidedRefreshStreak
			deadline := syncdomain.StoredTimeNano(at.Add(undecidedRefreshDelay(state.UndecidedRefreshStreak)))
			if !syncdomain.StoredTimeIsSet(state.NextFullRemoteRefreshAt) || state.NextFullRemoteRefreshAt > deadline {
				state.NextFullRemoteRefreshAt = deadline
				changed = true
			}
			nextRefresh = state.NextFullRemoteRefreshAt
		},
	)
	if err != nil {
		return changed, err
	}
	switch {
	case undecided:
		s.logger.Debug("full remote refresh left an orphan undecided",
			slog.Int("streak", streak),
			slog.Bool("deadline_moved", changed),
			storedTimeAttr("next_refresh_at", nextRefresh),
		)
	case streakBefore > 0:
		s.logger.Debug("full remote refresh decided every orphan", slog.Int("ended_streak", streakBefore))
	}

	return changed, nil
}

// undecidedRefreshDelay is how soon a full refresh follows the streak-th
// consecutive one that left an orphan undecided: FullRefreshAfterFolderDeleteDelay,
// doubling per refresh, up to the normal cadence.
func undecidedRefreshDelay(streak int) time.Duration {
	delay := syncdomain.FullRefreshAfterFolderDeleteDelay
	for range streak - 1 {
		delay *= 2
		if delay >= syncdomain.FullRemoteRefreshInterval {
			return syncdomain.FullRemoteRefreshInterval
		}
	}

	return delay
}

func (s *SyncStore) ClampFullRemoteRefreshDeadline(
	ctx context.Context,
	driveID driveid.ID,
	notAfter time.Time,
) (bool, error) {
	if notAfter.IsZero() {
		return false, nil
	}

	deadline := syncdomain.StoredTimeNano(notAfter)
	changed := false
	err := s.markObservationRefresh(
		ctx,
		driveID,
		"syncstore: beginning full remote refresh clamp transaction",
		"syncstore: rollback full remote refresh clamp transaction",
		"syncstore: committing full remote refresh clamp transaction",
		func(state *syncdomain.ObservationState) {
			if !syncdomain.StoredTimeIsSet(state.NextFullRemoteRefreshAt) || state.NextFullRemoteRefreshAt > deadline {
				state.NextFullRemoteRefreshAt = deadline
				changed = true
			}
		},
	)
	if err == nil && changed {
		s.logger.Debug("full remote refresh pulled forward",
			slog.String("drive_id", driveID.String()),
			storedTimeAttr("next_refresh_at", deadline),
		)
	}

	return changed, err
}

func (s *SyncStore) markObservationRefresh(
	ctx context.Context,
	driveID driveid.ID,
	beginMessage string,
	rollbackMessage string,
	commitMessage string,
	update func(*syncdomain.ObservationState),
) (err error) {
	tx, err := beginPerfTx(ctx, s.db)
	if err != nil {
		return fmt.Errorf("%s: %w", beginMessage, err)
	}
	defer func() {
		err = finalizeTxRollback(err, tx, rollbackMessage)
	}()

	state, err := readObservationStateFromTx(ctx, tx)
	if err != nil {
		return err
	}
	if ensureErr := s.ensureContentDriveIDTx(ctx, tx, driveID, state); ensureErr != nil {
		return ensureErr
	}

	update(state)
	if writeErr := s.writeObservationStateTx(ctx, tx, state); writeErr != nil {
		return writeErr
	}

	if commitErr := tx.Commit(); commitErr != nil {
		return fmt.Errorf("%s: %w", commitMessage, commitErr)
	}

	return nil
}

func (s *SyncStore) contentDriveID() driveid.ID {
	s.contentDriveMu.RLock()
	defer s.contentDriveMu.RUnlock()

	return s.cachedContentDriveID
}

func (s *SyncStore) rememberContentDriveID(id driveid.ID) {
	if id.IsZero() {
		return
	}

	s.contentDriveMu.Lock()
	defer s.contentDriveMu.Unlock()

	s.cachedContentDriveID = id
}

func readObservationStateFromTx(
	ctx context.Context,
	tx sqlTxRunner,
) (*syncdomain.ObservationState, error) {
	// The schema makes the one observation_state row when the store opens,
	// and writeObservationStateToTx replaces it inside its own transaction,
	// so a read only reads: a read that ensured the row took the write lock.
	var (
		contentDriveID string
		state          syncdomain.ObservationState
		localComplete  int
		rootBound      int
		rootDevice     int64
		rootInode      int64
		rootFSID       int64
		rootBirthTime  int64
		rootToken      string
		rootRebind     int
	)

	if err := tx.QueryRowContext(ctx, sqlReadObservationState).Scan(
		&contentDriveID,
		&state.Cursor,
		&state.NextFullRemoteRefreshAt,
		&localComplete,
		&state.LocalTruthRecoveryReason,
		&rootBound,
		&rootDevice,
		&rootInode,
		&rootFSID,
		&rootBirthTime,
		&rootToken,
		&rootRebind,
		&state.UndecidedRefreshStreak,
	); err != nil {
		return nil, fmt.Errorf("syncstore: reading observation_state: %w", err)
	}
	state.LocalTruthComplete = localComplete != 0
	state.SyncRootIdentity = syncRootIdentityFromColumns(rootBound, rootDevice, rootInode, rootFSID, rootBirthTime, rootToken)
	state.SyncRootRebind = rootRebind != 0

	if contentDriveID != "" {
		state.ContentDriveID = driveid.New(contentDriveID)
	}

	return &state, nil
}

func (s *SyncStore) ensureContentDriveIDTx(
	ctx context.Context,
	tx sqlTxRunner,
	driveID driveid.ID,
	state *syncdomain.ObservationState,
) error {
	if driveID.IsZero() {
		return nil
	}

	if state.ContentDriveID.IsZero() {
		state.ContentDriveID = driveID
		if err := s.writeObservationStateTx(ctx, tx, state); err != nil {
			return err
		}
		s.rememberContentDriveID(driveID)
		return nil
	}

	if err := ensureMatchingContentDriveID(driveID, state.ContentDriveID); err != nil {
		return err
	}

	s.rememberContentDriveID(state.ContentDriveID)
	return nil
}

func (s *SyncStore) writeObservationStateTx(
	ctx context.Context,
	tx sqlTxRunner,
	state *syncdomain.ObservationState,
) error {
	if err := writeObservationStateToTx(ctx, tx, state); err != nil {
		return err
	}

	if !state.ContentDriveID.IsZero() {
		s.rememberContentDriveID(state.ContentDriveID)
	}

	return nil
}

func writeObservationStateToTx(
	ctx context.Context,
	tx sqlTxRunner,
	state *syncdomain.ObservationState,
) error {
	rootIdentity := state.SyncRootIdentity
	if rootIdentity == nil {
		rootIdentity = &synctree.RootIdentity{}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM observation_state`); err != nil {
		return fmt.Errorf("syncstore: clearing observation_state before write: %w", err)
	}

	if _, err := tx.ExecContext(ctx,
		`INSERT INTO observation_state
			(content_drive_id, cursor, next_full_remote_refresh_at, local_truth_complete, local_truth_recovery_reason,
			 sync_root_bound, sync_root_device, sync_root_inode, sync_root_fsid, sync_root_birth_time,
			 sync_root_token, sync_root_rebind, undecided_refresh_streak)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		state.ContentDriveID.String(),
		state.Cursor,
		state.NextFullRemoteRefreshAt,
		boolInt(state.LocalTruthComplete),
		state.LocalTruthRecoveryReason,
		boolInt(state.SyncRootIdentity != nil),
		int64(rootIdentity.Device),
		int64(rootIdentity.Inode),
		int64(rootIdentity.FileSystemID),
		rootIdentity.BirthTime,
		rootIdentity.Token,
		boolInt(state.SyncRootRebind),
		state.UndecidedRefreshStreak,
	); err != nil {
		return fmt.Errorf("syncstore: writing observation_state: %w", err)
	}

	return nil
}

func syncRootIdentityFromColumns(bound int, device, inode, fsid, birthTime int64, token string) *synctree.RootIdentity {
	if bound == 0 {
		return nil
	}

	return &synctree.RootIdentity{
		Device:       uint64(device),
		Inode:        uint64(inode),
		FileSystemID: uint64(fsid),
		BirthTime:    birthTime,
		Token:        token,
	}
}

// bindSyncRootIdentityTx records the fingerprint of the local folder this
// state belongs to, inside the transaction that commits the local snapshot
// taken of it. It never overwrites an existing binding: replacing it is the
// explicit rebind decision (ClearSyncRootIdentity), never a side effect of a
// scan that may itself be looking at the wrong folder.
//
// It returns the identity the store holds afterwards: the new one, or the
// one already recorded.
func bindSyncRootIdentityTx(
	ctx context.Context,
	tx sqlTxRunner,
	identity synctree.RootIdentity,
) (*synctree.RootIdentity, error) {
	state, err := readObservationStateFromTx(ctx, tx)
	if err != nil {
		return nil, err
	}
	if state.SyncRootIdentity != nil {
		return state.SyncRootIdentity, nil
	}
	bound := identity
	state.SyncRootIdentity = &bound
	state.SyncRootRebind = false
	if err := writeObservationStateToTx(ctx, tx, state); err != nil {
		return nil, err
	}
	return &bound, nil
}

// ClearSyncRootIdentity forgets the recorded sync-folder fingerprint and
// allows the next start to bind the folder it finds even with a non-empty
// baseline. It is the explicit rebind the user asks for after moving or
// restoring the sync folder on purpose.
// It keeps the recorded mount points (mount_boundaries): they are what tells
// a disk that is not mounted inside the folder from deleted content, and
// forgetting them would let the next sync delete that content on OneDrive.
// A disk gone for good is let go of by removing its folder, which the next
// snapshot prunes (recordMountBoundariesTx).
func (s *SyncStore) ClearSyncRootIdentity(ctx context.Context) error {
	wasBound := false
	if err := s.updateObservationState(ctx, func(state *syncdomain.ObservationState) {
		wasBound = state.SyncRootIdentity != nil
		state.SyncRootIdentity = nil
		state.SyncRootRebind = true
	}); err != nil {
		return err
	}
	s.logger.Debug("sync folder identity cleared; the next start binds the folder it finds",
		slog.Bool("was_bound", wasBound))

	return nil
}

func (s *SyncStore) MarkLocalTruthSuspect(ctx context.Context, reason string) error {
	wasComplete := false
	if err := s.updateObservationState(ctx, func(state *syncdomain.ObservationState) {
		wasComplete = state.LocalTruthComplete
		state.LocalTruthComplete = false
		state.LocalTruthRecoveryReason = reason
	}); err != nil {
		return err
	}
	s.logger.Debug("local truth marked suspect; a full local scan restores it",
		slog.String("reason", reason), slog.Bool("was_complete", wasComplete))

	return nil
}

func (s *SyncStore) updateObservationState(
	ctx context.Context,
	update func(*syncdomain.ObservationState),
) (err error) {
	tx, err := beginPerfTx(ctx, s.db)
	if err != nil {
		return fmt.Errorf("syncstore: begin observation-state update tx: %w", err)
	}
	defer func() {
		err = finalizeTxRollback(err, tx, "syncstore: rollback observation-state update tx")
	}()

	state, err := readObservationStateFromTx(ctx, tx)
	if err != nil {
		return err
	}
	update(state)
	if writeErr := s.writeObservationStateTx(ctx, tx, state); writeErr != nil {
		return writeErr
	}

	if err = tx.Commit(); err != nil {
		return fmt.Errorf("syncstore: commit observation-state update tx: %w", err)
	}

	return nil
}

func (s *SyncStore) replaceObservationState(ctx context.Context, state *syncdomain.ObservationState) (err error) {
	tx, err := beginPerfTx(ctx, s.db)
	if err != nil {
		return fmt.Errorf("syncstore: begin observation-state replace tx: %w", err)
	}
	defer func() {
		err = finalizeTxRollback(err, tx, "syncstore: rollback observation-state replace tx")
	}()

	if writeErr := s.writeObservationStateTx(ctx, tx, state); writeErr != nil {
		return writeErr
	}

	if err = tx.Commit(); err != nil {
		return fmt.Errorf("syncstore: commit observation-state replace tx: %w", err)
	}

	return nil
}

// BaselineEntryCount counts synced (non-root) baseline rows.
func (s *SyncStore) BaselineEntryCount(ctx context.Context) (int, error) {
	var count int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM baseline WHERE item_type <> 'root'`,
	).Scan(&count); err != nil {
		return 0, fmt.Errorf("syncstore: counting baseline rows: %w", err)
	}
	return count, nil
}
