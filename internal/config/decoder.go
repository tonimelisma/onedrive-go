package config

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
)

// decodeConfig reads the config file's bytes into cfg: its sections with a ":"
// in their name are its drives, and every other name at the top is a global
// setting. problems is what is wrong with the drives, in the order of their
// names, and then the names that are no setting. A section it cannot read as a
// drive is left out; an unknown key is reported and its drive kept. The strict
// load fails on any problem, the lenient one shows them as warnings. err is a
// file that is not TOML, or a setting of the wrong type. Every value is decoded
// from the document's own primitives, so a type error names the line in
// config.toml where it is.
func decodeConfig(data []byte, cfg *Config) (problems []error, err error) {
	var settings map[string]toml.Primitive
	md, err := toml.Decode(string(data), &settings)
	if err != nil {
		return nil, err //nolint:wrapcheck // parseConfig names the file
	}

	for _, name := range slices.Sorted(maps.Keys(settings)) {
		if !strings.Contains(name, ":") {
			continue
		}
		section := settings[name]
		delete(settings, name)

		canonicalID, idErr := driveid.NewCanonicalID(name)
		if idErr != nil {
			problems = append(problems, fmt.Errorf("drive section [%q]: %w; correct or complete the ID, or remove the section: "+
				"a section is named by its drive's ID, which 'onedrive-go drive list' shows", name, idErr))
			continue
		}
		if md.Type(name) != "Hash" {
			problems = append(problems, fmt.Errorf("drive section [%q] must be a table", name))
			continue
		}
		var values map[string]toml.Primitive
		if tableErr := md.PrimitiveDecode(section, &values); tableErr != nil {
			problems = append(problems, fmt.Errorf("drive section [%q]: %w", name, tableErr))
			continue
		}
		var drive Drive
		unknown, valueErr := decodeTable(&md, values, &drive, "key", fmt.Sprintf(" in drive [%q]", name))
		problems = append(problems, unknown...)
		if valueErr != nil {
			problems = append(problems, fmt.Errorf("drive section [%q]: decoding drive data: %w", name, valueErr))
			continue
		}
		cfg.Drives[canonicalID] = drive
	}

	unknown, err := decodeTable(&md, settings, cfg, "config key", "")

	return append(problems, unknown...), err
}
