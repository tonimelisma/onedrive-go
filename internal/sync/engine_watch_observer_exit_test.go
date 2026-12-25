package sync

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
)

// Validates: R-6.3.8
//
// Losing every observer outside shutdown means watch mode has no source of
// fresh truth left. Continuing would silently look healthy while observing
// nothing, so the runtime must fail instead.
//
//stress:repeat
func TestHandleObserverExit_LastObserverOutsideShutdownReturnsError(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	rt := newEngineFlow(eng.flowInputs())
	rt.resources.activeObservers = 1

	err := rt.handleObserverExit(false)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "stopped watching for changes")
	assert.Equal(t, 0, rt.resources.activeObservers)
}

// Validates: R-6.3.8
func TestHandleObserverExit_RemainingObserverKeepsWatchAlive(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	rt := newEngineFlow(eng.flowInputs())
	rt.resources.activeObservers = 2

	require.NoError(t, rt.handleObserverExit(false))
	assert.Equal(t, 1, rt.resources.activeObservers)
}

// Validates: R-6.3.8
//
// During shutdown the same condition is the expected end state, not a failure.
//
//stress:repeat
func TestHandleObserverExit_LastObserverDuringShutdownIsNotAnError(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	rt := newEngineFlow(eng.flowInputs())
	rt.resources.activeObservers = 1

	require.NoError(t, rt.handleObserverExit(true))
	assert.Equal(t, 0, rt.resources.activeObservers)
}

// Validates: R-6.3.8
//
// A draining runtime reaching zero observers outside shutdown is an invariant
// violation, not an ordinary error path.
//
//stress:repeat
func TestHandleObserverExit_DrainingOutsideShutdownViolatesInvariant(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	rt := newEngineFlow(eng.flowInputs())
	rt.resources.activeObservers = 1
	require.True(t, rt.enterDraining())

	var err error

	assert.Panics(t, func() {
		err = rt.handleObserverExit(false)
	})
	require.NoError(t, err, "the invariant must panic before producing a return value")
}
