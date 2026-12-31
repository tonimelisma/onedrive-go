package multisync

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/localpath"
	syncengine "github.com/tonimelisma/onedrive-go/internal/sync"
)

// previewDirPerm has the temporary folders of a preview be the user's alone.
const previewDirPerm = 0o700

// previewInScratch has each of children whose folder here a sync would make first be
// previewed as that new, empty folder: in one of its own outside the sync folder, with its
// state and its locks beside it, so that neither the sync folder nor the data directory gets
// anything. remove deletes them all, also after an error.
func previewInScratch(children []*mountSpec) (remove func() error, err error) {
	var made []string
	remove = func() error {
		errs := make([]error, 0, len(made))
		for _, dir := range made {
			errs = append(errs, localpath.RemoveAll(dir))
		}

		return errors.Join(errs...)
	}
	for _, child := range children {
		if child.command.Engine.LocalRootIdentity != nil {
			continue
		}
		scratch, err := localpath.MkdirTemp(os.TempDir(), "onedrive-go-dry-run-*")
		if err != nil {
			return remove, fmt.Errorf("make a folder to preview the shared folder %s in: %w", child.label(), err)
		}
		made = append(made, scratch)
		root := filepath.Join(scratch, "folder")
		if err := localpath.MkdirAll(root, previewDirPerm); err != nil {
			return remove, fmt.Errorf("make a folder to preview the shared folder %s in: %w", child.label(), err)
		}
		command := *child.command
		command.Engine.DriveRoot, command.Engine.LocalRoot = scratch, root
		child.command, child.syncRoot, child.scratchDir = &command, root, scratch
		child.statePath = config.MountStatePathForDataDir(scratch, child.id.String())
	}

	return remove, nil
}

// tellPlannedFolderDeletes tells, as parent's, the delete of the folder here of each removed
// shared folder of which a preview says that everything in it goes: once its last sync is
// over, parent deletes the folder.
func tellPlannedFolderDeletes(parent *mountSpec, children []*mountSpec, reports []*MountReport, cfg *OrchestratorConfig) {
	tell := mountListeners(parent, cfg).Activity
	if tell == nil {
		return
	}
	for _, child := range children {
		report := mountReportForID(reports, child.id.String())
		if !child.isFinalDrainChild() || report == nil || report.Err != nil || len(report.Report.NotPreviewed) > 0 {
			continue
		}
		engine := &child.command.Engine
		within, err := filepath.Rel(engine.DriveRoot, engine.LocalRoot)
		if err != nil {
			within = child.displayName
		}
		tell(syncengine.Activity{
			Kind: syncengine.ActivityLocalDelete, Folder: true, Planned: true,
			Path: path.Join(path.Dir(filepath.ToSlash(within)), child.displayName),
		})
	}
}
