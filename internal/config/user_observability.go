package config

import (
	"fmt"
	"os"
	"strconv"

	"gopkg.in/yaml.v3"
)

// InvestigationSetting is what `nitpick observability enable` writes into the
// user-level file. Nil and empty fields are left as they are, so a second run
// that names only the URL does not reset a service name chosen earlier.
type InvestigationSetting struct {
	URL         string
	KeyEnv      string
	KeyFile     string
	ServiceName string
	// CaptureContent is nil to leave capture_content alone.
	CaptureContent *bool
}

// SetInvestigation turns the investigation exporter on in the user-level file
// and writes the keys it needs. Only the observability block is edited. A key
// source other than the one named is removed, because key_env is tried before
// key_file and before the keystore and a stale one would shadow the new choice.
func SetInvestigation(path string, s InvestigationSetting) error {
	return editUserFile(path, func(root *yaml.Node) error {
		obs := mapping(root, "observability")
		setScalar(obs, "enabled", "true")
		find(obs, "enabled").Tag = "!!bool"
		setScalar(obs, "exporter", ExporterInvestigation)
		inv := mapping(obs, "investigation")
		setScalar(inv, "url", s.URL)
		remove(inv, "key_env")
		remove(inv, "key_file")
		if s.KeyEnv != "" {
			setScalar(inv, "key_env", s.KeyEnv)
		}
		if s.KeyFile != "" {
			setScalar(inv, "key_file", s.KeyFile)
		}
		if s.ServiceName != "" {
			setScalar(obs, "service_name", s.ServiceName)
		}
		if s.CaptureContent != nil {
			setScalar(obs, "capture_content", strconv.FormatBool(*s.CaptureContent))
			find(obs, "capture_content").Tag = "!!bool"
		}
		return nil
	})
}

// DisableObservability sets observability.enabled to false when the file has
// an observability block, and reports whether it changed anything. It never
// creates the block: disabling what was never enabled writes nothing.
func DisableObservability(path string) (bool, error) {
	changed := false
	err := editUserFile(path, func(root *yaml.Node) error {
		obs := find(root, "observability")
		if obs == nil || obs.Kind != yaml.MappingNode {
			return nil
		}
		if v := find(obs, "enabled"); v != nil && v.Value == "false" {
			return nil
		}
		setScalar(obs, "enabled", "false")
		find(obs, "enabled").Tag = "!!bool"
		changed = true
		return nil
	})
	return changed, err
}

// ReadObservability returns the observability section of the user-level file
// at path over the defaults. A file that is missing gives the defaults. It
// reads only that section, for a command that reports on it: a full load
// would fail on a file with no model in it yet.
func ReadObservability(path string) (Observability, error) {
	out := DefaultObservability()
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return out, nil
		}
		return out, fmt.Errorf("read %s: %w", path, err)
	}
	doc := struct {
		Observability *Observability `yaml:"observability"`
	}{Observability: &out}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return DefaultObservability(), fmt.Errorf("%s is not valid YAML: %w", path, err)
	}
	return out, nil
}
