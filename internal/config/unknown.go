package config

import (
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
)

// maxLevenshteinDistance is the maximum edit distance for "did you mean?"
// suggestions when unknown config keys are detected.
const maxLevenshteinDistance = 3

// tomlFields is the keys a config struct reads and the type of value each
// holds, a pointer's without the pointer: the fields' toml tags, those of
// embedded structs included. The structs are the one list of config keys.
func tomlFields(config reflect.Type) map[string]reflect.Type {
	fields := make(map[string]reflect.Type)
	for field := range config.Fields() {
		if field.Anonymous {
			maps.Copy(fields, tomlFields(field.Type))
			continue
		}
		key, _, _ := strings.Cut(field.Tag.Get("toml"), ",")
		if key == "-" {
			continue
		}

		fields[key] = field.Type
		if field.Type.Kind() == reflect.Pointer {
			fields[key] = field.Type.Elem()
		}
	}

	return fields
}

// globalKeys is the flat top-level keys of the config file, sorted, so two
// keys equally close to a typo suggest the same one every time.
func globalKeys() []string {
	return slices.Sorted(maps.Keys(tomlFields(reflect.TypeFor[Config]())))
}

// driveKeyTypes is every key a drive section may hold, with the type of its
// value.
func driveKeyTypes() map[string]reflect.Type {
	return tomlFields(reflect.TypeFor[Drive]())
}

// collectUnknownGlobalKeyErrors inspects TOML metadata for undecoded keys
// and returns individual errors for each unknown global key. Drive sections
// (keys containing ":") are skipped because they are parsed separately.
// Used by both the strict path (checkUnknownKeys) and the lenient path
// (LoadOrDefaultLenient, which collects these as warnings).
func collectUnknownGlobalKeyErrors(md *toml.MetaData) []error {
	var errs []error

	for _, key := range md.Undecoded() {
		// Skip drive sections — they contain ":" and are handled separately.
		topKey := key[0]
		if strings.Contains(topKey, ":") {
			continue
		}

		errs = append(errs, unknownGlobalKeyError(topKey))
	}

	return errs
}

// checkUnknownKeys wraps collectUnknownGlobalKeyErrors for the strict loading
// path, joining all errors into a single error.
func checkUnknownKeys(md *toml.MetaData) error {
	return errors.Join(collectUnknownGlobalKeyErrors(md)...)
}

// unknownGlobalKeyError describes an unknown top-level key, suggesting the
// closest known one when there is one.
func unknownGlobalKeyError(key string) error {
	if suggestion := closestMatch(key, globalKeys()); suggestion != "" {
		return fmt.Errorf("unknown config key %q — did you mean %q?", key, suggestion)
	}

	return fmt.Errorf("unknown config key %q", key)
}

// collectDriveUnknownKeyErrors returns individual errors for each unknown key
// in a drive section, in the order of their names.
func collectDriveUnknownKeyErrors(driveMap map[string]any, canonicalID string) []error {
	var errs []error

	known := driveKeyTypes()
	knownList := slices.Sorted(maps.Keys(known))

	for _, key := range slices.Sorted(maps.Keys(driveMap)) {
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
