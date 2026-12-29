package syncfixture

import (
	"testing"
	gosynctest "testing/synctest"
	"time"
)

func InVirtualTime(t *testing.T, fn func(t *testing.T)) {
	t.Helper()

	gosynctest.Test(t, fn)
}

// VirtualWait lets d of virtual time pass, and returns when everything else is idle: what
// was due by then is done. The caller may then read and write what the program did, since
// Wait is what orders the two; the passing of time alone orders nothing. Only for the one
// goroutine of an InVirtualTime test that drives it.
func VirtualWait(d time.Duration) {
	<-time.After(d)
	gosynctest.Wait()
}
