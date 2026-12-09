package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"
)

// SetServerURL writes server.url into the user-level file at path, creating the file and
// its directory when they are not there. It edits the document and does not regenerate
// it: every other key, and the comments around them, stay as the person wrote them.
//
// The file is written with owner-only permissions and replaced atomically, so a crash
// part way cannot leave a half-written configuration that the next review would fail
// to read.
func SetServerURL(path, serverURL string) error {
	got, err := NormalizeServerURL(serverURL)
	if err != nil {
		return err
	}
	return editUserFile(path, func(root *yaml.Node) error {
		setScalar(mapping(root, "server"), "url", got)
		return nil
	})
}

// EnableServerGateway sets server.gateway to true in the user-level file, unless the person
// has already written that key either way. A person who set it to false chose to keep their own
// keys, and a later sign-in does not undo that. It reports whether it wrote anything.
func EnableServerGateway(path string) (bool, error) {
	wrote := false
	err := editUserFile(path, func(root *yaml.Node) error {
		server := mapping(root, "server")
		if find(server, "gateway") != nil {
			return nil
		}
		server.Content = append(server.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "gateway"},
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: "true"})
		wrote = true
		return nil
	})
	return wrote, err
}

// ClearServerURL removes server.url, and server.gateway with it, from the file when it names serverURL, and leaves it
// alone when it names another server: a person signed in to two servers who signs out of
// one has not asked to unconfigure the other. It reports whether it removed anything.
func ClearServerURL(path, serverURL string) (bool, error) {
	got, err := NormalizeServerURL(serverURL)
	if err != nil {
		return false, err
	}
	removed := false
	err = editUserFile(path, func(root *yaml.Node) error {
		server := find(root, "server")
		if server == nil || server.Kind != yaml.MappingNode {
			return nil
		}
		if v := find(server, "url"); v == nil || v.Value != got {
			return nil
		}
		remove(server, "url")
		// With no server there is nothing for the gateway to be on, and a file that kept
		// gateway: true would fail every review until the person found the line.
		remove(server, "gateway")
		if len(server.Content) == 0 {
			remove(root, "server")
		}
		removed = true
		return nil
	})
	return removed, err
}

func editUserFile(path string, edit func(root *yaml.Node) error) error {
	if path == "" {
		return errors.New("no user-level configuration file to write")
	}
	raw, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read %s: %w", path, err)
	}
	var doc yaml.Node
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := yaml.Unmarshal(raw, &doc); err != nil {
			return fmt.Errorf("%s is not valid YAML, so it was left alone: %w", path, err)
		}
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		doc = yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}}
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return fmt.Errorf("%s is not a mapping of settings, so it was left alone", path)
	}
	if err := edit(root); err != nil {
		return err
	}
	var out bytes.Buffer
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := enc.Close(); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return writeAtomic(path, out.Bytes())
}

func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("make %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".nitpick-config-*")
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := os.Rename(name, path); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

func find(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

func remove(m *yaml.Node, key string) {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			m.Content = append(m.Content[:i], m.Content[i+2:]...)
			return
		}
	}
}

// mapping returns the mapping under key, adding it when it is not there or is empty.
func mapping(parent *yaml.Node, key string) *yaml.Node {
	if v := find(parent, key); v != nil && v.Kind == yaml.MappingNode {
		return v
	}
	remove(parent, key)
	v := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	parent.Content = append(parent.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, v)
	return v
}

func setScalar(m *yaml.Node, key, value string) {
	if v := find(m, key); v != nil {
		v.Kind, v.Tag, v.Value, v.Style = yaml.ScalarNode, "!!str", value, 0
		return
	}
	m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value})
}

// ReadServerURL returns server.url from the user-level file at path, or "" when the file
// or the key is not there. It reads only that key: this is for a command that wants the
// address a person last signed in to, and a full load would fail on a file that has no
// model in it yet.
func ReadServerURL(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var doc struct {
		Server struct {
			URL string `yaml:"url"`
		} `yaml:"server"`
	}
	if yaml.Unmarshal(raw, &doc) != nil {
		return ""
	}
	return doc.Server.URL
}
