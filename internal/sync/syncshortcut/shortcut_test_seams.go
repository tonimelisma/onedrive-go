package syncshortcut

// NewShortcutChildAckRefForTest is the acknowledgement token for the shared folder
// of record, which only sync issues outside tests. A
// ...ForTest function is used only by tests and the sync test-helper
// packages.
func NewShortcutChildAckRefForTest(record *ShortcutRootRecord) ShortcutChildAckRef {
	return newShortcutChildAckRef(record.ID())
}
