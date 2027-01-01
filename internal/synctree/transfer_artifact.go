package synctree

import "strings"

// The names a download writes into a sync tree before it publishes the file:
// a prefix + name (and a version tag) + ".partial". The prefix says who looks
// after what an interrupted download leaves: a sync removes those of its own
// that nothing wants any more, and never touches a command's, which the user
// is told of and resumes. The transfer machinery (driveops) builds the names;
// the scan, the sync content filter, the decision's delete safety and the CLI's
// error wording recognize them. The rule lives in this leaf so each reads the
// one definition.
const (
	TransferArtifactPrefix        = ".onedrive-go."
	CommandTransferArtifactPrefix = ".onedrive-go-get."
	TransferArtifactSuffix        = ".partial"
)

// MaxNameBytes is the longest name that every disk takes: Linux filesystems hold 255
// bytes, APFS 255 characters, which are never fewer bytes.
const MaxNameBytes = 255

// IsOwnedTransferArtifactName reports whether a local basename belongs to
// onedrive-go's transfer machinery. It intentionally matches only the
// namespaced form used by this client, not arbitrary user-created *.partial
// files.
func IsOwnedTransferArtifactName(name string) bool {
	return IsSyncTransferArtifactName(name) ||
		strings.HasPrefix(name, CommandTransferArtifactPrefix) && strings.HasSuffix(name, TransferArtifactSuffix)
}

// IsSyncTransferArtifactName reports whether a local basename is that of a
// partial a sync wrote.
func IsSyncTransferArtifactName(name string) bool {
	return strings.HasPrefix(name, TransferArtifactPrefix) && strings.HasSuffix(name, TransferArtifactSuffix)
}
