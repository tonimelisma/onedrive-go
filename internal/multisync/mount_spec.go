package multisync

import (
	"cmp"
	"errors"
	"fmt"
	"slices"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
)

type mountID string

func (id mountID) String() string {
	return string(id)
}

// StandaloneMountConfig is the CLI/config to multisync boundary for a
// configured top-level mount. Config resolution owns producing these values;
// multisync consumes them without reaching back into config-owned drive shapes.
type StandaloneMountConfig struct {
	SelectionIndex         int
	CanonicalID            driveid.CanonicalID
	DisplayName            string
	SyncRoot               string
	RemoteDriveID          driveid.ID
	RemoteRootItemID       string
	TokenOwnerCanonical    driveid.CanonicalID
	AccountEmail           string
	Paused                 bool
	EnableWebsocket        bool
	RemoteRootDeltaCapable bool
	TransferWorkers        int
	CheckWorkers           int
	MinFreeSpaceBytes      int64
	ContentFilter          syncdomain.ContentFilterConfig
}

// StandaloneMountSelection carries the configured top-level mounts that are
// eligible for runtime construction plus mount-local startup failures discovered
// while compiling selected config drives at the CLI boundary.
type StandaloneMountSelection struct {
	Mounts         []StandaloneMountConfig
	StartupResults []MountStartupResult
}

// mountSpec is the control plane's runtime unit: a drive, or a shared folder that a
// drive asked to run.
type mountSpec struct {
	mountSettings
	contentFilter  syncdomain.ContentFilterConfig
	selectionIndex int
	// paused is a drive's: a paused drive runs no shared folders (buildRuntimeWorkForParents).
	paused bool
	// childWorkSink takes what a drive publishes of its shared folders, from the start
	// of its runner on.
	childWorkSink syncshortcut.ShortcutChildWorkSink
	// command is what a shared folder's drive asked to run, nil for a drive.
	command *syncshortcut.ShortcutChildRunCommand
	// scratchDir is, in a preview of a shared folder that has no folder here yet, where
	// all its data is instead of the data directory (previewInScratch).
	scratchDir string
}

// mountSettings are the settings of a runner that are compared as they are: one of them
// changed is another runner (mountSpecsEquivalentForWatchRestart).
type mountSettings struct {
	id mountID
	// canonicalID is a drive's, zero for a shared folder; parentMountID is a shared
	// folder's drive, empty for a drive.
	canonicalID            driveid.CanonicalID
	parentMountID          mountID
	displayName            string
	syncRoot               string
	statePath              string
	remoteDriveID          driveid.ID
	remoteRootItemID       string
	tokenOwnerCanonical    driveid.CanonicalID
	accountEmail           string
	enableWebsocket        bool
	remoteRootDeltaCapable bool
	transferWorkers        int
	checkWorkers           int
	minFreeSpace           int64
}

type runtimeWorkSet struct {
	Mounts []*mountSpec
	// Skipped are the drives whose settings could not start them.
	Skipped         []MountStartupResult
	CleanupChildren []shortcutChildArtifactCleanup
	// Broken are the drives whose snapshot does not say which mounts to run, and
	// why: the set lacks their shared folders and clean-ups.
	Broken map[mountID]error
}

// childMounts are the shared folders among mounts.
func childMounts(mounts []*mountSpec) []*mountSpec {
	children := make([]*mountSpec, 0, len(mounts))
	for _, mount := range mounts {
		if mount.kind() == MountKindChild {
			children = append(children, mount)
		}
	}

	return children
}

// buildStandaloneMountSpecs is the mounts of the drives configs, whose sync
// state is in dataDir. Every run and every reload starts here, so what follows
// need not ask again whether there is a data directory.
func buildStandaloneMountSpecs(configs []StandaloneMountConfig, dataDir string) ([]*mountSpec, error) {
	if dataDir == "" {
		return nil, errors.New("no data directory is configured")
	}

	mounts := make([]*mountSpec, 0, len(configs))
	for i := range configs {
		mount, err := buildStandaloneMountSpec(&configs[i], dataDir)
		if err != nil {
			return nil, err
		}
		mounts = append(mounts, mount)
	}

	return mounts, nil
}

// buildRuntimeWorkForParents is each drive in its selected order, followed by
// its shared folders in the order of their IDs, with the clean-ups the drives
// asked for. A paused drive has nothing but itself, and one whose snapshot is
// broken holds up none of the others.
func buildRuntimeWorkForParents(
	parents []*mountSpec,
	snapshots map[mountID]syncshortcut.ShortcutChildWorkSnapshot,
	dataDir string,
) *runtimeWorkSet {
	work := &runtimeWorkSet{Mounts: make([]*mountSpec, 0, len(parents)), Broken: make(map[mountID]error)}
	for _, parent := range parents {
		work.Mounts = append(work.Mounts, parent)
		if parent.paused {
			continue
		}
		snapshot := snapshots[parent.id]
		children, err := buildChildMountSpecs(parent, snapshot.RunCommands, dataDir)
		cleanups, cleanupErr := shortcutChildArtifactCleanups(parent.id, snapshot.CleanupCommands)
		if err = errors.Join(err, cleanupErr); err != nil {
			work.Broken[parent.id] = err
			continue
		}
		work.Mounts = append(work.Mounts, children...)
		work.CleanupChildren = append(work.CleanupChildren, cleanups...)
	}

	return work
}

// buildChildMountSpecs is the mounts of the shared folders parent asks to run.
func buildChildMountSpecs(
	parent *mountSpec, commands []syncshortcut.ShortcutChildRunCommand, dataDir string,
) ([]*mountSpec, error) {
	children := make([]*mountSpec, 0, len(commands))
	for i := range commands {
		child, err := buildChildMountFromCommand(parent, &commands[i], dataDir)
		if err != nil {
			return nil, err
		}
		children = append(children, child)
	}
	slices.SortFunc(children, func(a, b *mountSpec) int { return cmp.Compare(a.id, b.id) })

	return children, nil
}

func buildStandaloneMountSpec(cfg *StandaloneMountConfig, dataDir string) (*mountSpec, error) {
	if cfg.CanonicalID.IsZero() {
		return nil, errors.New("standalone mount canonical ID is required")
	}

	return &mountSpec{
		mountSettings: mountSettings{
			id:                     mountID(cfg.CanonicalID.String()),
			canonicalID:            cfg.CanonicalID,
			displayName:            cfg.DisplayName,
			syncRoot:               cfg.SyncRoot,
			statePath:              config.DriveStatePathForDataDir(dataDir, cfg.CanonicalID),
			remoteDriveID:          cfg.RemoteDriveID,
			remoteRootItemID:       cfg.RemoteRootItemID,
			tokenOwnerCanonical:    cfg.TokenOwnerCanonical,
			accountEmail:           cfg.AccountEmail,
			enableWebsocket:        cfg.EnableWebsocket,
			remoteRootDeltaCapable: cfg.RemoteRootDeltaCapable,
			transferWorkers:        cfg.TransferWorkers,
			checkWorkers:           cfg.CheckWorkers,
			minFreeSpace:           cfg.MinFreeSpaceBytes,
		},
		contentFilter:  syncdomain.CloneContentFilterConfig(cfg.ContentFilter),
		selectionIndex: cfg.SelectionIndex,
		paused:         cfg.Paused,
	}, nil
}

func buildChildMountFromCommand(
	parent *mountSpec,
	command *syncshortcut.ShortcutChildRunCommand,
	dataDir string,
) (*mountSpec, error) {
	childMountID, err := validateChildRunCommand(command)
	if err != nil {
		return nil, err
	}
	settings := parent.mountSettings
	settings.id, settings.parentMountID, settings.canonicalID = mountID(childMountID), parent.id, driveid.CanonicalID{}
	settings.displayName, settings.syncRoot = command.DisplayName, command.Engine.LocalRoot
	settings.statePath = config.MountStatePathForDataDir(dataDir, childMountID)
	settings.remoteDriveID, settings.remoteRootItemID = driveid.New(command.Engine.RemoteDriveID), command.Engine.RemoteItemID
	settings.remoteRootDeltaCapable = config.RemoteRootDeltaCapableForTokenOwner(parent.tokenOwnerCanonical)

	return &mountSpec{
		mountSettings:  settings,
		contentFilter:  command.Engine.ContentFilter,
		selectionIndex: parent.selectionIndex,
		command:        command,
	}, nil
}

func validateChildRunCommand(command *syncshortcut.ShortcutChildRunCommand) (string, error) {
	childMountID, err := syncshortcut.ValidateShortcutChildRunCommand(command)
	if err != nil {
		return "", fmt.Errorf("parent-declared child run command: %w", err)
	}
	return childMountID, nil
}

func (m *mountSpec) identity() MountIdentity {
	return MountIdentity{
		MountID:     m.id.String(),
		Kind:        m.kind(),
		CanonicalID: m.canonicalID,
	}
}

func (m *mountSpec) kind() MountKind {
	if m.command != nil {
		return MountKindChild
	}

	return MountKindStandalone
}

func (m *mountSpec) isFinalDrainChild() bool {
	return m.command != nil && m.command.Mode == syncshortcut.ShortcutChildRunModeFinalDrain
}

// label names the mount for people: its display name (the drive name, or the
// shortcut name for a child), falling back to the stable identifier. Logs that
// need the identifier itself carry mount_id separately.
func (m *mountSpec) label() string {
	if name := m.displayName; name != "" {
		return name
	}

	return m.id.String()
}

func (m *mountSpec) syncSessionConfig() *driveops.MountSessionConfig {
	return &driveops.MountSessionConfig{
		Drive:               m.canonicalID,
		TokenOwnerCanonical: m.tokenOwnerCanonical,
		DriveID:             m.remoteDriveID,
		RemoteRootItemID:    m.remoteRootItemID,
		AccountEmail:        m.accountEmail,
	}
}
