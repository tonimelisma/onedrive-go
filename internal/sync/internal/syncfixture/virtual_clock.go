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
// was due by then is done. The caller may then read what the program wrote, and write what
// it read, since Wait orders what the program did before what the caller does next. It does
// not order the other way, and neither does the passing of time: what the caller writes for
// the program to read later needs an atomic, a lock, or a channel that tells the program.
// Only for the one goroutine of an InVirtualTime test that drives it.
func VirtualWait(d time.Duration) {
	<-time.After(d)
	gosynctest.Wait()
}
