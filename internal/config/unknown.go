package config

import (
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

// tomlFields is the keys a config struct reads, each with the field it sets:
// the fields' toml tags, those of embedded structs included. The structs are
// the one list of config keys.
func tomlFields(config reflect.Type) map[string]reflect.StructField {
	fields := make(map[string]reflect.StructField)
	for _, field := range reflect.VisibleFields(config) {
		key, _, _ := strings.Cut(field.Tag.Get("toml"), ",")
		if !field.Anonymous && key != "-" {
			fields[key] = field
		}
	}

	return fields
}

// decodeTable sets the fields of config, a pointer to a struct, from the table
// of the file whose values are values. A name is a key only in the key's own
// letter case, though the TOML decoder would take it in any: a file must not
// hold one setting twice, and what edits the file looks for the key as it is.
// unknown has an error for each other name, in the order of their names, and
// nothing is read from those. kind and where are the words before and after
// the name in it. A value of the wrong type is the error err.
func decodeTable(
	md *toml.MetaData, values map[string]toml.Primitive, config any, kind, where string,
) (unknown []error, err error) {
	into := reflect.ValueOf(config).Elem()
	fields := tomlFields(into.Type())
	for _, name := range slices.Sorted(maps.Keys(values)) {
		if field, isKey := fields[name]; isKey {
			if err := md.PrimitiveDecode(values[name], into.FieldByIndex(field.Index).Addr().Interface()); err != nil {
				return unknown, err //nolint:wrapcheck // it names the line and the key, and the caller the table
			}
			continue
		}
		hint := ""
		if suggestion := closestMatch(strings.ToLower(name), slices.Sorted(maps.Keys(fields))); suggestion != "" {
			hint = fmt.Sprintf(" — did you mean %q?", suggestion)
		}
		unknown = append(unknown, fmt.Errorf("unknown %s %q%s%s", kind, name, where, hint))
	}

	return unknown, nil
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
