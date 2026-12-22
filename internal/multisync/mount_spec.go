package multisync

import (
	"cmp"
	"errors"
	"fmt"
	"log/slog"
	"sort"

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
	StatePath              string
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

// mountSpec is the control plane's runtime unit. It is deliberately a
// discriminated parent/child shape: common process fields live in the concrete
// parent or child payload, and child-only lifecycle inputs cannot be attached
// to a parent runtime mount.
type mountSpec struct {
	parent *parentMountRuntime
	child  *childMountRuntime
}

type mountRuntimeCommon struct {
	mountID                mountID
	selectionIndex         int
	displayName            string
	syncRoot               string
	statePath              string
	remoteDriveID          driveid.ID
	remoteRootItemID       string
	tokenOwnerCanonical    driveid.CanonicalID
	accountEmail           string
	paused                 bool
	enableWebsocket        bool
	remoteRootDeltaCapable bool
	transferWorkers        int
	checkWorkers           int
	minFreeSpace           int64
	contentFilter          syncdomain.ContentFilterConfig
}

type childMountRuntime struct {
	common        mountRuntimeCommon
	parentMountID mountID
	mode          syncshortcut.ShortcutChildRunMode
	ackRef        syncshortcut.ShortcutChildAckRef
	engine        syncshortcut.ShortcutChildEngineSpec
}

type parentMountRuntime struct {
	common                    mountRuntimeCommon
	canonicalID               driveid.CanonicalID
	driveType                 string
	rejectSharePointRootForms bool
	personalNameRules         bool
	childWorkSink             syncshortcut.ShortcutChildWorkSink
}

type runtimeWorkSet struct {
	Mounts          []*mountSpec
	Skipped         []MountStartupResult
	CleanupChildren []shortcutChildArtifactCleanup
	// CleanupScopeAllParents means an empty CleanupChildren set proves no
	// parent currently requests published child artifact cleanup. Parent-scoped
	// reconciliations leave it false so they cannot clear another parent's
	// active cleanup diagnostics.
	CleanupScopeAllParents bool
}

func filterMountSpecsByProjection(
	mounts []*mountSpec,
	kind MountProjectionKind,
) []*mountSpec {
	filtered := make([]*mountSpec, 0, len(mounts))
	for _, mount := range mounts {
		if mount == nil || mount.projectionKind() != kind {
			continue
		}
		filtered = append(filtered, mount)
	}
	return filtered
}

func buildStandaloneMountSpecs(configs []StandaloneMountConfig) ([]*mountSpec, error) {
	mounts := make([]*mountSpec, 0, len(configs))
	for i := range configs {
		mount, err := buildStandaloneMountSpec(&configs[i])
		if err != nil {
			return nil, err
		}
		mounts = append(mounts, mount)
	}

	return mounts, nil
}

func buildRuntimeWorkForParents(
	parents []*mountSpec,
	snapshots map[mountID]syncshortcut.ShortcutChildWorkSnapshot,
	dataDir string,
	logger *slog.Logger,
) (*runtimeWorkSet, error) {
	parentByID := indexStandaloneMounts(parents)
	childrenByParent, skipped, err := buildChildMountSpecs(parentByID, snapshots, dataDir)
	if err != nil {
		return nil, err
	}
	finalMounts := assembleRuntimeMountSet(
		parents,
		childrenByParent,
		logger,
	)

	cleanupChildren, err := shortcutChildArtifactCleanups(snapshots)
	if err != nil {
		return nil, err
	}

	return &runtimeWorkSet{
		Mounts:          finalMounts,
		Skipped:         skipped,
		CleanupChildren: cleanupChildren,
	}, nil
}

func indexStandaloneMounts(parents []*mountSpec) map[mountID]*mountSpec {
	parentByID := make(map[mountID]*mountSpec, len(parents))
	for i := range parents {
		parentByID[parents[i].id()] = parents[i]
	}

	return parentByID
}

func buildChildMountSpecs(
	parentByID map[mountID]*mountSpec,
	snapshots map[mountID]syncshortcut.ShortcutChildWorkSnapshot,
	dataDir string,
) (map[mountID][]*mountSpec, []MountStartupResult, error) {
	childrenByParent := make(map[mountID][]*mountSpec)
	skipped := make([]MountStartupResult, 0)
	commands := sortedChildRunCommands(snapshots)
	for i := range commands {
		declared := commands[i]
		childMountID, err := validateChildRunCommand(&declared.command)
		if err != nil {
			return nil, nil, err
		}
		parent := parentByID[declared.namespaceID]
		if parent == nil {
			skipped = append(skipped, childCommandStartupResult(&declared.command, 0, fmt.Errorf(
				"shortcut %s belongs to a drive that is no longer selected for sync, so it will not sync (child %s, drive %s)",
				childCommandLabel(&declared.command, childMountID),
				childMountID,
				declared.namespaceID,
			)))
			continue
		}

		childMount, err := buildChildMountFromCommand(parent, &declared.command, dataDir)
		if err != nil {
			return nil, nil, err
		}
		childrenByParent[parent.id()] = append(childrenByParent[parent.id()], childMount)
	}

	return childrenByParent, skipped, nil
}

type parentChildRunCommand struct {
	namespaceID mountID
	command     syncshortcut.ShortcutChildRunCommand
}

func sortedChildRunCommands(
	snapshots map[mountID]syncshortcut.ShortcutChildWorkSnapshot,
) []parentChildRunCommand {
	if len(snapshots) == 0 {
		return nil
	}
	commands := make([]parentChildRunCommand, 0)
	for parentID, snapshot := range snapshots {
		namespaceID := parentID
		if snapshot.NamespaceID != "" {
			namespaceID = mountID(snapshot.NamespaceID)
		}
		for i := range snapshot.RunCommands {
			commands = append(commands, parentChildRunCommand{
				namespaceID: namespaceID,
				command:     snapshot.RunCommands[i],
			})
		}
	}
	sort.SliceStable(commands, func(i, j int) bool {
		if commands[i].namespaceID == commands[j].namespaceID {
			return commands[i].command.ChildMountID < commands[j].command.ChildMountID
		}
		return commands[i].namespaceID < commands[j].namespaceID
	})
	return commands
}

// assembleRuntimeMountSet puts each drive in its selected order, followed by
// its shared folders, and numbers them: a drive by its position, a shared
// folder with its drive's number.
func assembleRuntimeMountSet(
	parents []*mountSpec,
	childrenByParent map[mountID][]*mountSpec,
	logger *slog.Logger,
) []*mountSpec {
	finalMounts := make([]*mountSpec, 0, len(parents))
	nextIndex := 0
	for _, parent := range parents {
		parent.setSelectionIndex(nextIndex)
		nextIndex++
		finalMounts = append(finalMounts, parent)

		children := childrenByParent[parent.id()]
		sort.Slice(children, func(i, j int) bool {
			return children[i].id() < children[j].id()
		})

		for _, child := range children {
			child.setSelectionIndex(parent.selectionIndex())
			finalMounts = append(finalMounts, child)
		}
	}

	if logger != nil {
		logger.Debug("assembled runtime mount set", "mounts", len(finalMounts))
	}
	return finalMounts
}

// childCommandLabel names a shortcut for messages: its display name when the
// parent supplied one, else its child mount ID.
func childCommandLabel(command *syncshortcut.ShortcutChildRunCommand, childMountID string) string {
	if command != nil && command.DisplayName != "" {
		return fmt.Sprintf("%q", command.DisplayName)
	}
	return childMountID
}

func childCommandStartupResult(
	command *syncshortcut.ShortcutChildRunCommand,
	selectionIndex int,
	err error,
) MountStartupResult {
	childMountID := ""
	displayName := ""
	if command != nil {
		childMountID = command.ChildMountID
		displayName = command.DisplayName
	}
	return MountStartupResult{
		SelectionIndex: selectionIndex,
		Identity: MountIdentity{
			MountID:        childMountID,
			ProjectionKind: MountProjectionChild,
		},
		DisplayName: displayName,
		Status:      MountStartupFatal,
		Err:         err,
	}
}

func buildStandaloneMountSpec(cfg *StandaloneMountConfig) (*mountSpec, error) {
	if cfg == nil || cfg.CanonicalID.IsZero() {
		return nil, errors.New("standalone mount canonical ID is required")
	}
	if cfg.StatePath == "" {
		return nil, fmt.Errorf("state path is required for %s", cfg.CanonicalID)
	}

	return &mountSpec{parent: &parentMountRuntime{
		common: mountRuntimeCommon{
			mountID:                mountID(cfg.CanonicalID.String()),
			selectionIndex:         cfg.SelectionIndex,
			displayName:            cfg.DisplayName,
			syncRoot:               cfg.SyncRoot,
			statePath:              cfg.StatePath,
			remoteDriveID:          cfg.RemoteDriveID,
			remoteRootItemID:       cfg.RemoteRootItemID,
			tokenOwnerCanonical:    cfg.TokenOwnerCanonical,
			accountEmail:           cmp.Or(cfg.AccountEmail, cfg.TokenOwnerCanonical.Email()),
			paused:                 cfg.Paused,
			enableWebsocket:        cfg.EnableWebsocket,
			remoteRootDeltaCapable: cfg.RemoteRootDeltaCapable,
			transferWorkers:        cfg.TransferWorkers,
			checkWorkers:           cfg.CheckWorkers,
			minFreeSpace:           cfg.MinFreeSpaceBytes,
			contentFilter:          syncdomain.CloneContentFilterConfig(cfg.ContentFilter),
		},
		canonicalID:               cfg.CanonicalID,
		driveType:                 cfg.CanonicalID.DriveType(),
		rejectSharePointRootForms: cfg.CanonicalID.IsSharePoint(),
		personalNameRules:         cfg.CanonicalID.IsPersonal(),
	}}, nil
}

func buildChildMountFromCommand(
	parent *mountSpec,
	command *syncshortcut.ShortcutChildRunCommand,
	dataDir string,
) (*mountSpec, error) {
	if parent == nil || command == nil {
		return nil, errors.New("parent-declared child run command is incomplete")
	}
	childMountID, err := validateChildRunCommand(command)
	if err != nil {
		return nil, err
	}
	statePath := config.MountStatePathForDataDir(dataDir, childMountID)
	if statePath == "" {
		return nil, fmt.Errorf("state path is required for child mount %s", childMountID)
	}

	tokenOwner := parent.tokenOwnerCanonical()

	return &mountSpec{child: &childMountRuntime{
		common: mountRuntimeCommon{
			mountID:                mountID(childMountID),
			displayName:            command.DisplayName,
			syncRoot:               command.Engine.LocalRoot,
			statePath:              statePath,
			remoteDriveID:          driveid.New(command.Engine.RemoteDriveID),
			remoteRootItemID:       command.Engine.RemoteItemID,
			tokenOwnerCanonical:    tokenOwner,
			accountEmail:           tokenOwner.Email(),
			paused:                 parent.paused(),
			enableWebsocket:        parent.enableWebsocket(),
			remoteRootDeltaCapable: config.RemoteRootDeltaCapableForTokenOwner(tokenOwner),
			transferWorkers:        parent.transferWorkers(),
			checkWorkers:           parent.checkWorkers(),
			minFreeSpace:           parent.minFreeSpace(),
			contentFilter:          syncdomain.CloneContentFilterConfig(command.Engine.ContentFilter),
		},
		parentMountID: parent.id(),
		mode:          command.Mode,
		ackRef:        command.AckRef,
		engine:        command.Engine,
	}}, nil
}

func validateChildRunCommand(command *syncshortcut.ShortcutChildRunCommand) (string, error) {
	childMountID, err := syncshortcut.ValidateShortcutChildRunCommand(command)
	if err != nil {
		return "", fmt.Errorf("parent-declared child run command: %w", err)
	}
	return childMountID, nil
}

func (m *mountSpec) identity() MountIdentity {
	if m == nil {
		return MountIdentity{}
	}

	return MountIdentity{
		MountID:        m.id().String(),
		ProjectionKind: m.projectionKind(),
		CanonicalID:    m.parentCanonicalID(),
	}
}

// common is the part a drive and a shared folder share, an empty one for a
// mount that is neither.
func (m *mountSpec) common() *mountRuntimeCommon {
	switch {
	case m != nil && m.parent != nil:
		return &m.parent.common
	case m != nil && m.child != nil:
		return &m.child.common
	default:
		return &mountRuntimeCommon{}
	}
}

func (m *mountSpec) id() mountID { return m.common().mountID }

func (m *mountSpec) projectionKind() MountProjectionKind {
	switch {
	case m != nil && m.parent != nil:
		return MountProjectionStandalone
	case m != nil && m.child != nil:
		return MountProjectionChild
	default:
		return ""
	}
}

func (m *mountSpec) selectionIndex() int { return m.common().selectionIndex }

func (m *mountSpec) setSelectionIndex(index int) { m.common().selectionIndex = index }

func (m *mountSpec) displayName() string { return m.common().displayName }

func (m *mountSpec) syncRoot() string { return m.common().syncRoot }

func (m *mountSpec) statePath() string { return m.common().statePath }

func (m *mountSpec) remoteDriveID() driveid.ID { return m.common().remoteDriveID }

func (m *mountSpec) remoteRootItemID() string { return m.common().remoteRootItemID }

func (m *mountSpec) tokenOwnerCanonical() driveid.CanonicalID { return m.common().tokenOwnerCanonical }

func (m *mountSpec) accountEmail() string { return m.common().accountEmail }

func (m *mountSpec) paused() bool { return m.common().paused }

func (m *mountSpec) enableWebsocket() bool { return m.common().enableWebsocket }

func (m *mountSpec) remoteRootDeltaCapable() bool { return m.common().remoteRootDeltaCapable }

func (m *mountSpec) transferWorkers() int { return m.common().transferWorkers }

func (m *mountSpec) checkWorkers() int { return m.common().checkWorkers }

func (m *mountSpec) minFreeSpace() int64 { return m.common().minFreeSpace }

func (m *mountSpec) contentFilter() syncdomain.ContentFilterConfig {
	return syncdomain.CloneContentFilterConfig(m.common().contentFilter)
}

func (m *mountSpec) parentCanonicalID() driveid.CanonicalID {
	if m == nil || m.parent == nil {
		return driveid.CanonicalID{}
	}
	return m.parent.canonicalID
}

func (m *mountSpec) parentDriveType() string {
	if m == nil || m.parent == nil {
		return ""
	}
	return m.parent.driveType
}

func (m *mountSpec) rejectSharePointRootForms() bool {
	return m != nil && m.parent != nil && m.parent.rejectSharePointRootForms
}

func (m *mountSpec) personalNameRules() bool {
	return m != nil && m.parent != nil && m.parent.personalNameRules
}

func (m *mountSpec) shortcutChildWorkSink() syncshortcut.ShortcutChildWorkSink {
	if m == nil || m.parent == nil {
		return nil
	}
	return m.parent.childWorkSink
}

func (m *mountSpec) childParentMountID() mountID {
	if m == nil || m.child == nil {
		return ""
	}
	return m.child.parentMountID
}

func (m *mountSpec) isFinalDrainChild() bool {
	return m != nil && m.child != nil && m.child.mode == syncshortcut.ShortcutChildRunModeFinalDrain
}

func (m *mountSpec) shortcutChildAckRef() syncshortcut.ShortcutChildAckRef {
	if m == nil || m.child == nil {
		return syncshortcut.ShortcutChildAckRef{}
	}
	return m.child.ackRef
}

func (m *mountSpec) shortcutChildRunCommand() *syncshortcut.ShortcutChildRunCommand {
	if m == nil || m.child == nil {
		return nil
	}
	return &syncshortcut.ShortcutChildRunCommand{
		ChildMountID: m.id().String(),
		DisplayName:  m.displayName(),
		Engine:       cloneShortcutChildEngineSpec(&m.child.engine),
		Mode:         m.child.mode,
		AckRef:       m.child.ackRef,
	}
}

func cloneShortcutChildEngineSpec(spec *syncshortcut.ShortcutChildEngineSpec) syncshortcut.ShortcutChildEngineSpec {
	if spec == nil {
		return syncshortcut.ShortcutChildEngineSpec{}
	}
	cloned := *spec
	if spec.LocalRootIdentity != nil {
		identity := *spec.LocalRootIdentity
		cloned.LocalRootIdentity = &identity
	}
	cloned.ContentFilter = syncdomain.CloneContentFilterConfig(spec.ContentFilter)
	return cloned
}

// label names the mount for people: its display name (the drive name, or the
// shortcut name for a child), falling back to the stable identifier. Logs that
// need the identifier itself carry mount_id separately.
func (m *mountSpec) label() string {
	if name := m.displayName(); name != "" {
		return name
	}
	identity := m.identity()
	return identity.Label()
}

func (m *mountSpec) syncSessionConfig() *driveops.MountSessionConfig {
	return &driveops.MountSessionConfig{
		TokenOwnerCanonical: m.tokenOwnerCanonical(),
		DriveID:             m.remoteDriveID(),
		RemoteRootItemID:    m.remoteRootItemID(),
		AccountEmail:        m.accountEmail(),
	}
}
