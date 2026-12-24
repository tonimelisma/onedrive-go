package sync

import (
	"cmp"
	"math/rand/v2"
	"os"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	stdsync "sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Dispatch-order control for tests. The engine's ready frontier
// normally leaves in the order the steps were taken and runs on a pool of workers, so
// a bug that depends on which ready action runs first could pass by timing.
// A test can pin the order -- forward, reversed or a seeded shuffle -- and
// serialize the workers so the order is also the execution order.

// dispatchOrderForward sorts a frontier by action ID, which is plan order:
// the canonical order the other two permute.
func dispatchOrderForward(frontier []*syncdomain.TrackedAction) []*syncdomain.TrackedAction {
	slices.SortStableFunc(frontier, func(a, b *syncdomain.TrackedAction) int {
		return compareInt64(a.ID, b.ID)
	})

	return frontier
}

// dispatchOrderCanonical sorts a frontier by what its actions do (type,
// path, old path), then by action ID. A seeded shuffle permutes this order,
// not plan order: the planner's order of actions that do not depend on each
// other is not part of its contract, and a shuffle of it replayed one seed
// differently run to run (chaos seed 50).
func dispatchOrderCanonical(frontier []*syncdomain.TrackedAction) []*syncdomain.TrackedAction {
	slices.SortStableFunc(frontier, func(a, b *syncdomain.TrackedAction) int {
		return cmp.Or(
			cmp.Compare(a.Action.Type.String(), b.Action.Type.String()),
			cmp.Compare(a.Action.Path, b.Action.Path),
			cmp.Compare(a.Action.OldPath, b.Action.OldPath),
			compareInt64(a.ID, b.ID),
		)
	})

	return frontier
}

func dispatchOrderReverse(frontier []*syncdomain.TrackedAction) []*syncdomain.TrackedAction {
	dispatchOrderForward(frontier)
	slices.Reverse(frontier)

	return frontier
}

// dispatchOrderShuffle permutes each frontier with one seeded generator, so
// the same seed reproduces the same order run after run.
func dispatchOrderShuffle(seed uint64) func([]*syncdomain.TrackedAction) []*syncdomain.TrackedAction {
	var mu stdsync.Mutex
	rng := rand.New(rand.NewPCG(seed, seed^0x5851f42d4c957f2d)) //nolint:gosec // deterministic test RNG

	return func(frontier []*syncdomain.TrackedAction) []*syncdomain.TrackedAction {
		dispatchOrderCanonical(frontier)
		mu.Lock()
		defer mu.Unlock()
		rng.Shuffle(len(frontier), func(i, j int) { frontier[i], frontier[j] = frontier[j], frontier[i] })

		return frontier
	}
}

func compareInt64(a, b int64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}

// parseDispatchOrder turns an order name into the engine hook.
func parseDispatchOrder(t *testing.T, name string) func([]*syncdomain.TrackedAction) []*syncdomain.TrackedAction {
	t.Helper()

	switch {
	case name == "forward":
		return dispatchOrderForward
	case name == "reverse":
		return dispatchOrderReverse
	case strings.HasPrefix(name, "shuffle:"):
		seed, err := strconv.ParseUint(strings.TrimPrefix(name, "shuffle:"), 10, 64)
		require.NoError(t, err, syncfixture.DispatchOrderEnv)
		return dispatchOrderShuffle(seed)
	default:
		require.Failf(t, "unknown dispatch order", "%s=%q: want forward, reverse or shuffle:<seed>", syncfixture.DispatchOrderEnv, name)
		return nil
	}
}

// registeredDispatchOrders maps a test name to the order engines built under
// it (or its subtests) use.
//
//nolint:gochecknoglobals // a registry test engines consult by test name; newTestEngine has no other way to learn its test's order
var registeredDispatchOrders stdsync.Map

// runUnderDispatchOrder runs fn as t with every engine it builds dispatching
// in the named order on one worker.
func runUnderDispatchOrder(t *testing.T, order string, fn func(*testing.T)) {
	t.Helper()

	registeredDispatchOrders.Store(t.Name(), order)
	t.Cleanup(func() { registeredDispatchOrders.Delete(t.Name()) })
	fn(t)
}

// applyRegisteredDispatchOrder gives a test engine the order registered for
// its test or an ancestor, else the one DispatchOrderEnv names.
func applyRegisteredDispatchOrder(t *testing.T, eng *Engine) {
	t.Helper()

	order := os.Getenv(syncfixture.DispatchOrderEnv)
	for name := t.Name(); name != ""; name = parentTestName(name) {
		if registered, ok := registeredDispatchOrders.Load(name); ok {
			if name, isString := registered.(string); isString {
				order = name
			}
			break
		}
	}
	if order == "" {
		return
	}
	eng.hooks.dispatchOrder = parseDispatchOrder(t, order)
	eng.hooks.serializeWorkers = true
}

func parentTestName(name string) string {
	i := strings.LastIndex(name, "/")
	if i < 0 {
		return ""
	}

	return name[:i]
}

// packageTests are the tests of this binary, which TestMain takes from the
// testing package.
//
//nolint:gochecknoglobals // set once by TestMain, before any test runs
var packageTests []testing.InternalTest

func TestMain(m *testing.M) {
	packageTests = testsOf(m)
	os.Exit(m.Run())
}

// testsOf are the tests go test generated m with. The testing package has no
// accessor for them, so this reads m's own field; should it ever change,
// nothing is read, and TestRunOnceScenarios_AreThePackagesOwnTests fails.
func testsOf(m *testing.M) []testing.InternalTest {
	field := reflect.ValueOf(m).Elem().FieldByName("tests")
	if !field.IsValid() || field.Type() != reflect.TypeFor[[]testing.InternalTest]() {
		return nil
	}

	return *(*[]testing.InternalTest)(field.Addr().UnsafePointer())
}

// runOnceScenarios is every TestRunOnce_ scenario except the model test,
// which has its own determinism check. TestReverseDispatch_RunOnceScenariosPass
// runs each once with the frontier reversed on one worker, and
// TestCaseInsensitiveVolume_RunOnceScenariosPass once on an emulated volume.
func runOnceScenarios() []testing.InternalTest {
	var scenarios []testing.InternalTest
	for _, test := range packageTests {
		if strings.HasPrefix(test.Name, "TestRunOnce_") && test.Name != "TestRunOnce_RandomizedBidirectionalEditsConverge" {
			scenarios = append(scenarios, test)
		}
	}

	return scenarios
}

// Validates: R-6.10.31
//
// The scenarios are read from the test binary itself, so a new one is run
// reversed and on the emulated volume without being listed anywhere.
func TestRunOnceScenarios_AreThePackagesOwnTests(t *testing.T) {
	t.Parallel()

	names := map[string]bool{}
	for _, scenario := range runOnceScenarios() {
		require.NotNil(t, scenario.F, scenario.Name)
		names[scenario.Name] = true
	}
	assert.True(t, names[testFuncName(TestRunOnce_UsesRunStateOnlyFromItsGoroutine)], "%d scenarios", len(names))
	assert.False(t, names[testFuncName(TestRunOnce_RandomizedBidirectionalEditsConverge)], "the model test")
	assert.False(t, names[t.Name()], "a test of another name")
}

// reverseDispatchSampleStride is the share of the scenarios a run outside
// the full tier re-runs reversed (syncfixture.FullTier): every one is a
// second run of a scenario the suite already ran.
const reverseDispatchSampleStride = 8

// Validates: R-2.17.1, R-6.10.31
func TestReverseDispatch_RunOnceScenariosPass(t *testing.T) {
	syncfixture.SkipInShort(t)
	t.Parallel()

	stride := 1
	if !syncfixture.FullTier() {
		stride = reverseDispatchSampleStride
	}
	for i, scenario := range runOnceScenarios() {
		if i%stride != 0 {
			continue
		}
		t.Run(scenario.Name, func(t *testing.T) {
			runUnderDispatchOrder(t, "reverse", scenario.F)
		})
	}
}

func testFuncName(fn func(*testing.T)) string {
	full := runtime.FuncForPC(reflect.ValueOf(fn).Pointer()).Name()

	return full[strings.LastIndex(full, ".")+1:]
}
