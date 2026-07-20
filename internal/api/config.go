package api

import (
	"time"

	"gopkg.in/yaml.v3"
)

// Vault is a registry entry: a project silt manages. Its source config is loaded
// separately (Store.LoadConfig) so listing vaults stays cheap.
type Vault struct {
	ID       string // stable project/vault id
	Location string // filesystem path to the vault (where raw/ lives)
}

// ProjectConfig is a project's parsed, validated config: the source set as a raw/
// folder tree, plus output settings. This is the live config's in-memory form —
// project.yml is only its import/export representation (0006/0013).
type ProjectConfig struct {
	Project  string       // project id / name (§7 `project:`)
	Raw      FolderConfig // the raw/ tree ROOT: Raw.Sources land at raw/, Raw.Folders nest below (0012)
	Output   OutputConfig
	Schedule string // optional cron for passive freshness (serve only, §9)
}

// FolderConfig is one node in the raw/ destination tree. Its Layout inherits into
// nested Folders unless a child overrides it (0012). Sources listed here land
// directly under this folder — so a vault with no subfolders is just the root's
// Sources with empty Folders. (Folder-level transform/retention defaults: M6.)
type FolderConfig struct {
	Name    string         // path segment (e.g. "references"); empty for the raw/ root; joins with ancestors
	Layout  string         // optional path template; inherited by nested folders
	Sources []SourceConfig // sources that land in this folder
	Folders []FolderConfig // nested subfolders (0012)
}

// SourceConfig is one source as the parser resolves it: identity + connector type
// + the folder it lands in + the layout template, plus its connector `config:`
// block both raw (RawConfig) and decoded (Decoded, filled by Connector.ParseConfig,
// §4.1). There is no per-source dest — the folder is the destination (0005).
type SourceConfig struct {
	Key       string           // unique source key; owns its artifacts via source_key
	Type      string           // connector type ("readai", "gdoc", "local", ...)
	Dest      string           // resolved destination folder path under raw/
	Layout    string           // resolved layout template (inherited or overridden)
	RawConfig yaml.Node        // the connector's `config:` block, undecoded
	Decoded   any              // typed config from Connector.ParseConfig (§4.1)
	Transform *TransformConfig // optional transform; nil = the default no-transform path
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
