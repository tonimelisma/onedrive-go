package syncobserve

import (
	"context"
	"errors"
	"log/slog"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/namekey"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
)

// inflightParent tracks a non-root item seen in the current delta batch,
// allowing children later in the same batch to materialize paths before
// the baseline is updated.
type inflightParent struct {
	Name          string
	ParentID      string
	ParentDriveID driveid.ID // drive containing this item's parent
	IsRoot        bool
	IsVault       bool // true for Personal Vault folder
	IsPackage     bool // true for packages (OneNote) and bundles (albums), which sync never manages

	// HasUnmaterializableName marks a folder whose Graph name cannot be one
	// local path segment (see unmaterializableRemoteNameReason). Its children
	// are skipped rather than placed under a folded or escaped path.
	HasUnmaterializableName bool
}

// ItemReader is the one item read the observers make: a sparse delta
// parent's enrichment.
type ItemReader interface {
	GetItem(ctx context.Context, driveID driveid.ID, itemID string) (*graph.Item, error)
}

// itemConverter converts []graph.Item into []RemoteItem with full path
// materialization, NFC normalization, move detection, and deleted-item name
// recovery. Drive-root and mount-root observation both use this single
// conversion pipeline, shaped by path-prefix and root-item fields.
//
// Design: the inflight map is a parameter, not a field. RemoteObserver
// accumulates inflight across delta pages; mount-root callers populate it once per
// batch. Same methods, different lifetime.
type itemConverter struct {
	Baseline              syncdomain.BaselineView
	DriveID               driveid.ID
	Logger                *slog.Logger
	Items                 ItemReader // nil-safe: sparse parent enrich is best-effort
	ShortcutTopology      *syncshortcut.ShortcutTopologyBatch
	ProtectedRootBindings map[string]syncshortcut.ProtectedRoot

	// RemotePathByID returns the path this client's own remote snapshot
	// (remote_state) stores for an item ID. It places a deleted item the
	// baseline does not hold: one observed but never synced, such as an item
	// outside the configured scope. Without it a nameless tombstone for such
	// an item could not be placed, its row stayed, and a later item of the
	// same name was stored as a false remote twin (live, 2026-11-04;
	// R-2.4.17). It also places a parent folder the window does not carry
	// (storedFolderPath). Nil when the converter has no store behind it.
	RemotePathByID func(itemID string) (string, bool)

	// RemoteRootItemID is the mounted remote root item for mount-root observation.
	// Items with this ID are the root itself and should be skipped because the
	// sync root owns that directory already. Empty for full-drive observation.
	RemoteRootItemID string

	// incompleteObservation, unreachableParents and ancestorFetches are
	// per-window state, reset by resetIncompleteObservation at the start of
	// every delta window or mount-root batch. The converter is owned by one
	// observer goroutine, so they need no lock.
	incompleteObservation bool

	// unreachableParents holds parent IDs that Graph answered as not found or
	// forbidden while resolving a window's missing ancestors. Children of such
	// a parent can never be placed, so they are skipped instead of holding
	// the delta cursor on a window that no replay can complete.
	unreachableParents map[string]struct{}

	// ancestorFetches counts GetItem calls spent resolving missing ancestors
	// in the current window, bounded by maxAncestorFetchesPerWindow.
	ancestorFetches int

	// window counts what became of the window's items, for its log records.
	window windowLog

	// windowFolders are the window's folders that had a stored path before
	// it, for folderMovedInWindow, and windowFoldersOf the size of the
	// inflight map they were read from: a window only ever gains items.
	windowFolders   []storedFolder
	windowFoldersOf int

	// sparseEnrichFailed holds, by item ID, the error of each GetItem
	// enrichment that failed in this window: for an item that arrived
	// without a parent reference, and for a new item that arrived without a
	// type facet (R-2.4.16). Such an item cannot be placed or classified
	// for now, and the window is replayed; one whose enrichment succeeded
	// and still lacks the fact is skipped for good, as is a facetless item
	// Graph answers as not found, since a replay cannot change either.
	sparseEnrichFailed map[string]error

	// carriedAncestors are the ancestors resolveAncestorChain read by ID in
	// windows that did not complete. A replay of the same window reuses them
	// without spending its fetch budget, so a window that needs more reads
	// than one budget allows still completes after a few replays instead of
	// failing the same way forever (R-2.15.4). They are path context only and
	// are forgotten once a window completes (forgetCarriedAncestors), so a
	// later window never places an item under a stale ancestor.
	carriedAncestors map[string]graph.Item
}

// maxCarriedAncestors bounds carriedAncestors.
const maxCarriedAncestors = 50 * maxAncestorFetchesPerWindow

// maxAncestorFetchesPerWindow bounds the item-by-ID reads one delta window may
// spend resolving parents that are neither in the window nor in the baseline.
// Orphans are rare, so the bound only stops a pathological window from
// turning into thousands of Graph calls; items it leaves unresolved keep the
// window incomplete and are retried on the next poll.
const maxAncestorFetchesPerWindow = 200

// NewPrimaryConverter creates the item converter for primary-drive or
// mount-root observation. Embedded shared-folder items are ignored here;
// shared content syncs through explicit standalone mounts or managed child
// mounts.
func NewPrimaryConverter(
	baseline syncdomain.BaselineView,
	driveID driveid.ID,
	logger *slog.Logger,
	items ItemReader,
) *itemConverter {
	return &itemConverter{
		Baseline: baseline,
		DriveID:  driveID,
		Logger:   logger,
		Items:    items,
	}
}

// ConvertItems converts a batch of graph.Items into remote items using
// two-pass processing: register all items in inflight, then classify all.
// Used by mount-root observation where all items arrive in a single batch.
func (c *itemConverter) ConvertItems(ctx context.Context, items []graph.Item) []syncdomain.RemoteItem {
	c.resetIncompleteObservation()
	c.enrichSparseParentRefs(ctx, items)

	inflight := make(map[string]inflightParent, len(items))

	// Pass 1: register all items so parent-chain walks see every item.
	for i := range items {
		c.registerInflight(&items[i], inflight)
	}
	c.resolveMissingAncestors(ctx, items, inflight)

	// Pass 2: classify and emit events.
	var events []syncdomain.RemoteItem

	for i := range items {
		if ev := c.ClassifyItem(&items[i], inflight); ev != nil {
			events = append(events, *ev)
		}
	}
	if !c.observationIncomplete() {
		c.forgetCarriedAncestors()
	}
	c.logWindow("sorted the items of a shared folder", len(items))

	return events
}

func (c *itemConverter) resetIncompleteObservation() {
	if c != nil {
		c.incompleteObservation = false
		c.unreachableParents = nil
		c.windowFolders, c.windowFoldersOf = nil, 0
		c.ancestorFetches = 0
		c.window = windowLog{}
		c.sparseEnrichFailed = nil
	}
}

func (c *itemConverter) markIncompleteObservation() {
	if c != nil {
		c.incompleteObservation = true
	}
}

func (c *itemConverter) observationIncomplete() bool {
	return c != nil && c.incompleteObservation
}

func (c *itemConverter) enrichSparseParentRefs(ctx context.Context, items []graph.Item) {
	if c.Items == nil || len(items) == 0 {
		return
	}

	seen := make(map[string]struct{}, len(items))
	for i := range items {
		item := &items[i]
		if !c.shouldEnrichSparseRemoteItem(item) {
			continue
		}
		if _, ok := seen[item.ID]; ok {
			continue
		}
		seen[item.ID] = struct{}{}

		itemDriveID := c.resolveItemDriveID(item)
		enriched, err := c.Items.GetItem(ctx, itemDriveID, item.ID)
		if err != nil {
			if c.Logger != nil {
				c.Logger.Debug("sparse remote item parent enrich failed",
					slog.String("item_id", item.ID),
					slog.String("drive_id", itemDriveID.String()),
					slog.Any("error", err),
				)
			}
			if c.sparseEnrichFailed == nil {
				c.sparseEnrichFailed = make(map[string]error)
			}
			c.sparseEnrichFailed[item.ID] = err

			continue
		}
		if enriched == nil {
			continue
		}
		c.window.enriched++

		for j := range items {
			if items[j].ID != item.ID {
				continue
			}

			mergeSparseRemoteItem(&items[j], enriched)
		}
	}
}

func (c *itemConverter) shouldEnrichSparseRemoteItem(item *graph.Item) bool {
	if c.Items == nil || item == nil {
		return false
	}
	if item.IsDeleted || item.IsRoot || item.ID == "" {
		return false
	}
	if c.shouldEnrichSparseShortcut(item) {
		return true
	}

	if c.Baseline == nil {
		return item.ParentID == "" || item.TypeFacetMissing
	}

	existing, found := c.Baseline.GetByID(item.ID)
	if item.TypeFacetMissing && !found {
		// One re-read for an item whose kind delta did not say and the
		// baseline cannot supply (R-2.4.16).
		return true
	}
	return item.ParentID == "" && (!found || existing.ParentID == "")
}

func (c *itemConverter) shouldEnrichSparseShortcut(item *graph.Item) bool {
	if item == nil || c.ProtectedRootBindings == nil {
		return false
	}
	binding, known := c.ProtectedRootBindings[item.ID]
	if !known {
		return false
	}
	return item.Name == "" ||
		item.ParentID == "" ||
		item.RemoteDriveID == "" ||
		item.RemoteItemID == "" ||
		(!item.RemoteIsFolder && binding.RemoteIsFolder)
}

func mergeSparseRemoteItem(dst *graph.Item, enriched *graph.Item) {
	if dst == nil || enriched == nil {
		return
	}
	if dst.Name == "" {
		dst.Name = enriched.Name
	}
	if dst.ParentID == "" {
		dst.ParentID = enriched.ParentID
	}
	if dst.ParentDriveID.IsZero() {
		dst.ParentDriveID = enriched.ParentDriveID
	}
	if dst.DriveID.IsZero() {
		dst.DriveID = enriched.DriveID
	}
	if dst.RemoteDriveID == "" {
		dst.RemoteDriveID = enriched.RemoteDriveID
	}
	if dst.RemoteItemID == "" {
		dst.RemoteItemID = enriched.RemoteItemID
	}
	if !dst.RemoteIsFolder {
		dst.RemoteIsFolder = enriched.RemoteIsFolder
	}
	if !dst.IsFolder {
		dst.IsFolder = enriched.IsFolder
	}
	if dst.TypeFacetMissing && !enriched.TypeFacetMissing {
		// The re-read says what the item is: take its kind and content facts.
		dst.TypeFacetMissing = false
		dst.IsFolder = enriched.IsFolder
		dst.IsPackage = enriched.IsPackage
		dst.IsBundle = enriched.IsBundle
		dst.QuickXorHash = enriched.QuickXorHash
		dst.Size = enriched.Size
	}
}

// resolveMissingAncestors reads, by ID, the ancestors of window items whose
// parent chain leaves both the window (inflight) and the baseline, and
// registers them in inflight so path materialization can place the item.
//
// An incremental delta window carries only changed items. A change inside a
// folder that this client never put in its baseline -- a OneNote package or
// Personal Vault folder that observation suppresses, or a folder whose own
// download has not succeeded yet -- arrives without its parent. Without this
// step that item marks the window incomplete, the cursor never advances, and
// every later poll replays the same window: remote sync stalls for good.
//
// Fetched ancestors are path context only; they are never emitted as events.
// A parent Graph answers as not found or forbidden is recorded in
// unreachableParents so its children are skipped rather than stalling the
// cursor. Any other read failure leaves the item unresolved, which keeps the
// window incomplete and retries it on the next poll.
func (c *itemConverter) resolveMissingAncestors(
	ctx context.Context,
	items []graph.Item,
	inflight map[string]inflightParent,
) {
	if c.Items == nil || len(items) == 0 {
		return
	}

	for i := range items {
		item := &items[i]
		if item.IsRoot || item.ID == "" {
			continue
		}
		// A delete of a synced item takes its path from the baseline. One the
		// baseline never held may still have a remote_state row (a file never
		// downloaded, a held remote twin), and without a placed path the
		// delete was dropped, leaving that row, and a twin issue with it, in
		// place until the next full rescan.
		if item.IsDeleted {
			if _, synced := c.Baseline.GetByID(item.ID); synced {
				continue
			}
		}

		c.resolveAncestorChain(ctx, item.ParentID, resolveParentDriveID(item, c.resolveItemDriveID(item)), inflight)
	}
}

func (c *itemConverter) resolveAncestorChain(
	ctx context.Context,
	parentID string,
	parentDriveID driveid.ID,
	inflight map[string]inflightParent,
) {
	for range maxPathDepth {
		if parentID == "" || (c.RemoteRootItemID != "" && parentID == c.RemoteRootItemID) {
			return
		}
		if p, ok := inflight[parentID]; ok {
			if p.IsRoot {
				return
			}
			parentID, parentDriveID = p.ParentID, p.ParentDriveID

			continue
		}
		if entry, ok := c.Baseline.GetByID(parentID); ok && entry.Path != "" {
			return
		}
		if _, unreachable := c.unreachableParents[parentID]; unreachable {
			return
		}
		ancestor, ok := c.readAncestor(ctx, parentID, parentDriveID)
		if !ok {
			return
		}
		c.registerInflight(ancestor, inflight)
	}
}

// readAncestor returns a missing ancestor carried from an earlier attempt at
// this window, or reads it by ID while the window's budget lasts.
func (c *itemConverter) readAncestor(ctx context.Context, parentID string, parentDriveID driveid.ID) (*graph.Item, bool) {
	if carried, ok := c.carriedAncestors[parentID]; ok {
		return &carried, true
	}
	if c.ancestorFetches >= maxAncestorFetchesPerWindow || ctx.Err() != nil {
		c.window.ancestorsNotRead++
		return nil, false
	}

	c.ancestorFetches++
	ancestor, err := c.Items.GetItem(ctx, parentDriveID, parentID)
	if err != nil || ancestor == nil || ancestor.ID == "" {
		c.recordAncestorFetchFailure(parentID, parentDriveID, err)

		return nil, false
	}
	c.carryAncestor(ancestor)
	if c.Logger != nil {
		c.Logger.Debug("read a missing parent folder by its ID",
			slog.String("item_id", ancestor.ID),
			slog.String("name", ancestor.Name),
			slog.String("parent_id", ancestor.ParentID))
	}

	return ancestor, true
}

func (c *itemConverter) carryAncestor(ancestor *graph.Item) {
	if c.carriedAncestors == nil {
		c.carriedAncestors = make(map[string]graph.Item)
	}
	if len(c.carriedAncestors) >= maxCarriedAncestors {
		return
	}
	c.carriedAncestors[ancestor.ID] = *ancestor
}

// forgetCarriedAncestors drops the ancestors carried for replays; a window
// completed, so nothing replays it.
func (c *itemConverter) forgetCarriedAncestors() {
	if c != nil {
		c.carriedAncestors = nil
	}
}

func (c *itemConverter) recordAncestorFetchFailure(parentID string, parentDriveID driveid.ID, err error) {
	if errors.Is(err, graph.ErrNotFound) || errors.Is(err, graph.ErrForbidden) {
		if c.unreachableParents == nil {
			c.unreachableParents = make(map[string]struct{})
		}
		c.unreachableParents[parentID] = struct{}{}
	}

	if c.Logger == nil {
		return
	}

	errText := "empty item"
	if err != nil {
		errText = err.Error()
	}
	c.Logger.Debug("missing remote ancestor read failed",
		slog.String("parent_id", parentID),
		slog.String("parent_drive_id", parentDriveID.String()),
		slog.String("error", errText),
	)
}

// registerInflight adds an item to the inflight parent map without
// classification. Called in pass 1 to ensure the full page/batch is
// registered before any vault/classification checks.
func (c *itemConverter) registerInflight(item *graph.Item, inflight map[string]inflightParent) {
	itemDriveID := c.resolveItemDriveID(item)
	var existing *syncdomain.BaselineEntry
	if baselineEntry, found := c.Baseline.GetByID(item.ID); found {
		existing = &baselineEntry
	}

	name := effectiveItemName(item, existing)
	parentID := item.ParentID
	parentDriveID := resolveParentDriveID(item, itemDriveID)
	if parentID == "" && existing != nil {
		parentID = existing.ParentID
		parentDriveID = itemDriveID
	}

	inflight[item.ID] = inflightParent{
		Name:          name,
		ParentID:      parentID,
		ParentDriveID: parentDriveID,
		IsRoot:        item.IsRoot,
		IsVault:       item.SpecialFolderName == specialFolderVault,
		IsPackage:     item.IsPackage || item.IsBundle,

		HasUnmaterializableName: name != "" && unmaterializableRemoteNameReason(name) != "",
	}
}

// ClassifyItem converts a single graph.Item into a RemoteItem. Returns nil
// for items that should be skipped (root, vault descendants, mount root,
// embedded shared-folder items).
func (c *itemConverter) ClassifyItem(item *graph.Item, inflight map[string]inflightParent) *syncdomain.RemoteItem {
	itemDriveID := c.resolveItemDriveID(item)

	// Skip root items for both full-drive and mount-root observation.
	if item.IsRoot {
		c.Logger.Debug("skipping root item", slog.String("item_id", item.ID))

		return nil
	}

	// Malformed delta items without a stable ID cannot be materialized safely.
	// Emitting them would create buffer/planner entries the rest of the
	// pipeline cannot reconcile back to durable remote state.
	if item.ID == "" {
		c.Logger.Debug("skipping remote item with empty id",
			slog.String("name", item.Name),
			slog.String("parent_id", item.ParentID),
			slog.String("drive_id", itemDriveID.String()),
		)

		return nil
	}

	var existing *syncdomain.BaselineEntry
	if baselineEntry, found := c.Baseline.GetByID(item.ID); found {
		existing = &baselineEntry
	}

	// Non-deleted items need a materializable leaf name. Deleted items may
	// recover their name from the baseline later in classifyAndConvert.
	// Delta query updates are allowed to omit unchanged properties, so an
	// existing baseline entry can supply the missing name safely.
	_, knownProtectedRoot := c.ProtectedRootBindings[item.ID]
	if !item.IsDeleted && item.Name == "" && existing == nil && !knownProtectedRoot {
		c.Logger.Debug("skipping remote item with empty name",
			slog.String("item_id", item.ID),
			slog.String("parent_id", item.ParentID),
			slog.String("drive_id", itemDriveID.String()),
		)

		return nil
	}

	if c.hasUnmaterializableName(item, existing) {
		return nil
	}

	// Skip the mount observation root itself.
	if c.RemoteRootItemID != "" && item.ID == c.RemoteRootItemID {
		c.Logger.Debug("skipping mount root item", slog.String("item_id", item.ID))

		return nil
	}

	if c.isCompoundProviderItem(item, inflight) {
		c.Logger.Debug("skipping package item",
			slog.String("item_id", item.ID),
			slog.String("name", item.Name),
		)

		return nil
	}

	// Embedded shared-folder items are mount boundaries, not ordinary files or
	// folders in this engine's content root.
	if c.isShortcutTopologyItem(item) {
		c.emitShortcutTopologyFact(item, inflight, itemDriveID, existing)
		c.Logger.Debug("ignoring embedded shared-folder item",
			slog.String("item_id", item.ID),
			slog.String("name", item.Name),
			slog.String("remote_drive", item.RemoteDriveID),
		)

		return nil
	}

	// Personal Vault exclusion: skip the vault folder itself and
	// any items whose parent chain includes a vault folder.
	if c.shouldSkipVaultItem(item, inflight) {
		return nil
	}

	return c.classifyAndConvert(item, inflight, itemDriveID, existing)
}

// isCompoundProviderItem reports OneNote/package items, bundles (albums) and
// their descendants: valid Graph objects, but compound provider objects
// rather than normal file/folder content sync can manage (R-2.4.16).
func (c *itemConverter) isCompoundProviderItem(item *graph.Item, inflight map[string]inflightParent) bool {
	return item.IsPackage || item.IsBundle || c.isDescendantOfPackage(item, inflight)
}

// hasUnmaterializableName reports, with a warning, an item whose Graph name
// is opaque but cannot be exactly one local path segment: path.Join would
// fold ".." into the parent and turn "a/b" into a nested path. A delete of a
// synced item keeps its baseline path and needs no name.
func (c *itemConverter) hasUnmaterializableName(item *graph.Item, existing *syncdomain.BaselineEntry) bool {
	if item.Name == "" || (item.IsDeleted && existing != nil) {
		return false
	}

	reason := unmaterializableRemoteNameReason(item.Name)
	if reason == "" {
		return false
	}

	c.Logger.Warn("Not syncing a OneDrive item whose name cannot be a local file name",
		slog.String("item_id", item.ID),
		slog.String("name", item.Name),
		slog.String("reason", reason),
	)

	return true
}

func (c *itemConverter) isShortcutTopologyItem(item *graph.Item) bool {
	if item == nil {
		return false
	}
	if item.RemoteDriveID != "" || item.RemoteItemID != "" || item.RemoteIsFolder {
		return true
	}
	if c.ProtectedRootBindings == nil {
		return false
	}
	_, known := c.ProtectedRootBindings[item.ID]
	return known
}

func (c *itemConverter) emitShortcutTopologyFact(
	item *graph.Item,
	inflight map[string]inflightParent,
	itemDriveID driveid.ID,
	existing *syncdomain.BaselineEntry,
) {
	if c.ShortcutTopology == nil || item == nil || item.ID == "" {
		return
	}

	if item.IsDeleted {
		c.ShortcutTopology.AppendDelete(syncshortcut.ShortcutBindingDelete{BindingItemID: item.ID})
		c.logShortcutFact("deleted", item.ID, "")
		return
	}

	fact := c.shortcutTopologyFact(item, inflight, itemDriveID, existing)
	remoteDriveID := item.RemoteDriveID
	if remoteDriveID == "" {
		remoteDriveID = fact.RemoteDriveID
	}
	remoteItemID := item.RemoteItemID
	if remoteItemID == "" {
		remoteItemID = fact.RemoteItemID
	}
	remoteIsFolder := item.RemoteIsFolder || item.IsFolder || fact.RemoteIsFolder
	if remoteDriveID != "" && remoteItemID != "" && remoteIsFolder && fact.RelativeLocalPath != "" {
		c.ShortcutTopology.AppendUpsert(syncshortcut.ShortcutBindingUpsert{
			BindingItemID:     item.ID,
			RelativeLocalPath: fact.RelativeLocalPath,
			LocalAlias:        fact.LocalAlias,
			RemoteDriveID:     remoteDriveID,
			RemoteItemID:      remoteItemID,
			RemoteIsFolder:    remoteIsFolder,
		})
		c.logShortcutFact("present", item.ID, fact.RelativeLocalPath)
		return
	}

	if fact.HasEvidence {
		c.ShortcutTopology.AppendUnavailable(syncshortcut.ShortcutBindingUnavailable{
			BindingItemID:     item.ID,
			RelativeLocalPath: fact.RelativeLocalPath,
			LocalAlias:        fact.LocalAlias,
			RemoteDriveID:     remoteDriveID,
			RemoteItemID:      remoteItemID,
			RemoteIsFolder:    remoteIsFolder,
			Reason:            "shortcut_binding_unavailable",
		})
		c.logShortcutFact("incomplete", item.ID, fact.RelativeLocalPath)
	}
}

func (c *itemConverter) logShortcutFact(state, itemID, relPath string) {
	c.Logger.Debug("observed a shared-folder shortcut",
		slog.String("state", state), slog.String("item_id", itemID), slog.String("path", relPath))
}

type shortcutTopologyItemFact struct {
	RelativeLocalPath string
	LocalAlias        string
	RemoteDriveID     string
	RemoteItemID      string
	RemoteIsFolder    bool
	HasEvidence       bool
}

func (c *itemConverter) shortcutTopologyFact(
	item *graph.Item,
	inflight map[string]inflightParent,
	itemDriveID driveid.ID,
	existing *syncdomain.BaselineEntry,
) shortcutTopologyItemFact {
	binding, known := c.ProtectedRootBindings[item.ID]
	name := effectiveItemName(item, existing)
	relPath := c.materializePathWithBaselineFallback(item, inflight, itemDriveID, existing, name)
	if relPath == "" && known {
		relPath = binding.Path
	}
	if name == "" && relPath != "" {
		name = syncshortcut.ProtectedRootPrimaryName(relPath)
	}

	return shortcutTopologyItemFact{
		RelativeLocalPath: relPath,
		LocalAlias:        name,
		RemoteDriveID:     binding.RemoteDriveID.String(),
		RemoteItemID:      binding.RemoteItemID,
		RemoteIsFolder:    binding.RemoteIsFolder,
		HasEvidence: known ||
			item.RemoteDriveID != "" ||
			item.RemoteItemID != "" ||
			item.RemoteIsFolder ||
			item.IsFolder,
	}
}

// classifyAndConvert builds the stored row of an item, and its old path when
// it moved. Handles NFC normalization, move detection, and deleted-item path
// recovery.
func (c *itemConverter) classifyAndConvert(
	item *graph.Item, inflight map[string]inflightParent, itemDriveID driveid.ID, existing *syncdomain.BaselineEntry,
) *syncdomain.RemoteItem {
	name := effectiveItemName(item, existing)

	hash := item.QuickXorHash

	ev := syncdomain.RemoteItem{ObservedItem: syncdomain.ObservedItem{
		ItemID:    item.ID,
		ParentID:  item.ParentID,
		DriveID:   itemDriveID,
		ItemType:  classifyItemType(item),
		Size:      item.Size,
		Hash:      hash,
		Mtime:     syncdomain.StoredTimeNano(item.ModifiedAt),
		ETag:      item.ETag,
		IsDeleted: item.IsDeleted,
	}}
	if !c.normalizeRemoteFacts(&ev, item, existing) {
		return nil
	}

	switch {
	case item.IsDeleted:
		c.placeDeletedItem(&ev, item, inflight, itemDriveID, existing)
		if ev.Path == "" {
			// A delete of an item this client never synced: there is nothing
			// local to remove, so this is expected and needs no user action.
			c.Logger.Debug("skipping remote delete without recoverable path",
				slog.String("item_id", item.ID),
				slog.String("name", item.Name),
				slog.String("drive_id", itemDriveID.String()),
			)

			return nil
		}

	case existing != nil:
		ev.Path = c.materializePathWithBaselineFallback(item, inflight, itemDriveID, existing, name)
		if ev.Path != existing.Path {
			ev.OldPath = existing.Path
		}

	default:
		ev.Path = c.materializePath(item, inflight, itemDriveID)
	}

	if ev.Path == "" {
		// Debug: the reason was already reported where materialization failed
		// (an unreachable parent warns once; an unresolved one fails the
		// window and is retried).
		c.Logger.Debug("skipping remote item without materialized path",
			slog.String("item_id", item.ID),
			slog.String("name", item.Name),
			slog.String("parent_id", item.ParentID),
			slog.String("drive_id", itemDriveID.String()),
		)

		return nil
	}
	c.logClassified(&ev, existing)

	return &ev
}

// normalizeRemoteFacts repairs facts Graph reports badly (R-2.4.16): a
// negative size is unknown, and a missing type facet takes the baseline's
// kind. It reports false when the item cannot be classified at all.
func (c *itemConverter) normalizeRemoteFacts(ev *syncdomain.RemoteItem, item *graph.Item, existing *syncdomain.BaselineEntry) bool {
	if item.Size < 0 {
		ev.Size = 0
		ev.SizeUnknown = true
	}
	if item.IsDeleted || !item.TypeFacetMissing {
		return true
	}

	return c.applyBaselineKind(ev, item, existing)
}

// applyBaselineKind settles the kind of an item delta reported without any
// type facet (R-2.4.16). Read as a file by default, a sparse update of a
// synced folder planned a folder-to-file type change that deleted the local
// folder. The baseline's kind is kept, and for a file so are its content
// facts, because an update without a file facet carries no hashes: it is not
// evidence the content changed. Without a baseline the one re-read
// enrichSparseParentRefs makes decides: a re-read that failed for any reason
// but "not found" marks the observation incomplete, so the window is replayed
// instead of the item being skipped for good behind a persisted cursor (the
// same rule as a parentless item, materializePathPreferringIDChain); a
// re-read that answered and still names no kind, or found no item, skips it.
func (c *itemConverter) applyBaselineKind(ev *syncdomain.RemoteItem, item *graph.Item, existing *syncdomain.BaselineEntry) bool {
	if existing == nil {
		if enrichErr, failed := c.sparseEnrichFailed[item.ID]; failed && !errors.Is(enrichErr, graph.ErrNotFound) {
			c.Logger.Debug("remote item kind unknown and its re-read failed; the change window will be replayed",
				slog.String("item_id", item.ID),
				slog.String("name", item.Name),
				slog.Any("error", enrichErr),
			)
			c.markIncompleteObservation()
			return false
		}
		c.Logger.Debug("skipping remote item that does not say whether it is a file or a folder",
			slog.String("item_id", item.ID),
			slog.String("name", item.Name),
		)
		return false
	}

	ev.ItemType = existing.ItemType
	if existing.ItemType == syncdomain.ItemTypeFile && ev.Hash == "" {
		ev.Hash = existing.RemoteHash
		ev.Size = existing.RemoteSize
		ev.SizeUnknown = !existing.RemoteSizeKnown
	}

	return true
}

func effectiveItemName(item *graph.Item, existing *syncdomain.BaselineEntry) string {
	name := namekey.Stored(item.Name)
	if name != "" || existing == nil {
		return name
	}

	return path.Base(existing.Path)
}

func (c *itemConverter) materializePathWithBaselineFallback(
	item *graph.Item,
	inflight map[string]inflightParent,
	itemDriveID driveid.ID,
	existing *syncdomain.BaselineEntry,
	name string,
) string {
	if name == "" {
		return ""
	}

	if item.ParentID == "" && existing != nil && existing.Path != "" {
		parentDir := path.Dir(existing.Path)
		if parentDir == "." {
			return name
		}

		return path.Join(parentDir, name)
	}
	return c.materializePathPreferringIDChain(item, name, itemDriveID, inflight, true)
}

// materializePath builds the full relative path by walking the parent chain.
// Checks inflight first, then baseline.
func (c *itemConverter) materializePath(
	item *graph.Item, inflight map[string]inflightParent, itemDriveID driveid.ID,
) string {
	return c.materializePathPreferringIDChain(item, namekey.Stored(item.Name), itemDriveID, inflight, true)
}

func (c *itemConverter) materializePathForUntrackedDelete(
	item *graph.Item, inflight map[string]inflightParent, itemDriveID driveid.ID,
) string {
	name := namekey.Stored(item.Name)
	if name == "" {
		return ""
	}
	return c.materializePathPreferringIDChain(item, name, itemDriveID, inflight, false)
}

// materializePathPreferringIDChain places an item by its parent-ID chain and
// uses parentReference.path only when that chain cannot be resolved. IDs are
// the authority (R-6.7.3); the path is a second rendering of the same names,
// and every segment of it is checked like a name before it is used.
//
// A live item with no parent reference at all is not placed at the drive
// root, which is where an omitted parentReference would otherwise put it. It
// is unplaceable, and its window is replayed only when the sparse-item read
// that should have supplied the parent failed (a transient condition).
// Untracked deletes (markIncomplete false) keep the leaf fallback: Business
// routinely omits parentReference on deletes, and such an event only retires
// state for an ID this client never synced.
func (c *itemConverter) materializePathPreferringIDChain(
	item *graph.Item,
	name string,
	itemDriveID driveid.ID,
	inflight map[string]inflightParent,
	markIncomplete bool,
) string {
	if item.ParentID == "" && markIncomplete {
		if graphPath := c.materializePathFromGraphParentPath(item, name); graphPath != "" {
			return graphPath
		}
		c.Logger.Debug("skipping remote item without a parent reference",
			slog.String("item_id", item.ID),
			slog.String("name", name),
		)
		if _, failed := c.sparseEnrichFailed[item.ID]; failed {
			c.markIncompleteObservation()
		}

		return ""
	}

	parentDriveID := resolveParentDriveID(item, itemDriveID)
	if idPath := c.materializePathFromParts(item.ID, name, item.ParentID, parentDriveID, inflight, false); idPath != "" {
		return idPath
	}
	if graphPath := c.materializePathFromGraphParentPath(item, name); graphPath != "" {
		return graphPath
	}

	return c.materializePathFromParts(item.ID, name, item.ParentID, parentDriveID, inflight, markIncomplete)
}

func (c *itemConverter) materializePathFromGraphParentPath(item *graph.Item, name string) string {
	if item == nil || name == "" || c.RemoteRootItemID != "" {
		return ""
	}
	if item.ParentPath == "" && !item.ParentPathKnown {
		return ""
	}
	if item.ParentPath == "" {
		return name
	}
	// The path is verbatim (L-32), so each segment is a raw name: one that
	// cannot be a local path segment ("..", "") must not reach path.Join.
	for _, segment := range strings.Split(item.ParentPath, "/") {
		if segment == "" || unmaterializableRemoteNameReason(segment) != "" {
			return ""
		}
	}

	return path.Join(item.ParentPath, name)
}

func (c *itemConverter) materializePathFromParts(
	itemID string,
	name string,
	parentID string,
	parentDriveID driveid.ID,
	inflight map[string]inflightParent,
	markIncomplete bool,
) string {
	segments := []string{name}

	for range maxPathDepth {
		if parentID == "" {
			break
		}

		// Check inflight map first (items from current delta batch).
		if p, ok := inflight[parentID]; ok {
			if p.IsRoot {
				break
			}

			// Stop at the mount observation root: it is the sync root,
			// not a real parent segment in the local relative path.
			if c.RemoteRootItemID != "" && parentID == c.RemoteRootItemID {
				break
			}

			if p.HasUnmaterializableName {
				// The parent itself was skipped and warned about.
				return ""
			}

			segments = append(segments, p.Name)
			parentDriveID = p.ParentDriveID
			parentID = p.ParentID

			continue
		}

		// Stop at a configured mount root even when Graph did not include that
		// root row in the current batch. The mount root is the observation
		// boundary, not a materialized path segment.
		if c.RemoteRootItemID != "" && parentID == c.RemoteRootItemID {
			break
		}

		// The window does not carry the parent, so it stands where the last
		// window left it, below any folder above it that this window moved:
		// OneDrive reports a moved folder and none of what it holds.
		if stored, ok := c.storedFolderPath(parentID); ok {
			if above, rest, moved := c.folderInWindowAbove(stored, inflight); moved {
				below := strings.Split(rest, "/")
				slices.Reverse(below)
				segments = append(segments, below...)
				parentID = above

				continue
			}
			slices.Reverse(segments)

			return stored + "/" + strings.Join(segments, "/")
		}

		// Parent not found -- orphaned item.
		if _, unreachable := c.unreachableParents[parentID]; unreachable {
			// Graph itself says the parent is gone or not readable, so no
			// replay can ever place this item. Skip it and let the window
			// advance; one line here, because the window is not replayed.
			if markIncomplete {
				c.Logger.Warn("Not syncing a OneDrive item: its parent folder is not accessible",
					slog.String("name", name),
				)
				c.Logger.Debug("orphaned item skipped: parent unreachable",
					slog.String("item_id", itemID),
					slog.String("parent_id", parentID),
					slog.String("parent_drive_id", parentDriveID.String()),
				)
			}

			return ""
		}

		c.Logger.Debug("orphaned item: parent not found in inflight or baseline",
			slog.String("item_id", itemID),
			slog.String("parent_id", parentID),
			slog.String("parent_drive_id", parentDriveID.String()),
		)
		if markIncomplete {
			c.markIncompleteObservation()
		}

		return ""
	}

	slices.Reverse(segments)
	relPath := strings.Join(segments, "/")

	return relPath
}

// storedFolder is a folder of the window with the path stored for it before.
type storedFolder struct {
	id   string
	path string
}

// storedFolderPath is where OneDrive last had a synced folder: the remote
// snapshot's path, which a rename seen but not yet carried out here has
// already changed, or the synced path when the snapshot has none to give.
func (c *itemConverter) storedFolderPath(itemID string) (string, bool) {
	entry, ok := c.Baseline.GetByID(itemID)
	if !ok || entry.Path == "" {
		return "", false
	}
	if c.RemotePathByID != nil {
		// ':' is in no OneDrive name: such a path is a twin's shadow.
		if stored, found := c.RemotePathByID(itemID); found && stored != "" && !strings.Contains(stored, ":") {
			return stored, true
		}
	}

	return entry.Path, true
}

// folderInWindowAbove finds the nearest folder above the stored path that
// this window carries, and the rest of the path below that folder.
func (c *itemConverter) folderInWindowAbove(stored string, inflight map[string]inflightParent) (id, rest string, found bool) {
	if c.windowFoldersOf != len(inflight) {
		c.windowFolders = c.windowFolders[:0]
		for itemID := range inflight {
			if inflight[itemID].IsRoot || itemID == c.RemoteRootItemID {
				continue
			}
			if at, ok := c.storedFolderPath(itemID); ok {
				c.windowFolders = append(c.windowFolders, storedFolder{id: itemID, path: at})
			}
		}
		c.windowFoldersOf = len(inflight)
	}
	nearest := ""
	for _, folder := range c.windowFolders {
		if len(folder.path) > len(nearest) && strings.HasPrefix(stored, folder.path+"/") {
			id, nearest = folder.id, folder.path
		}
	}

	return id, strings.TrimPrefix(stored, nearest+"/"), id != ""
}

func (c *itemConverter) shouldSkipVaultItem(
	item *graph.Item, inflight map[string]inflightParent,
) bool {
	isVault := item.SpecialFolderName == specialFolderVault
	if !isVault && !c.isDescendantOfVault(item, inflight) {
		return false
	}

	c.Logger.Debug("skipping vault item",
		slog.String("item_id", item.ID),
		slog.String("name", item.Name),
	)

	return true
}

// isDescendantOfVault walks the parent chain in the inflight map to check
// whether any ancestor is a vault folder.
func (c *itemConverter) isDescendantOfVault(
	item *graph.Item, inflight map[string]inflightParent,
) bool {
	parentID := item.ParentID

	for range maxPathDepth {
		if parentID == "" {
			return false
		}

		p, ok := inflight[parentID]
		if !ok {
			return false
		}

		if p.IsVault {
			return true
		}

		if p.IsRoot {
			return false
		}

		parentID = p.ParentID
	}

	return false
}

// isDescendantOfPackage reports whether an item sits inside a package (a
// OneNote notebook, for example). Packages are skipped, so their contents
// must be too: resolveMissingAncestors can now place such a child by
// fetching the package as its parent, and without this check the notebook's
// sections would sync as ordinary files.
func (c *itemConverter) isDescendantOfPackage(
	item *graph.Item, inflight map[string]inflightParent,
) bool {
	parentID := item.ParentID

	for range maxPathDepth {
		p, ok := inflight[parentID]
		if parentID == "" || !ok || p.IsRoot {
			return false
		}

		if p.IsPackage {
			return true
		}

		parentID = p.ParentID
	}

	return false
}

// resolveItemDriveID returns the normalized driveID for an item, falling
// back to the converter's driveID when the item's DriveID is empty.
func (c *itemConverter) resolveItemDriveID(item *graph.Item) driveid.ID {
	if item.DriveID.IsZero() {
		return c.DriveID
	}

	return item.DriveID
}

// resolveParentDriveID returns the normalized driveID for the parent of an
// item, handling cross-drive references (e.g. shared items).
func resolveParentDriveID(item *graph.Item, itemDriveID driveid.ID) driveid.ID {
	if !item.ParentDriveID.IsZero() {
		return item.ParentDriveID
	}

	return itemDriveID
}

// parentDirSegment is the path segment that names a parent directory.
const parentDirSegment = ".."

// unmaterializableRemoteNameReason reports why a Graph item name cannot be
// used as one local path segment, or "" when it can. OneDrive itself rejects
// all of these, so they only arrive from a malformed or hostile response; the
// check exists so such a response cannot place content outside its folder.
func unmaterializableRemoteNameReason(name string) string {
	switch {
	case name == "." || name == parentDirSegment:
		return "dot segment"
	case strings.ContainsRune(name, '/'):
		return "contains a slash"
	case strings.ContainsRune(name, 0):
		return "contains NUL"
	case !utf8.ValidString(name):
		return "invalid UTF-8"
	default:
		return ""
	}
}

// placeDeletedItem gives a deleted item its path: from the
// baseline, else from the remote snapshot row stored for the ID (an item the
// observer's baseline does not hold but the store has observed, R-2.4.17),
// else from the tombstone's own name and parent chain. Business deletes may
// lack a name; Personal has delivered tombstones with neither name nor parent.
func (c *itemConverter) placeDeletedItem(
	ev *syncdomain.RemoteItem, item *graph.Item, inflight map[string]inflightParent, itemDriveID driveid.ID,
	existing *syncdomain.BaselineEntry,
) {
	if existing != nil {
		ev.Path = existing.Path
		return
	}
	if c.RemotePathByID != nil {
		if stored, ok := c.RemotePathByID(item.ID); ok && stored != "" {
			ev.Path = stored
			return
		}
	}
	// When the item is absent from the baseline but the delta payload still
	// carries enough name/parent-chain context, materialize the delete path
	// from the current item instead of emitting an empty-path event.
	ev.Path = c.materializePathForUntrackedDelete(item, inflight, itemDriveID)
}
