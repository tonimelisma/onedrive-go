package config

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
)

// decodeDriveSections adds the drives of a config file, its sections with a
// ":" in their name, to cfg and returns what is wrong with them, in the order
// of their names. A section it cannot read as a drive is left out; an unknown
// key is reported and its drive kept. The strict load fails on any problem,
// the lenient one shows them as warnings. A section is decoded from the
// document's own primitives, so a type error names the line in config.toml
// where the bad value is.
func decodeDriveSections(data []byte, cfg *Config) []error {
	var sections map[string]toml.Primitive
	md, err := toml.Decode(string(data), &sections)
	if err != nil {
		return []error{fmt.Errorf("decoding drive sections: %w", err)}
	}

	var problems []error
	for _, key := range slices.Sorted(maps.Keys(sections)) {
		if !strings.Contains(key, ":") {
			continue
		}

		canonicalID, err := driveid.NewCanonicalID(key)
		if err != nil {
			problems = append(problems, fmt.Errorf("drive section [%q]: %w; "+
				"a section is named by its drive's ID, which 'onedrive-go drive list' shows", key, err))
			continue
		}
		if md.Type(key) != "Hash" {
			problems = append(problems, fmt.Errorf("drive section [%q] must be a table", key))
			continue
		}
		var keys map[string]any
		if err := md.PrimitiveDecode(sections[key], &keys); err != nil {
			problems = append(problems, fmt.Errorf("drive section [%q]: %w", key, err))
			continue
		}
		problems = append(problems, collectDriveUnknownKeyErrors(keys, key)...)

		var drive Drive
		if err := md.PrimitiveDecode(sections[key], &drive); err != nil {
			problems = append(problems, fmt.Errorf("drive section [%q]: decoding drive data: %w", key, err))
			continue
		}
		cfg.Drives[canonicalID] = drive
	}

	return problems
}
