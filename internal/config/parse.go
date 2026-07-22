// Package config parses (and later serializes) project.yml — the import/export
// form of the engine-owned config (0006/0013). Parse turns the authored YAML into a
// resolved api.ProjectConfig; the live config lives in Store.
package config

import (
	"bytes"
	"fmt"
	"maps"
	"path"
	"slices"
	"time"

	"github.com/psuijk/silt/internal/api"
	"gopkg.in/yaml.v3"
)

// authored mirrors the on-disk project.yml shape (0016): raw: is the root folder
// block; folder blocks nest under `folders:` at every level.
type authored struct {
	Project  string         `yaml:"project"`
	Raw      authoredFolder `yaml:"raw"`
	Output   authoredOutput `yaml:"output"`
	Schedule string         `yaml:"schedule"`
}

type authoredFolder struct {
	Layout  string                    `yaml:"layout"`
	Sources []authoredSource          `yaml:"sources"`
	Folders map[string]authoredFolder `yaml:"folders"`
}

type authoredSource struct {
	Type      string    `yaml:"type"`
	Key       string    `yaml:"key"`
	Config    yaml.Node `yaml:"config"`    // connector `config:` block, kept undecoded → RawConfig
	Transform yaml.Node `yaml:"transform"` // scalar (built-in) or map {exec, timeout}
	Triggers  yaml.Node `yaml:"triggers"`  // captured but not surfaced yet (serve, M9)
}

type authoredOutput struct {
	Format string `yaml:"format"`
	Window string `yaml:"window"`
	Path   string `yaml:"path"`
}

// Parse decodes project.yml bytes into a resolved api.ProjectConfig: the raw/ folder
// tree with each source's Dest (accumulated folder path) and NameTemplate (inherited
// layout) resolved. The connector `config:` block is kept undecoded in RawConfig for
// the connector's ParseConfig (§4.1). Unknown keys are rejected to catch typos.
func Parse(data []byte) (api.ProjectConfig, error) {
	var a authored
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&a); err != nil {
		return api.ProjectConfig{}, fmt.Errorf("config: parse: %w", err)
	}
	if a.Project == "" {
		return api.ProjectConfig{}, fmt.Errorf("config: missing `project`")
	}

	root, err := resolveFolder("", a.Raw, "", "")
	if err != nil {
		return api.ProjectConfig{}, err
	}
	return api.ProjectConfig{
		ID:       a.Project,
		Raw:      root,
		Output:   api.OutputConfig{Format: a.Output.Format, Window: api.Window(a.Output.Window), Path: a.Output.Path},
		Schedule: a.Schedule,
	}, nil
}

// resolveFolder walks one folder block, accumulating the dest path and inheriting
// the layout downward (a child's own layout overrides). name is "" for the raw/ root.
func resolveFolder(name string, af authoredFolder, parentDest, inheritedLayout string) (api.FolderConfig, error) {
	layout := af.Layout
	if layout == "" {
		layout = inheritedLayout
	}
	dest := parentDest
	if name != "" {
		dest = path.Join(parentDest, name)
	}

	fc := api.FolderConfig{Name: name, NameTemplate: layout}

	for _, as := range af.Sources {
		if as.Type == "" || as.Key == "" {
			return api.FolderConfig{}, fmt.Errorf("config: source in %q needs both `type` and `key`", "raw/"+dest)
		}
		tr, err := decodeTransform(as.Transform)
		if err != nil {
			return api.FolderConfig{}, fmt.Errorf("config: source %q: %w", as.Key, err)
		}
		fc.Sources = append(fc.Sources, api.SourceConfig{
			Key:          as.Key,
			Type:         as.Type,
			Dest:         dest,
			NameTemplate: layout,
			RawConfig:    as.Config,
			Transform:    tr,
		})
	}

	// nested folders, in a deterministic (sorted) order
	for _, n := range slices.Sorted(maps.Keys(af.Folders)) {
		if n == "" {
			return api.FolderConfig{}, fmt.Errorf("config: empty folder name under %q", "raw/"+dest)
		}
		sub, err := resolveFolder(n, af.Folders[n], dest, layout)
		if err != nil {
			return api.FolderConfig{}, err
		}
		fc.Folders = append(fc.Folders, sub)
	}
	return fc, nil
}

// decodeTransform reads the `transform:` node: a scalar names a built-in; a map is
// an external exec {exec: [...], timeout: <dur>} (§4.2/§5). Absent → nil.
func decodeTransform(n yaml.Node) (*api.TransformConfig, error) {
	switch n.Kind {
	case 0: // absent
		return nil, nil
	case yaml.ScalarNode:
		if n.Value == "" {
			return nil, nil
		}
		return &api.TransformConfig{Builtin: n.Value}, nil
	case yaml.MappingNode:
		var ex struct {
			Exec    []string `yaml:"exec"`
			Timeout string   `yaml:"timeout"`
		}
		if err := n.Decode(&ex); err != nil {
			return nil, fmt.Errorf("transform: %w", err)
		}
		if len(ex.Exec) == 0 {
			return nil, fmt.Errorf("transform: `exec` must be a non-empty command")
		}
		tc := &api.TransformConfig{Exec: ex.Exec}
		if ex.Timeout != "" {
			d, err := time.ParseDuration(ex.Timeout)
			if err != nil {
				return nil, fmt.Errorf("transform: bad timeout %q: %w", ex.Timeout, err)
			}
			tc.Timeout = d
		}
		return tc, nil
	default:
		return nil, fmt.Errorf("transform: must be a built-in name (string) or a map {exec, timeout}")
	}
}
