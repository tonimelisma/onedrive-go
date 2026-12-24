package syncexec

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-2.11.11
func TestConflictCopyPath_OrdinalAndLongExtensionStayWithinNameMax(t *testing.T) {
	t.Parallel()

	ts := time.Date(2026, 1, 15, 12, 30, 45, 0, time.UTC)

	long := strings.Repeat("w", 251) + ".txt" // 255 bytes
	second := filepath.Base(conflictCopyPathWithOrdinal("/sync/root/"+long, ts, 2))
	assert.LessOrEqual(t, len(second), syncdomain.MaxLocalNameBytes, "the -2 copy must still be writable")
	assert.True(t, strings.HasSuffix(second, ".conflict-20260115-123045-2.txt"), second)

	longExt := "a." + strings.Repeat("e", 240)
	copied := filepath.Base(conflictCopyPathWithOrdinal("/sync/root/"+longExt, ts, 3))
	assert.LessOrEqual(t, len(copied), syncdomain.MaxLocalNameBytes)
	assert.Contains(t, copied, ".conflict-20260115-123045-3")
}

// Validates: R-2.11.11
func TestExecutor_SecondSameSecondConflictCopyOfALongNameIsWritable(t *testing.T) {
	t.Parallel()

	e, syncRoot := newConflictCopyExecutor(t)
	name := strings.Repeat("w", 251) + ".txt"

	syncfixture.WriteExecTestFile(t, syncRoot, name, "first")
	first := e.ExecuteConflictCopy(t.Context(), conflictCopyAction(name))
	syncfixture.RequireOutcomeSuccess(t, &first)
	syncfixture.WriteExecTestFile(t, syncRoot, name, "second")
	second := e.ExecuteConflictCopy(t.Context(), conflictCopyAction(name))
	syncfixture.RequireOutcomeSuccess(t, &second)

	assert.NotEqual(t, first.OldPath, second.OldPath)
	assert.LessOrEqual(t, len(second.OldPath), syncdomain.MaxLocalNameBytes, "the second same-second copy fits NAME_MAX")
	assert.True(t, strings.HasSuffix(second.OldPath, ".conflict-20260115-123045-2.txt"), second.OldPath)
	requireExecFileContent(t, syncRoot, first.OldPath, "first")
	requireExecFileContent(t, syncRoot, second.OldPath, "second")
}
