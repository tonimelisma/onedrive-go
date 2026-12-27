package multisync

import (
	"context"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
)

// shortcutChildAckHandle is the only parent-ack capability multisync keeps.
// The live parent engine is it; a mount that has no shared folders of its own has none.
type shortcutChildAckHandle interface {
	AcknowledgeChildFinalDrain(context.Context, syncshortcut.ShortcutChildDrainAck) error
	AcknowledgeChildArtifactsPurged(
		context.Context,
		syncshortcut.ShortcutChildArtifactCleanupAck,
	) error
}
