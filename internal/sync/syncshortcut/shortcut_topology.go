package syncshortcut

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

type shortcutTopologyObservationKind string

const (
	ShortcutTopologyObservationIncremental shortcutTopologyObservationKind = "incremental"
	ShortcutTopologyObservationComplete    shortcutTopologyObservationKind = "complete"
)

type ShortcutTopologyBatch struct {
	NamespaceID string
	Kind        shortcutTopologyObservationKind
	Upserts     []ShortcutBindingUpsert
	Deletes     []ShortcutBindingDelete
	Unavailable []ShortcutBindingUnavailable
	// Unanswered is the shortcuts, by item ID, that OneDrive was asked for and gave no
	// answer.
	Unanswered []string
}

// ShortcutBindingUpsert is a shortcut as OneDrive has it.
type ShortcutBindingUpsert struct {
	BindingItemID  string
	Online         Place
	RemoteDriveID  string
	RemoteItemID   string
	RemoteIsFolder bool
}

type ShortcutBindingDelete struct {
	BindingItemID string
}

// ShortcutBindingUnavailable is a shortcut whose target cannot be used, and why.
type ShortcutBindingUnavailable struct {
	ShortcutBindingUpsert
	Reason string
}

type ShortcutChildWorkSink func(context.Context, ShortcutChildWorkSnapshot) error

type ShortcutChildRunMode string

const (
	ShortcutChildRunModeNormal     ShortcutChildRunMode = "normal"
	ShortcutChildRunModeFinalDrain ShortcutChildRunMode = "final_drain"
)

// ShortcutChildWorkSnapshot is the parent engine's child-work output
// to multisync. Raw shortcut observations and parent-visible status facts stay
// inside internal/sync; multisync sees only child engine commands plus artifact
// cleanup requests.
type ShortcutChildWorkSnapshot struct {
	NamespaceID     string
	RunCommands     []ShortcutChildRunCommand
	CleanupCommands []ShortcutChildCleanupCommand
}

type ShortcutChildRunCommand struct {
	ChildMountID string
	DisplayName  string
	Engine       ShortcutChildEngineSpec
	Mode         ShortcutChildRunMode
	AckRef       ShortcutChildAckRef
}

type ShortcutChildEngineSpec struct {
	LocalRoot     string
	RemoteDriveID string
	RemoteItemID  string
	// LocalRootIdentity is the folder the parent issues for LocalRoot.
	LocalRootIdentity *synctree.RootIdentity
	// OtherFolders is the folders of the parent's other shared folders, which this
	// engine leaves alone where it meets one.
	OtherFolders  []synctree.RootIdentity
	ContentFilter syncdomain.ContentFilterConfig
}

func ValidateShortcutChildRunCommand(command *ShortcutChildRunCommand) (string, error) {
	if command == nil {
		return "", errors.New("syncshortcut: shortcut child run command is incomplete")
	}
	childMountID := command.ChildMountID
	if childMountID == "" {
		return "", errors.New("syncshortcut: shortcut child run command is missing a child mount ID")
	}
	if !config.IsChildMountID(childMountID) {
		return "", fmt.Errorf("syncshortcut: shortcut child run command has invalid child mount ID %s", childMountID)
	}
	if command.Engine.LocalRoot == "" {
		return "", fmt.Errorf("syncshortcut: shortcut child %s is missing a local root", childMountID)
	}
	if command.Engine.RemoteDriveID == "" || command.Engine.RemoteItemID == "" {
		return "", fmt.Errorf("syncshortcut: shortcut child %s is missing remote root identity", childMountID)
	}
	switch command.Mode {
	case ShortcutChildRunModeNormal, ShortcutChildRunModeFinalDrain:
	default:
		return "", fmt.Errorf("syncshortcut: shortcut child %s has unsupported run mode %q", childMountID, command.Mode)
	}
	if command.Mode == ShortcutChildRunModeFinalDrain && command.AckRef.IsZero() {
		return "", fmt.Errorf("syncshortcut: shortcut final-drain child %s is missing an acknowledgement reference", childMountID)
	}
	return childMountID, nil
}

func ShortcutChildEngineSpecsEqual(a *ShortcutChildEngineSpec, b *ShortcutChildEngineSpec) bool {
	return a.LocalRoot == b.LocalRoot &&
		a.RemoteDriveID == b.RemoteDriveID &&
		a.RemoteItemID == b.RemoteItemID &&
		syncdomain.ContentFilterConfigsEqual(a.ContentFilter, b.ContentFilter) &&
		folderIdentitiesEqual(a.LocalRootIdentity, b.LocalRootIdentity) &&
		slices.Equal(a.OtherFolders, b.OtherFolders)
}

type ShortcutChildCleanupCommand struct {
	ChildMountID string
	// DisplayName is the shared folder's name, for messages.
	DisplayName string
	// RemoteDriveID is the drive that holds the shared folder.
	RemoteDriveID string
	AckRef        ShortcutChildAckRef
}

// ShortcutChildAckHandle is the live-parent acknowledgement capability that
// multisync receives from a running parent engine. It is intentionally a value
// handle instead of an interface so control-plane code can invoke acknowledgements
// without owning or re-opening parent shortcut lifecycle state.
type ShortcutChildAckHandle struct {
	ackFinalDrain      func(context.Context, ShortcutChildDrainAck) (ShortcutChildWorkSnapshot, error)
	ackArtifactsPurged func(context.Context, ShortcutChildArtifactCleanupAck) (ShortcutChildWorkSnapshot, error)
}

func NewShortcutChildAckHandle(
	ackFinalDrain func(context.Context, ShortcutChildDrainAck) (ShortcutChildWorkSnapshot, error),
	ackArtifactsPurged func(context.Context, ShortcutChildArtifactCleanupAck) (ShortcutChildWorkSnapshot, error),
) ShortcutChildAckHandle {
	return ShortcutChildAckHandle{
		ackFinalDrain:      ackFinalDrain,
		ackArtifactsPurged: ackArtifactsPurged,
	}
}

func (h ShortcutChildAckHandle) IsZero() bool {
	return h.ackFinalDrain == nil && h.ackArtifactsPurged == nil
}

func (h ShortcutChildAckHandle) AcknowledgeChildFinalDrain(
	ctx context.Context,
	ack ShortcutChildDrainAck,
) (ShortcutChildWorkSnapshot, error) {
	if h.ackFinalDrain == nil {
		return ShortcutChildWorkSnapshot{}, errors.New("syncshortcut: shortcut child final-drain ack requires live parent")
	}
	return h.ackFinalDrain(ctx, ack)
}

func (h ShortcutChildAckHandle) AcknowledgeChildArtifactsPurged(
	ctx context.Context,
	ack ShortcutChildArtifactCleanupAck,
) (ShortcutChildWorkSnapshot, error) {
	if h.ackArtifactsPurged == nil {
		return ShortcutChildWorkSnapshot{}, errors.New("syncshortcut: shortcut child artifact cleanup ack requires live parent")
	}
	return h.ackArtifactsPurged(ctx, ack)
}

// ShortcutChildAckRef is the parent-issued opaque token for child completion
// acknowledgements. Multisync may carry and compare the token, but only sync
// can read which shared folder is behind it.
type ShortcutChildAckRef struct {
	recordID string
}

func newShortcutChildAckRef(recordID string) ShortcutChildAckRef {
	return ShortcutChildAckRef{recordID: recordID}
}

func (r ShortcutChildAckRef) IsZero() bool {
	return r.recordID == ""
}

// Matches reports whether record is the shortcut root this acknowledgement
// names.
func (r ShortcutChildAckRef) Matches(record *ShortcutRootRecord) bool {
	return record.ID() == r.recordID
}

type ShortcutChildDrainAck struct {
	Ref ShortcutChildAckRef
}

type ShortcutChildArtifactCleanupAck struct {
	Ref ShortcutChildAckRef
}

func NormalizeShortcutChildWorkSnapshot(
	namespaceID string,
	snapshot ShortcutChildWorkSnapshot,
) ShortcutChildWorkSnapshot {
	if snapshot.NamespaceID == "" {
		snapshot.NamespaceID = namespaceID
	}
	snapshot.RunCommands = cloneShortcutChildRunCommands(snapshot.RunCommands)
	snapshot.CleanupCommands = append([]ShortcutChildCleanupCommand(nil), snapshot.CleanupCommands...)
	if len(snapshot.RunCommands) == 0 {
		snapshot.RunCommands = nil
	}
	if len(snapshot.CleanupCommands) == 0 {
		snapshot.CleanupCommands = nil
	}
	slices.SortFunc(snapshot.RunCommands, func(a, b ShortcutChildRunCommand) int {
		if byMount := cmp.Compare(a.ChildMountID, b.ChildMountID); byMount != 0 {
			return byMount
		}
		return cmp.Compare(a.DisplayName, b.DisplayName)
	})
	slices.SortFunc(snapshot.CleanupCommands, func(a, b ShortcutChildCleanupCommand) int {
		return cmp.Compare(a.ChildMountID, b.ChildMountID)
	})
	return snapshot
}

func ShortcutChildWorkSnapshotsEqual(
	a ShortcutChildWorkSnapshot,
	b ShortcutChildWorkSnapshot,
) bool {
	if a.NamespaceID != b.NamespaceID ||
		len(a.RunCommands) != len(b.RunCommands) ||
		len(a.CleanupCommands) != len(b.CleanupCommands) {
		return false
	}
	for i := range a.RunCommands {
		if !shortcutChildRunCommandEqual(&a.RunCommands[i], &b.RunCommands[i]) {
			return false
		}
	}
	for i := range a.CleanupCommands {
		if a.CleanupCommands[i] != b.CleanupCommands[i] {
			return false
		}
	}
	return true
}

func cloneShortcutChildRunCommands(commands []ShortcutChildRunCommand) []ShortcutChildRunCommand {
	cloned := append([]ShortcutChildRunCommand(nil), commands...)
	for i := range cloned {
		if cloned[i].Engine.LocalRootIdentity != nil {
			identity := *cloned[i].Engine.LocalRootIdentity
			cloned[i].Engine.LocalRootIdentity = &identity
		}
		cloned[i].Engine.OtherFolders = slices.Clone(cloned[i].Engine.OtherFolders)
		cloned[i].Engine.ContentFilter = syncdomain.CloneContentFilterConfig(cloned[i].Engine.ContentFilter)
	}
	return cloned
}

func shortcutChildRunCommandEqual(a *ShortcutChildRunCommand, b *ShortcutChildRunCommand) bool {
	if shortcutChildRunCommandComparableFor(a) != shortcutChildRunCommandComparableFor(b) {
		return false
	}
	return folderIdentitiesEqual(a.Engine.LocalRootIdentity, b.Engine.LocalRootIdentity) &&
		slices.Equal(a.Engine.OtherFolders, b.Engine.OtherFolders) &&
		syncdomain.ContentFilterConfigsEqual(a.Engine.ContentFilter, b.Engine.ContentFilter)
}

type shortcutChildRunCommandComparable struct {
	ChildMountID  string
	DisplayName   string
	LocalRoot     string
	RemoteDriveID string
	RemoteItemID  string
	Mode          ShortcutChildRunMode
	AckRef        ShortcutChildAckRef
}

func shortcutChildRunCommandComparableFor(command *ShortcutChildRunCommand) shortcutChildRunCommandComparable {
	return shortcutChildRunCommandComparable{
		ChildMountID:  command.ChildMountID,
		DisplayName:   command.DisplayName,
		LocalRoot:     command.Engine.LocalRoot,
		RemoteDriveID: command.Engine.RemoteDriveID,
		RemoteItemID:  command.Engine.RemoteItemID,
		Mode:          command.Mode,
		AckRef:        command.AckRef,
	}
}

func folderIdentitiesEqual(a, b *synctree.RootIdentity) bool {
	return a == b || a != nil && b != nil && *a == *b
}

func (b *ShortcutTopologyBatch) hasFacts() bool {
	return len(b.Upserts) > 0 || len(b.Deletes) > 0 || len(b.Unavailable) > 0 || len(b.Unanswered) > 0
}

func (b *ShortcutTopologyBatch) ShouldApply() bool {
	return b.hasFacts() || b.Kind == ShortcutTopologyObservationComplete
}

func (b *ShortcutTopologyBatch) AppendUpsert(fact ShortcutBindingUpsert) {
	if fact.BindingItemID == "" {
		return
	}
	b.removeUnavailable(fact.BindingItemID)
	b.removeDelete(fact.BindingItemID)
	for i := range b.Upserts {
		if b.Upserts[i].BindingItemID == fact.BindingItemID {
			b.Upserts[i] = fact
			return
		}
	}
	b.Upserts = append(b.Upserts, fact)
}

// UpsertOf is what the batch says of a shortcut that is there.
func (b *ShortcutTopologyBatch) UpsertOf(bindingItemID string) (ShortcutBindingUpsert, bool) {
	i := slices.IndexFunc(b.Upserts, func(fact ShortcutBindingUpsert) bool { return fact.BindingItemID == bindingItemID })
	if i < 0 {
		return ShortcutBindingUpsert{}, false
	}

	return b.Upserts[i], true
}

// ConfirmDelete records that the shortcut is gone, whatever else was said of it.
func (b *ShortcutTopologyBatch) ConfirmDelete(bindingItemID string) {
	b.removeUpsert(bindingItemID)
	b.AppendDelete(ShortcutBindingDelete{BindingItemID: bindingItemID})
}

// LeaveUnanswered has the batch say of the shortcut only that OneDrive gave no answer.
func (b *ShortcutTopologyBatch) LeaveUnanswered(bindingItemID string) {
	b.Unanswered = append(b.Unanswered, bindingItemID)
	b.removeUpsert(bindingItemID)
	b.removeDelete(bindingItemID)
	b.removeUnavailable(bindingItemID)
}

// AppendDelete records that OneDrive told of the shortcut as deleted. A change list
// can tell of an earlier delete last, so what it said before that stays until
// OneDrive was asked (ConfirmDelete).
func (b *ShortcutTopologyBatch) AppendDelete(fact ShortcutBindingDelete) {
	if fact.BindingItemID == "" {
		return
	}
	b.removeUnavailable(fact.BindingItemID)
	if slices.ContainsFunc(b.Deletes, func(existing ShortcutBindingDelete) bool {
		return existing.BindingItemID == fact.BindingItemID
	}) {
		return
	}
	b.Deletes = append(b.Deletes, fact)
}

func (b *ShortcutTopologyBatch) AppendUnavailable(fact ShortcutBindingUnavailable) {
	if fact.BindingItemID == "" {
		return
	}
	for i := range b.Unavailable {
		if b.Unavailable[i].BindingItemID == fact.BindingItemID {
			b.Unavailable[i] = fact
			return
		}
	}
	b.removeUpsert(fact.BindingItemID)
	b.removeDelete(fact.BindingItemID)
	b.Unavailable = append(b.Unavailable, fact)
}

func (b *ShortcutTopologyBatch) removeUpsert(bindingItemID string) {
	b.Upserts = slices.DeleteFunc(b.Upserts, func(existing ShortcutBindingUpsert) bool {
		return existing.BindingItemID == bindingItemID
	})
}

func (b *ShortcutTopologyBatch) removeDelete(bindingItemID string) {
	b.Deletes = slices.DeleteFunc(b.Deletes, func(existing ShortcutBindingDelete) bool {
		return existing.BindingItemID == bindingItemID
	})
}

func (b *ShortcutTopologyBatch) removeUnavailable(bindingItemID string) {
	b.Unavailable = slices.DeleteFunc(b.Unavailable, func(existing ShortcutBindingUnavailable) bool {
		return existing.BindingItemID == bindingItemID
	})
}

// ProtectedRootByBinding is each shortcut's shared folder: of several, the one it leads
// to now.
func ProtectedRootByBinding(protectedRoots []ProtectedRoot) map[string]ProtectedRoot {
	byBinding := make(map[string]ProtectedRoot, len(protectedRoots))
	for i := range protectedRoots {
		protectedRoot := protectedRoots[i]
		if _, known := byBinding[protectedRoot.BindingID]; protectedRoot.BindingID == "" || known && !protectedRoot.StaysOnline {
			continue
		}
		byBinding[protectedRoot.BindingID] = protectedRoot
	}
	return byBinding
}
