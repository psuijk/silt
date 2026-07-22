package api

import (
	"time"

	"gopkg.in/yaml.v3"
)

// Project is silt's registry entry for one managed project: its stable id and the
// vault (the on-disk directory) it points at. A vault is silt-agnostic and holds no
// engine state; the Project is silt's record of managing it. Source config is loaded
// separately (Store.LoadConfig) so listing projects stays cheap.
type Project struct {
	ID        string // stable project id (== ProjectConfig.ID; the `project:` in project.yml)
	VaultPath string // filesystem path to the vault (where raw/ lives)
}

// ProjectConfig is a project's parsed, validated config: the source set as a raw/
// folder tree, plus output settings. This is the live config's in-memory form —
// project.yml is only its import/export representation (0006/0013).
type ProjectConfig struct {
	ID       string       // the project's own id (== Project.ID); authored as `project:` in project.yml (§7)
	Raw      FolderConfig // the raw/ tree ROOT: Raw.Sources land at raw/, Raw.Folders nest below (0012)
	Output   OutputConfig
	Schedule string // optional cron for passive freshness (serve only, §9)
}

// FolderConfig is one node in the raw/ destination tree. Its Layout inherits into
// nested Folders unless a child overrides it (0012). Sources listed here land
// directly under this folder — so a vault with no subfolders is just the root's
// Sources with empty Folders. (Folder-level transform/retention defaults: M6.)
type FolderConfig struct {
	Name         string         // path segment (e.g. "references"); empty for the raw/ root; joins with ancestors
	NameTemplate string         // this folder's `layout:` (optional); inherited by nested folders (0012/0016)
	Sources      []SourceConfig // sources that land in this folder (Dest/NameTemplate already resolved)
	Folders      []FolderConfig // nested subfolders (0012)
}

// Sources flattens every source out of the raw/ folder tree, in depth-first order,
// each with its Dest and NameTemplate already resolved. The run loop and status use
// this flat view; the tree itself is kept for the folder lifecycle seam (0005/0016).
func (p ProjectConfig) Sources() []SourceConfig {
	var out []SourceConfig
	var walk func(FolderConfig)
	walk = func(f FolderConfig) {
		out = append(out, f.Sources...)
		for _, sub := range f.Folders {
			walk(sub)
		}
	}
	walk(p.Raw)
	return out
}

// SourceConfig is one source as the parser resolves it. It spans a few domains:
// identity (Key, Type); placement (Dest = the raw/ folder, NameTemplate = the name/
// path within it); fetch (RawConfig undecoded → FetchParams, the connector's own
// params from ParseConfig); and processing (Transform). There is no per-source dest
// — the folder is the destination (0005).
type SourceConfig struct {
	Key          string           // unique source key; owns its artifacts via source_key
	Type         string           // connector type ("readai", "gdoc", "local", ...)
	Dest         string           // resolved raw/ subfolder the files land in (from folder nesting; not overridable)
	NameTemplate string           // path template WITHIN Dest (the `layout:` config key; may include subfolders); §6.2
	RawConfig    yaml.Node        // the connector's `config:` block, undecoded — input to ParseConfig
	FetchParams  any              // the connector's own params from ParseConfig — how to fetch (gdoc: doc_id, jira: jql)
	Transform    *TransformConfig // optional transform; nil = the default no-transform path
}

// TransformConfig declares a source's transform: either a compiled Builtin by name
// or an external Exec program (§4.2, §5). Exactly one is set.
type TransformConfig struct {
	Builtin string        // built-in transformer name (e.g. "docx_to_md")
	Exec    []string      // external program + args (mutually exclusive with Builtin)
	Timeout time.Duration // wall-clock limit for Exec
}

// OutputConfig controls how the payload manifest is composed on demand (§7, 0011).
type OutputConfig struct {
	Format string // ManifestWriter name (e.g. "markdown_manifest")
	Window Window // since_last_ingestion (default) | latest | all
	Path   string // OPTIONAL: also materialize a copy of the payload here
}
