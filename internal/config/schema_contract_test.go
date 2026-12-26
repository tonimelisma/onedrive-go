package config

import (
	"bytes"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func repoRootFromConfigPackage(t *testing.T) string {
	t.Helper()

	wd, err := os.Getwd()
	require.NoError(t, err)

	return filepath.Clean(filepath.Join(wd, "..", ".."))
}

// docFields is the field table under header in the document at path, given from
// the docs folder: each key and what the default column says of it.
func docFields(t *testing.T, path, header string) map[string]string {
	t.Helper()

	data, err := os.ReadFile(filepath.Join(repoRootFromConfigPackage(t), "docs", filepath.FromSlash(path)))
	require.NoError(t, err)
	_, section, found := strings.Cut(string(data), "\n"+header+"\n")
	require.True(t, found, "%s has no %q", path, header)
	level, _, _ := strings.Cut(header, " ")
	section, _, _ = strings.Cut(section, "\n"+level+" ")

	fields := map[string]string{}
	for row := range strings.Lines(section) {
		if cells := strings.Split(row, "|"); strings.HasPrefix(row, "| `") {
			require.Greater(t, len(cells), 4, "unexpected field row: %q", row)
			fields[strings.Trim(cells[1], " `")] = strings.Trim(cells[3], " `\"")
		}
	}

	return fields
}

// The first-login template shows every global setting at the default the program
// uses, and its examples of drive settings load.
//
// Validates: R-4.2.1, R-4.9.1
func TestDefaultConfigTemplate_ShowsEveryGlobalSettingAtItsDefault(t *testing.T) {
	t.Parallel()

	uncommented := regexp.MustCompile(`(?m)^# +([a-z_]+ = )`).ReplaceAllString(defaultConfigTemplate(), "$1")
	uncommented = strings.Replace(uncommented, "ignore_junk_files", "[\"personal:4x4liijxfons\"]\nignore_junk_files", 1)

	var written map[string]any
	_, err := toml.Decode(uncommented, &written)
	require.NoError(t, err)
	drives, isTable := written["personal:4x4liijxfons"].(map[string]any)
	require.True(t, isTable)
	assert.Subset(t, slices.Collect(maps.Keys(drives)), slices.Collect(maps.Keys(tomlFields(reflect.TypeFor[DriveFilterConfig]()))))
	delete(written, "personal:4x4liijxfons")
	assert.ElementsMatch(t, slices.Collect(maps.Keys(tomlFields(reflect.TypeFor[Config]()))), slices.Collect(maps.Keys(written)))

	cfg, err := parseValidConfig("config.toml", []byte(uncommented))
	require.NoError(t, err)
	assert.Len(t, cfg.Drives, 1)
	cfg.Drives = DefaultConfig().Drives
	assert.Equal(t, DefaultConfig(), cfg)
}

// The user documentation and the engineering reference name exactly the keys
// there are, and a global setting's default as the program has it.
//
// Validates: R-4.9.1, R-4.9.4
func TestConfigDocs_NameExactlyTheKeysAndTheirDefaults(t *testing.T) {
	t.Parallel()

	var encoded bytes.Buffer
	require.NoError(t, toml.NewEncoder(&encoded).Encode(DefaultConfig()))
	var defaults map[string]any
	_, err := toml.Decode(encoded.String(), &defaults)
	require.NoError(t, err)

	for path, headers := range map[string][2]string{
		"configuration.md": {"## Global settings", "## Drive settings"},
		"design/config.md": {"### Global Fields", "### Per-Drive Fields"},
	} {
		global := docFields(t, path, headers[0])
		assert.ElementsMatch(t, slices.Collect(maps.Keys(tomlFields(reflect.TypeFor[Config]()))), slices.Collect(maps.Keys(global)), path)
		assert.ElementsMatch(t, slices.Collect(maps.Keys(tomlFields(reflect.TypeFor[Drive]()))), slices.Collect(maps.Keys(docFields(t, path, headers[1]))), path)
		for key, documented := range global {
			if key == "log_file" {
				assert.Contains(t, documented, "logs/onedrive-go.log", path)
				continue
			}
			assert.Equal(t, fmt.Sprint(defaults[key]), documented, "%s in %s", key, path)
		}
	}
}
