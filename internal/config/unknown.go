package config

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
)

// maxLevenshteinDistance is the maximum edit distance for "did you mean?"
// suggestions when unknown config keys are detected.
const maxLevenshteinDistance = 3

// newKnownGlobalKeys returns the set of valid flat top-level keys in the
// config file. Returns a fresh map each call to avoid package-level mutable
// state — config loading is infrequent so the allocation is negligible.
func newKnownGlobalKeys() map[string]bool {
	return map[string]bool{
		// Transfer settings
		"transfer_workers": true, "check_workers": true,
		// Safety settings
		"min_free_space": true,
		// Sync settings
		"poll_interval": true, "websocket": true, "dry_run": true,
		// Logging settings
		"log_level": true, "log_file": true, "log_format": true, "log_retention_days": true, "activity_log": true,
	}
}

// newKnownGlobalKeysList returns the sorted slice form of known global keys
// for Levenshtein matching. Sorted for deterministic suggestions when two
// candidates have the same edit distance.
func newKnownGlobalKeysList() []string {
	return slices.Sorted(maps.Keys(newKnownGlobalKeys()))
}

// driveKeyKind is the TOML value kind a drive-section key holds.
type driveKeyKind int

const (
	driveKeyString driveKeyKind = iota + 1
	driveKeyBool
	driveKeyStringList
)

// newDriveKeyKinds is the drive-section schema: every key a drive section may
// hold, with the kind of value it holds. Both the unknown-key check and the
// config writers learn a key from it, and a schema test holds it to the
// Drive struct. Returns a fresh map each call to avoid package-level mutable
// state.
func newDriveKeyKinds() map[string]driveKeyKind {
	return map[string]driveKeyKind{
		syncDirKey:          driveKeyString,
		pausedKey:           driveKeyBool,
		pausedUntilKey:      driveKeyString,
		displayNameKey:      driveKeyString,
		"owner":             driveKeyString,
		"ignored_dirs":      driveKeyStringList,
		"included_dirs":     driveKeyStringList,
		"ignored_paths":     driveKeyStringList,
		"ignore_dotfiles":   driveKeyBool,
		"ignore_junk_files": driveKeyBool,
		"follow_symlinks":   driveKeyBool,
		"cross_filesystems": driveKeyBool,
	}
}

// newKnownDriveKeysList returns the sorted slice form of known drive keys
// for Levenshtein matching. Sorted for deterministic suggestions when two
// candidates have the same edit distance.
func newKnownDriveKeysList() []string {
	return slices.Sorted(maps.Keys(newDriveKeyKinds()))
}

// collectUnknownGlobalKeyErrors inspects TOML metadata for undecoded keys
// and returns individual errors for each unknown global key. Drive sections
// (keys containing ":") are skipped because they are parsed separately.
// Used by both the strict path (checkUnknownKeys) and the lenient path
// (LoadOrDefaultLenient, which collects these as warnings).
func collectUnknownGlobalKeyErrors(md *toml.MetaData) []error {
	undecoded := md.Undecoded()
	if len(undecoded) == 0 {
		return nil
	}

	var errs []error

	for _, key := range undecoded {
		keyStr := key.String()

		// Skip drive sections — they contain ":" and are handled separately.
		topKey := strings.SplitN(keyStr, ".", 2)[0]
		if strings.Contains(topKey, ":") {
			continue
		}

		if err := buildGlobalKeyError(keyStr); err != nil {
			errs = append(errs, err)
		}
	}

	return errs
}

// checkUnknownKeys wraps collectUnknownGlobalKeyErrors for the strict loading
// path, joining all errors into a single error.
func checkUnknownKeys(md *toml.MetaData) error {
	return errors.Join(collectUnknownGlobalKeyErrors(md)...)
}

// buildGlobalKeyError creates a descriptive error for an unknown top-level key,
// optionally suggesting the closest known key. Returns nil if the key is known.
func buildGlobalKeyError(keyStr string) error {
	// For nested keys like "parent.child", extract the top-level field name.
	parts := strings.SplitN(keyStr, ".", 2)
	fieldName := parts[0]

	if newKnownGlobalKeys()[fieldName] {
		return nil
	}

	suggestion := closestMatch(fieldName, newKnownGlobalKeysList())
	if suggestion != "" {
		return fmt.Errorf("unknown config key %q — did you mean %q?", fieldName, suggestion)
	}

	return fmt.Errorf("unknown config key %q", fieldName)
}

// collectDriveUnknownKeyErrors returns individual errors for each unknown key
// in a drive section. Used by driveSectionDecoder.decode for both strict and
// lenient parsing modes.
func collectDriveUnknownKeyErrors(driveMap map[string]any, canonicalID string) []error {
	var errs []error

	known := newDriveKeyKinds()
	knownList := newKnownDriveKeysList()

	for key := range driveMap {
		if _, isKnown := known[key]; isKnown {
			continue
		}

		suggestion := closestMatch(key, knownList)
		if suggestion != "" {
			errs = append(errs, fmt.Errorf(
				"unknown key %q in drive [%q] — did you mean %q?", key, canonicalID, suggestion))
		} else {
			errs = append(errs, fmt.Errorf("unknown key %q in drive [%q]", key, canonicalID))
		}
	}

	return errs
}

// closestMatch finds the closest known key by Levenshtein distance.
// Returns empty string if no match is within maxLevenshteinDistance.
func closestMatch(unknown string, known []string) string {
	best := ""
	bestDist := maxLevenshteinDistance + 1

	for _, k := range known {
		d := levenshtein(unknown, k)
		if d < bestDist {
			bestDist = d
			best = k
		}
	}

	if bestDist <= maxLevenshteinDistance {
		return best
	}

	return ""
}

// levenshtein computes the edit distance between two strings.
func levenshtein(a, b string) int {
	if a == "" {
		return len(b)
	}

	if b == "" {
		return len(a)
	}

	// Use single-row optimization to avoid allocating a full matrix.
	prev := make([]int, len(b)+1)
	curr := make([]int, len(b)+1)

	for j := range prev {
		prev[j] = j
	}

	for i := range len(a) {
		curr[0] = i + 1

		for j := range len(b) {
			cost := 1
			if a[i] == b[j] {
				cost = 0
			}

			curr[j+1] = min(curr[j]+1, prev[j+1]+1, prev[j]+cost)
		}

		prev, curr = curr, prev
	}

	return prev[len(b)]
}
