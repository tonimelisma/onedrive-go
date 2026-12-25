package multisync

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	syncengine "github.com/tonimelisma/onedrive-go/internal/sync"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Validates: R-2.4
func TestMountRunner_Run_Success(t *testing.T) {
	cid := testCanonicalID(t, "personal:test-example-com")
	dr := &MountRunner{
		identity:    testStandaloneMountIdentity(cid),
		logger:      synctest.TestLogger(t),
		displayName: "Test Drive",
	}

	report := &syncengine.Report{
		Mode:      syncdomain.SyncBidirectional,
		Downloads: 3,
		Uploads:   2,
	}

	result := dr.run(t.Context(), func(_ context.Context) (*syncengine.Report, error) {
		return report, nil
	})

	assert.Equal(t, testStandaloneMountIdentity(cid), result.Identity)
	assert.Equal(t, "Test Drive", result.DisplayName)
	require.NoError(t, result.Err)
	require.NotNil(t, result.Report)
	assert.Equal(t, 3, result.Report.Downloads)
	assert.Equal(t, 2, result.Report.Uploads)
}

// Validates: R-2.4
func TestMountRunner_Run_Error(t *testing.T) {
	cid := testCanonicalID(t, "personal:test-example-com")
	dr := &MountRunner{
		identity:    testStandaloneMountIdentity(cid),
		logger:      synctest.TestLogger(t),
		displayName: "Failing Drive",
	}

	errSync := errors.New("delta token expired")

	result := dr.run(t.Context(), func(_ context.Context) (*syncengine.Report, error) {
		return nil, errSync
	})

	assert.Equal(t, testStandaloneMountIdentity(cid), result.Identity)
	assert.Equal(t, "Failing Drive", result.DisplayName)
	require.ErrorIs(t, result.Err, errSync)
	assert.Nil(t, result.Report)
}

// Validates: R-6.8
//
//stress:repeat
func TestMountRunner_Run_Panic(t *testing.T) {
	cid := testCanonicalID(t, "personal:panic-example-com")
	dr := &MountRunner{
		identity:    testStandaloneMountIdentity(cid),
		logger:      synctest.TestLogger(t),
		displayName: "Panic Drive",
	}

	result := dr.run(t.Context(), func(_ context.Context) (*syncengine.Report, error) {
		panic("nil pointer dereference in observer")
	})

	assert.Equal(t, testStandaloneMountIdentity(cid), result.Identity)
	assert.Equal(t, "Panic Drive", result.DisplayName)
	assert.Nil(t, result.Report)
	require.Error(t, result.Err)
	assert.Contains(t, result.Err.Error(), "internal error while syncing Panic Drive")
	assert.Contains(t, result.Err.Error(), "nil pointer dereference in observer")
	assert.Contains(t, result.Err.Error(), "This is a bug")
}

// Validates: R-6.8
//
//stress:repeat
func TestMountRunner_Run_PanicWithError(t *testing.T) {
	cid := testCanonicalID(t, "personal:panic-err-example-com")
	dr := &MountRunner{
		identity:    testStandaloneMountIdentity(cid),
		logger:      synctest.TestLogger(t),
		displayName: "Panic Error Drive",
	}

	errPanic := errors.New("some internal error")

	result := dr.run(t.Context(), func(_ context.Context) (*syncengine.Report, error) {
		panic(errPanic)
	})

	assert.Nil(t, result.Report)
	require.Error(t, result.Err)
	assert.Contains(t, result.Err.Error(), "internal error while syncing Panic Error Drive: some internal error")
}

// The report error is the one user-facing account of a panic; the stack goes
// to the log below WARN so default and --quiet consoles are not flooded.
//
// Validates: R-6.8
//
//stress:repeat
func TestMountRunner_Run_PanicIsLoggedAtErrorWithStack(t *testing.T) {
	capture, logger := synctest.NewLogCapture()
	dr := &MountRunner{
		identity:    testStandaloneMountIdentity(testCanonicalID(t, "personal:panic-log-example-com")),
		displayName: "Panic Log Drive",
		logger:      logger,
	}

	result := dr.run(t.Context(), func(_ context.Context) (*syncengine.Report, error) {
		panic("boom")
	})

	require.Error(t, result.Err)
	assert.Contains(t, result.Err.Error(), "boom")
	logged := capture.AtLeast(slog.LevelError)
	require.Len(t, logged, 1, "a recovered panic is logged once, at Error")
	assert.Contains(t, logged[0].Attrs["stack"], "goroutine", "the stack travels with the record")
	assert.Contains(t, logged[0].Attrs["stack"], "TestMountRunner_Run_PanicIsLoggedAtErrorWithStack",
		"the stack is the panicking goroutine's, captured before it unwinds")
	assert.Equal(t, "Panic Log Drive", logged[0].Attrs["drive"])
	assert.Equal(t, "boom", logged[0].Attrs["panic"])
}

// Validates: R-2.4
//
//stress:repeat
func TestMountRunner_Run_ContextCanceled(t *testing.T) {
	cid := testCanonicalID(t, "personal:cancel-example-com")
	dr := &MountRunner{
		identity:    testStandaloneMountIdentity(cid),
		logger:      synctest.TestLogger(t),
		displayName: "Cancel Drive",
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	result := dr.run(ctx, func(c context.Context) (*syncengine.Report, error) {
		return nil, c.Err()
	})

	require.ErrorIs(t, result.Err, context.Canceled)
	assert.Nil(t, result.Report)
}
