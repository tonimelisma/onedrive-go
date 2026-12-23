package multisync

import (
	"context"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
)

// shortcutChildAckHandle is the only parent-ack capability multisync keeps.
// Production values come from a live parent engine through engineRunnerAdapter;
// multisync tests may inject fakes without constructing sync's concrete handle.
type shortcutChildAckHandle interface {
	IsZero() bool
	AcknowledgeChildFinalDrain(context.Context, syncshortcut.ShortcutChildDrainAck) (syncshortcut.ShortcutChildWorkSnapshot, error)
	AcknowledgeChildArtifactsPurged(
		context.Context,
		syncshortcut.ShortcutChildArtifactCleanupAck,
	) (syncshortcut.ShortcutChildWorkSnapshot, error)
}

func shortcutChildAckHandleIsZero(handle shortcutChildAckHandle) bool {
	return handle == nil || handle.IsZero()
}
