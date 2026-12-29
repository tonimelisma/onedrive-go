package cli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/graph"
)

// asideNamePrefix marks an existing destination set aside while --force
// replaces it. It starts with a dot so it sorts out of the way, and never
// with "~$", which work and school drives reject.
const asideNamePrefix = ".onedrive-go-replacing-"

// maxAsideNameBytes keeps the aside name within the local filesystem's
// 255-byte name limit. OneDrive sets no single-name limit of its own, only
// the 400-unit path limit (R-2.11.12), so the local limit is the binding one.
const maxAsideNameBytes = 255

// replaceDestination runs perform, which writes the source to dest's name,
// with any existing destination file renamed aside first. On success the
// aside copy is deleted (to the recycle bin); on any failure, including a
// copy the monitor reports as failed, it is renamed back.
//
// The destination is not simply deleted first: a copy that fails afterwards
// (quota, a monitor "failed", a timeout, Ctrl-C) would leave the user with
// neither file outside the recycle bin. Graph has no atomic replace
// for copy or move, and the rename-aside keeps the original one undo away at
// every step.
func replaceDestination(
	ctx context.Context,
	cc *CLIContext,
	session *driveops.MountSession,
	destPath string,
	dest destInfo,
	now time.Time,
	perform func() error,
) error {
	if dest.existingID == "" {
		return perform()
	}

	asideName := asideNameFor(dest.newName, now)
	if _, err := session.MoveItem(ctx, dest.existingID, "", asideName, dest.existingModified); err != nil {
		return newRemoteOpError("setting aside existing", destPath, err)
	}
	cc.Logger.Debug("existing destination set aside", "path", destPath, "item_id", dest.existingID, "aside_name", asideName)

	if err := perform(); err != nil {
		// Restore even when the caller's context was canceled: leaving the
		// original under its aside name is the failure this exists to avoid.
		// Bounded, so a dead network cannot hang the exit.
		timeout := restoreAsideTimeout
		if cc.seams.asideRestoreTimeout > 0 {
			timeout = cc.seams.asideRestoreTimeout
		}
		restoreCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
		defer cancel()
		if _, restoreErr := session.MoveItem(restoreCtx, dest.existingID, "", dest.newName, dest.existingModified); restoreErr != nil {
			return errors.Join(err, fmt.Errorf(
				"the original %s is kept on OneDrive as %q; restoring its name failed: %w",
				destPath, asideName, restoreErr))
		}
		cc.Logger.Debug("existing destination put back after a failure", "path", destPath, "item_id", dest.existingID)
		return err
	}

	// The replacement landed, so the command succeeded whatever happens to
	// the aside copy now. DeleteResolvedPath rides out Graph's brief
	// itemNotFound after a rename; an aside already gone is the goal.
	asidePath := joinDisplayPath("/"+parentRemotePath(destPath), asideName)
	if err := session.DeleteResolvedPath(ctx, asidePath, dest.existingID); err == nil || errors.Is(err, graph.ErrNotFound) {
		cc.Logger.Debug("replaced destination deleted", "path", asidePath, "item_id", dest.existingID, "error", err)
	} else {
		cc.Logger.Warn("replaced "+destPath+", but the previous version is left on OneDrive as "+asidePath+
			"; delete it when you no longer need it",
			slog.Any("error", err),
		)
	}

	return nil
}

// restoreAsideTimeout bounds putting the original back after a failed
// replacement.
const restoreAsideTimeout = 30 * time.Second

// parentRemotePath is the drive-relative parent folder of remotePath.
func parentRemotePath(remotePath string) string {
	parent, _ := driveops.SplitParentAndName(remotePath)
	return parent
}

// hintAboutLeftoverAside tells the user about a previous version an
// interrupted --force left behind (a crash or kill between the rename aside
// and the cleanup), so it can be recovered. It reads the folder a page at a
// time, noting each copy as its page arrives. Listing failures are not
// errors: the hint is a courtesy, and the command itself goes on.
func hintAboutLeftoverAside(ctx context.Context, cc *CLIContext, session *driveops.MountSession, destPath string, dest destInfo) {
	folder := parentRemotePath(destPath)
	if dest.destIsDir {
		folder = driveops.CleanRemotePath(destPath)
	}

	err := session.ListChildrenPages(ctx, folder, func(children []graph.Item) bool {
		for i := range children {
			if isAsideNameFor(children[i].Name, dest.newName) {
				cc.Statusf("Note: %s is a previous version of %s left by an interrupted --force; rename or delete it.\n",
					joinDisplayPath("/"+folder, children[i].Name), dest.newName)
				cc.Logger.Debug("found a leftover --force copy", "folder", folder, "name", children[i].Name)
			}
		}

		return true
	})
	if err != nil {
		cc.Logger.Debug("list destination folder for leftover --force copies", slog.Any("error", err))
	}
}

// isAsideNameFor reports whether name is an aside copy made for target.
func isAsideNameFor(name, target string) bool {
	rest, ok := strings.CutPrefix(name, asideNamePrefix)
	if !ok {
		return false
	}
	stamp, original, ok := strings.Cut(rest, "-")
	if !ok || stamp == "" || strings.Trim(stamp, "0123456789") != "" {
		return false
	}

	return original == asideRest(target, stamp)
}

// asideNameFor builds a sibling name unique to this run that fits the name
// limit.
func asideNameFor(name string, now time.Time) string {
	stamp := strconv.FormatInt(now.UnixNano(), 10)

	return asideNamePrefix + stamp + "-" + asideRest(name, stamp)
}

// asideRest is what an aside name with stamp holds of name: all of it, or, where that
// passes the name limit, its start, cut on a rune boundary and before any space or
// period, which OneDrive refuses at the end of a name.
func asideRest(name, stamp string) string {
	budget := maxAsideNameBytes - len(asideNamePrefix+stamp+"-")
	if len(name) <= budget {
		return name
	}
	for len(name) > budget {
		_, size := utf8.DecodeLastRuneInString(name)
		name = name[:len(name)-size]
	}

	return strings.TrimRight(name, " .")
}
