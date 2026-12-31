package syncshortcut

import (
	"cmp"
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

// ShortcutTopologyBatch is what a look at OneDrive said of the shortcuts of a drive.
type ShortcutTopologyBatch struct {
	NamespaceID string
	Kind        shortcutTopologyObservationKind
	// Facts is what it said of each, by the shortcut's item ID.
	Facts map[string]ShortcutFact
}

// ShortcutFact is what OneDrive said of one shortcut.
type ShortcutFact struct {
	// There is the shortcut as it was last said to be there, nil when nothing said so.
	There *ShortcutBinding
	// Deleted is that it was also said to be deleted. A change list can tell of an earlier
	// delete last, so There stays until OneDrive was asked.
	Deleted bool
	// Unanswered is that OneDrive was asked for it and gave no answer.
	Unanswered bool
}

// ShortcutBinding is a shortcut as OneDrive has it.
type ShortcutBinding struct {
	BindingItemID  string
	Online         Place
	RemoteDriveID  string
	RemoteItemID   string
	RemoteIsFolder bool
}

// ShortcutChildWorkSink takes over what is to be done for the shared folders now. It
// only notes it: it never waits, and there is nothing in it to fail.
type ShortcutChildWorkSink func(ShortcutChildWorkSnapshot)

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
	// DriveRoot is the drive's sync folder, and LocalRoot the shared folder's folder in it
	// by its stored path: the disk can write its name another way (R-2.13.2).
	DriveRoot     string
	LocalRoot     string
	RemoteDriveID string
	RemoteItemID  string
	// LocalRootIdentity is the folder the parent issues for LocalRoot, nil only in a
	// preview, for one that a sync would make.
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
	if command.Engine.DriveRoot == "" || command.Engine.LocalRoot == "" {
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
	return a.DriveRoot == b.DriveRoot &&
		a.LocalRoot == b.LocalRoot &&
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

// ShortcutChildArtifactCleanupAck says how the cleanup of a removed shared folder's sync
// data ended.
type ShortcutChildArtifactCleanupAck struct {
	Ref ShortcutChildAckRef
	// Failure is why the data is still there, empty when it is gone.
	Failure string
}

func NormalizeShortcutChildWorkSnapshot(snapshot ShortcutChildWorkSnapshot) ShortcutChildWorkSnapshot {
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
	if len(a.RunCommands) != len(b.RunCommands) ||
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
	return a.ChildMountID == b.ChildMountID &&
		a.DisplayName == b.DisplayName &&
		a.Mode == b.Mode &&
		a.AckRef == b.AckRef &&
		ShortcutChildEngineSpecsEqual(&a.Engine, &b.Engine)
}

func folderIdentitiesEqual(a, b *synctree.RootIdentity) bool {
	return a == b || a != nil && b != nil && *a == *b
}

// ShouldApply reports whether the batch says anything: a complete listing without a
// shortcut says that there is none.
func (b *ShortcutTopologyBatch) ShouldApply() bool {
	return len(b.Facts) > 0 || b.Kind == ShortcutTopologyObservationComplete
}

// SayThere records that the shortcut is there, whatever was said of it before.
func (b *ShortcutTopologyBatch) SayThere(shortcut ShortcutBinding) {
	b.say(shortcut.BindingItemID, ShortcutFact{There: &shortcut})
}

// SayDeleted records that a change list tells of the shortcut as deleted.
func (b *ShortcutTopologyBatch) SayDeleted(bindingItemID string) {
	b.say(bindingItemID, ShortcutFact{There: b.Facts[bindingItemID].There, Deleted: true})
}

// ConfirmDeleted records that OneDrive was asked and the shortcut is gone.
func (b *ShortcutTopologyBatch) ConfirmDeleted(bindingItemID string) {
	b.say(bindingItemID, ShortcutFact{Deleted: true})
}

// LeaveUnanswered has the batch say of the shortcut only that OneDrive gave no answer.
func (b *ShortcutTopologyBatch) LeaveUnanswered(bindingItemID string) {
	b.say(bindingItemID, ShortcutFact{Unanswered: true})
}

func (b *ShortcutTopologyBatch) say(bindingItemID string, fact ShortcutFact) {
	if bindingItemID == "" {
		return
	}
	if b.Facts == nil {
		b.Facts = make(map[string]ShortcutFact)
	}
	b.Facts[bindingItemID] = fact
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
