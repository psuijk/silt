package config

import (
	"testing"
	"time"

	"github.com/psuijk/silt/internal/api"
)

const sample = `
project: client-a
raw:
  sources:
    - { type: local, key: readme, config: { glob: "README.md" } }
  folders:
    transcripts:
      layout: "{date:2006-01}/{source_id}.{ext}"
      sources:
        - { type: readai, key: acme-calls, config: { workspace: acme } }
    tickets:
      sources:
        - { type: jira, key: abc-board, config: { jql: "project = ABC" } }
    references:
      layout: "{title}.{ext}"
      sources:
        - { type: gdoc, key: arch-guide, config: { doc_id: 1AbC } }
        - { type: local, key: notes, config: { glob: "inbox/*.md" }, transform: redact }
      folders:
        legal:
          sources:
            - { type: local, key: msa, config: { glob: "legal/*.pdf" },
                transform: { exec: ["python", "x.py"], timeout: 30s } }
output:
  format: markdown_manifest
  window: since_last_ingestion
`

func TestParse(t *testing.T) {
	pc, err := Parse([]byte(sample))
	if err != nil {
		t.Fatal(err)
	}
	if pc.Project != "client-a" {
		t.Errorf("Project = %q", pc.Project)
	}
	if pc.Output.Window != api.WindowSinceLastIngestion {
		t.Errorf("Window = %q", pc.Output.Window)
	}

	byKey := map[string]api.SourceConfig{}
	for _, s := range pc.Sources() {
		byKey[s.Key] = s
	}
	if len(byKey) != 6 {
		t.Fatalf("want 6 sources, got %d", len(byKey))
	}

	// root source lands at raw/ (empty Dest)
	if got := byKey["readme"].Dest; got != "" {
		t.Errorf("readme Dest = %q, want \"\"", got)
	}
	// nested dest accumulates down the tree
	if got := byKey["arch-guide"].Dest; got != "references" {
		t.Errorf("arch-guide Dest = %q, want references", got)
	}
	if got := byKey["msa"].Dest; got != "references/legal" {
		t.Errorf("msa Dest = %q, want references/legal", got)
	}
	// layout inheritance: legal inherits references' template
	if got := byKey["msa"].NameTemplate; got != "{title}.{ext}" {
		t.Errorf("msa NameTemplate = %q, want inherited {title}.{ext}", got)
	}
	// explicit folder layout wins
	if got := byKey["acme-calls"].NameTemplate; got != "{date:2006-01}/{source_id}.{ext}" {
		t.Errorf("acme-calls NameTemplate = %q", got)
	}
	// no layout anywhere → empty (PathResolver applies the default)
	if got := byKey["abc-board"].NameTemplate; got != "" {
		t.Errorf("abc-board NameTemplate = %q, want \"\" (default)", got)
	}
	// transform: built-in name (scalar)
	if tr := byKey["notes"].Transform; tr == nil || tr.Builtin != "redact" || tr.Exec != nil {
		t.Errorf("notes transform = %+v, want builtin redact", tr)
	}
	// transform: exec + timeout (map)
	if tr := byKey["msa"].Transform; tr == nil || len(tr.Exec) != 2 || tr.Timeout != 30*time.Second {
		t.Errorf("msa transform = %+v, want exec+30s", tr)
	}
	// RawConfig is kept undecoded and decodes to the connector's own fields
	var cfg struct {
		DocID string `yaml:"doc_id"`
	}
	rc := byKey["arch-guide"].RawConfig // local copy: Decode is a pointer method
	if err := rc.Decode(&cfg); err != nil || cfg.DocID != "1AbC" {
		t.Errorf("arch-guide RawConfig decode = %q (err %v)", cfg.DocID, err)
	}
}

func TestParseErrors(t *testing.T) {
	cases := map[string]string{
		"unknown key": `
project: p
raw:
  bogus_key: true
`,
		"source missing key": `
project: p
raw:
  sources:
    - { type: gdoc }
`,
		"bad transform timeout": `
project: p
raw:
  sources:
    - { type: local, key: x, config: {}, transform: { exec: ["a"], timeout: "notaduration" } }
`,
		"missing project": `
raw:
  sources: []
`,
	}
	for name, yml := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse([]byte(yml)); err == nil {
				t.Errorf("want error, got nil")
			}
		})
	}
}
