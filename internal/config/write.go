package config

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/fsroot"
)

// configFilePermissions is the mode for config files: owner read/write only.
// The config names accounts in the comments of its sections, and other local
// users reading it is an actor in the threat model.
const configFilePermissions = 0o600

// configDirPermissions is the mode of a folder the config writers create: the
// config folder, the data folder the catalog lives in, and any folder above
// them that is missing. It is owner-only, as the XDG base directory rule asks
// of a directory created where none existed. A folder that already exists
// keeps its mode.
const configDirPermissions = 0o700

// Drive type aliases for readability.
const (
	driveTypePersonal   = driveid.DriveTypePersonal
	driveTypeBusiness   = driveid.DriveTypeBusiness
	driveTypeSharePoint = driveid.DriveTypeSharePoint
	driveTypeShared     = driveid.DriveTypeShared
)

// Drive-section keys the writers of this package name: enrollment writes the
// first two, and a pause and its end the last two.
const (
	syncDirKey     = "sync_dir"
	displayNameKey = "display_name"
	pausedKey      = "paused"
	pausedUntilKey = "paused_until"
)

// defaultConfigTemplate returns the first-login config content. All global
// settings are present as commented-out defaults so users can discover every
// option without reading docs. The template uses the live default constants so
// docs and config creation do not drift when defaults change.
func defaultConfigTemplate() string {
	return fmt.Sprintf(`# onedrive-go configuration
# Docs: https://github.com/tonimelisma/onedrive-go/blob/main/docs/configuration.md

# ── Global settings ──
# Uncomment and modify to override defaults.

# Transfers
# transfer_workers = %d
# check_workers = %d

# Safety
# min_free_space = %q

# Sync runtime
# poll_interval = %q
# websocket = false
# dry_run = false

# Logging
# log_level = %q
# log_file = %q
# log_format = %q
# log_retention_days = %d
# activity_log = %t

# ── Drives ──
# Added automatically by 'login' and 'drive add'.
# Each section is named by the drive's ID, as 'onedrive-go drive list' shows it.
# The address after a section name is a note for you; onedrive-go never reads it.
#
# Per-drive options go in a drive's section, for example:
#   ignore_junk_files = false     # sync junk too; by default editor/OS temp files
#                                 # (*.tmp, *.swp, *~, ~$*, .DS_Store, Thumbs.db,
#                                 # SQLite -wal/-shm/-journal) are skipped
#   ignore_dotfiles = true        # skip names starting with "."
#   ignored_dirs = ["node_modules"]
#   ignored_paths = ["*.iso"]
#   included_dirs = ["Documents"] # sync only these folders
#   follow_symlinks = true
#   cross_filesystems = true      # also sync disks mounted inside the folder
`,
		defaultTransferWorkers,
		defaultCheckWorkers,
		defaultMinFreeSpace,
		defaultPollInterval,
		defaultLogLevel,
		DefaultLogFilePath(),
		defaultLogFormat,
		defaultLogRetentionDays,
		defaultActivityLog,
	)
}

// driveSection generates the TOML text for a new drive section holding keys,
// in the order given. The account's address follows the header as a comment,
// for the person who edits the file. The blank line before the header is
// intentional: it visually separates drive sections from each other and from
// the global settings.
func driveSection(canonicalID, accountEmail string, keys []driveKey) string {
	var b strings.Builder
	b.WriteString("\n" + renderSectionHeaderLine(canonicalID))
	if comment := oneLine(accountEmail); comment != "" {
		b.WriteString(" # " + comment)
	}
	b.WriteString("\n")
	for _, key := range keys {
		b.WriteString(renderKeyValueLine(key.name, key.formattedValue, "") + "\n")
	}

	return b.String()
}

// oneLine drops the control characters of s, which a TOML comment cannot hold.
func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}

		return r
	}, s)
}

// withDriveSectionAppended returns config text with a new drive section
// appended: the default template comes first when the file does not exist
// yet, and a newline when the existing text does not end with one, so the
// header starts its own line. A section that is already there is refused: a
// second table with the same name makes the whole file unloadable.
func withDriveSectionAppended(
	data []byte,
	fileExists bool,
	canonicalID driveid.CanonicalID,
	accountEmail string,
	keys []driveKey,
) ([]byte, error) {
	section := driveSection(canonicalID.String(), accountEmail, keys)
	if !fileExists {
		return []byte(defaultConfigTemplate() + section), nil
	}

	if _, found := findSectionByName(parseLines(string(data)), canonicalID.String()); found {
		return nil, fmt.Errorf("drive section %q is already in the config", canonicalID.String())
	}

	content := string(data)
	if content != "" && !strings.HasSuffix(content, "\n") {
		content += "\n"
	}

	return []byte(content + section), nil
}

// driveKey is one key of a drive section and its value, already rendered as
// TOML by newDriveKey.
type driveKey struct {
	name           string
	formattedValue string
}

// newDriveKey renders value for a drive-section key by the kind of value the
// Drive struct (tomlFields) says the key holds. A bool key takes "true" or
// "false", written bare; a string key is always written as a TOML string, so
// a display name "true" stays a name. A list key cannot be given one value,
// and a key the schema does not have is refused: the strict load would refuse
// the file it produced.
func newDriveKey(name, value string) (driveKey, error) {
	field, known := tomlFields(reflect.TypeFor[Drive]())[name]
	if !known {
		return driveKey{}, fmt.Errorf("drive key %q is not a drive setting", name)
	}
	valueType := field.Type
	if valueType.Kind() == reflect.Pointer {
		valueType = valueType.Elem()
	}

	switch valueType {
	case reflect.TypeFor[bool]():
		if value != "true" && value != "false" {
			return driveKey{}, fmt.Errorf("drive key %q takes true or false, not %q", name, value)
		}

		return driveKey{name: name, formattedValue: value}, nil
	case reflect.TypeFor[string]():
		return driveKey{name: name, formattedValue: tomlString(value)}, nil
	default:
		return driveKey{}, fmt.Errorf("drive key %q holds a list; it cannot be set to one value", name)
	}
}

// withDriveKeysSet returns config text with each key set in the drive's
// section: an existing line is replaced, keeping its inline comment, and a
// missing one is inserted after the header, in the order given.
func withDriveKeysSet(data []byte, canonicalID driveid.CanonicalID, keys []driveKey) ([]byte, error) {
	lines, headerIdx, err := driveSectionLines(data, canonicalID)
	if err != nil {
		return nil, err
	}

	insertAt := headerIdx + 1
	for _, key := range keys {
		contentStart, contentEnd := sectionContentRange(lines, headerIdx)
		if idx, keyFound := findKeyInRange(lines, contentStart, contentEnd, key.name); keyFound {
			lines[idx].raw = renderKeyValueLine(key.name, key.formattedValue, lines[idx].inlineComment)
			continue
		}

		lines = slices.Insert(lines, insertAt, parseLine(renderKeyValueLine(key.name, key.formattedValue, "")))
		insertAt++
	}

	return []byte(renderLines(lines)), nil
}

// driveSectionLines is config text as lines, and the index of the drive's
// section header in them.
func driveSectionLines(data []byte, canonicalID driveid.CanonicalID) ([]parsedLine, int, error) {
	lines := parseLines(string(data))
	headerIdx, found := findSectionByName(lines, canonicalID.String())
	if !found {
		return nil, 0, fmt.Errorf("drive section %q not found in config", canonicalID.String())
	}

	return lines, headerIdx, nil
}

// withDriveKeysDeleted returns config text without the keys in the drive's
// section. A key the section does not have is skipped.
func withDriveKeysDeleted(data []byte, canonicalID driveid.CanonicalID, keys ...string) ([]byte, error) {
	lines, headerIdx, err := driveSectionLines(data, canonicalID)
	if err != nil {
		return nil, err
	}

	for _, key := range keys {
		contentStart, contentEnd := sectionContentRange(lines, headerIdx)
		if idx, found := findKeyInRange(lines, contentStart, contentEnd, key); found {
			lines = slices.Delete(lines, idx, idx+1)
		}
	}

	return []byte(renderLines(lines)), nil
}

// withDriveSectionDeleted returns config text without the drive's section and
// the blank lines before its header.
func withDriveSectionDeleted(data []byte, canonicalID driveid.CanonicalID) ([]byte, error) {
	lines, headerIdx, err := driveSectionLines(data, canonicalID)
	if err != nil {
		return nil, err
	}

	_, contentEnd := sectionContentRange(lines, headerIdx)
	start := headerIdx
	for start > 0 && lines[start-1].kind == lineBlank {
		start--
	}

	return []byte(renderLines(slices.Delete(lines, start, contentEnd))), nil
}

// editConfig replaces the text of the config file at path with what edit
// makes of it, in one locked write.
func (l configLocker) editConfig(ctx context.Context, path string, edit func(data []byte) ([]byte, error)) error {
	return l.withMutationLock(ctx, path, false, func() error {
		data, err := readManagedFile(path)
		if err != nil {
			return fmt.Errorf("reading config file: %w", err)
		}
		content, err := edit(data)
		if err != nil {
			return err
		}

		return atomicWriteFile(path, content)
	})
}

// SetDrivePause records in one locked write that a drive is paused until the
// given time, or, with the zero time, until it is resumed. The end time of an
// earlier pause never outlives it, and no reader meets a timed pause without
// its end.
func SetDrivePause(ctx context.Context, path string, canonicalID driveid.CanonicalID, until time.Time) error {
	return defaultConfigLocker().setDrivePause(ctx, path, canonicalID, until)
}

func (l configLocker) setDrivePause(
	ctx context.Context, path string, canonicalID driveid.CanonicalID, until time.Time,
) error {
	keys := []driveKey{{name: pausedKey, formattedValue: "true"}}
	if !until.IsZero() {
		keys = append(keys, driveKey{name: pausedUntilKey, formattedValue: tomlString(until.Format(time.RFC3339))})
	}

	return l.editConfig(ctx, path, func(data []byte) ([]byte, error) {
		if until.IsZero() {
			var err error
			if data, err = withDriveKeysDeleted(data, canonicalID, pausedUntilKey); err != nil {
				return nil, err
			}
		}

		return withDriveKeysSet(data, canonicalID, keys)
	})
}

// ClearDrivePause removes a drive's pause and its end time in one locked
// write. A drive that is not paused is left as it is.
func ClearDrivePause(ctx context.Context, path string, canonicalID driveid.CanonicalID) error {
	return defaultConfigLocker().clearDrivePause(ctx, path, canonicalID)
}

func (l configLocker) clearDrivePause(ctx context.Context, path string, canonicalID driveid.CanonicalID) error {
	return l.editConfig(ctx, path, func(data []byte) ([]byte, error) {
		return withDriveKeysDeleted(data, canonicalID, pausedKey, pausedUntilKey)
	})
}

// DeleteDriveSection removes a drive section, header and keys, from the
// config file.
func DeleteDriveSection(ctx context.Context, path string, canonicalID driveid.CanonicalID) error {
	return defaultConfigLocker().editConfig(ctx, path, func(data []byte) ([]byte, error) {
		return withDriveSectionDeleted(data, canonicalID)
	})
}

// chooseDefaultSyncDir computes a default sync directory for a drive. Uses a two-level
// scheme: base name first, disambiguated with display name then account ID on collision.
// All callers must pass existingDirs (tilde-expanded or unexpanded) for accurate
// collision detection.
//
// Personal:   ~/OneDrive → ~/OneDrive - {displayName} → ~/OneDrive - {account ID}
// Business:   ~/OneDrive - {OrgName} → ~/OneDrive - {OrgName} - {displayName} → + {account ID}
//
//	(~/OneDrive - Business if no org name)
//
// SharePoint: ~/SharePoint - {site} - {library} → + {displayName} → + {account ID}
func chooseDefaultSyncDir(cid driveid.CanonicalID, orgName, displayName string, existingDirs []string) string {
	base := baseSyncDir(cid, orgName, displayName)
	if base == "" {
		return ""
	}

	if !containsExpanded(existingDirs, base) {
		return base
	}

	// Level 1: disambiguate with display name (friendly).
	if displayName != "" {
		withName := base + " - " + sanitizePathComponent(displayName)
		if !containsExpanded(existingDirs, withName) {
			return withName
		}
	}

	// Level 2: disambiguate with the account ID (guaranteed unique).
	return base + " - " + cid.AccountID()
}

// baseSyncDir returns the base sync directory name for a drive type, without
// collision detection; otherSyncDirs uses it for drives whose section leaves
// sync_dir to the default.
//
// The displayName parameter is only used for shared drives (to create
// per-drive subdirectories under ~/OneDrive-Shared/). Personal, business,
// and SharePoint drives ignore it.
func baseSyncDir(cid driveid.CanonicalID, orgName, displayName string) string {
	switch cid.DriveType() {
	case driveTypePersonal:
		return "~/OneDrive"
	case driveTypeBusiness:
		if orgName != "" {
			return "~/OneDrive - " + sanitizePathComponent(orgName)
		}

		return "~/OneDrive - Business"
	case driveTypeSharePoint:
		site, lib := cid.Site(), cid.Library()
		if site != "" && lib != "" {
			return fmt.Sprintf("~/SharePoint - %s - %s",
				sanitizePathComponent(site), sanitizePathComponent(lib))
		}

		return "~/SharePoint"
	case driveTypeShared:
		if displayName != "" {
			return "~/OneDrive-Shared/" + sanitizePathComponent(displayName)
		}

		return "~/OneDrive-Shared"
	default:
		return ""
	}
}

// containsExpanded compares with tilde expansion so
// "~/OneDrive" matches "/home/user/OneDrive".
func containsExpanded(dirs []string, candidate string) bool {
	expanded := ExpandTilde(candidate)

	for _, d := range dirs {
		if ExpandTilde(d) == expanded {
			return true
		}
	}

	return false
}

// sanitizePathComponent replaces filesystem-unsafe characters with "-".
func sanitizePathComponent(s string) string {
	// Replace: / \ : < > " | ? *
	replacer := strings.NewReplacer(
		"/", "-",
		"\\", "-",
		":", "-",
		"<", "-",
		">", "-",
		"\"", "-",
		"|", "-",
		"?", "-",
		"*", "-",
	)

	result := replacer.Replace(s)

	// Collapse consecutive dashes.
	for strings.Contains(result, "--") {
		result = strings.ReplaceAll(result, "--", "-")
	}

	return strings.Trim(result, "- ")
}

// atomicWriteFile writes data to a temporary file in the same directory as
// path, then renames it to the target path. This prevents partial writes
// from corrupting a managed file (config, catalog) on crash. AtomicWrite
// creates missing parent directories with configDirPermissions. Files are
// created with configFilePermissions (0600).
func atomicWriteFile(path string, data []byte) (err error) {
	root, name, err := fsroot.OpenPath(path)
	if err != nil {
		return fmt.Errorf("opening the directory of %s: %w", path, err)
	}

	if err := root.AtomicWrite(name, data, configFilePermissions, configDirPermissions, ".config-*.tmp"); err != nil {
		return fmt.Errorf("writing %s: %w", path, err)
	}

	return nil
}
