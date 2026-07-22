package sqlite

import (
	"path/filepath"
	"testing"

	"github.com/psuijk/silt/internal/api"
	"github.com/psuijk/silt/internal/config"
)

func openTemp(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestRegisterAndList(t *testing.T) {
	s := openTemp(t)
	if err := s.RegisterProject(api.Project{ID: "b", VaultPath: "/b"}); err != nil {
		t.Fatal(err)
	}
	if err := s.RegisterProject(api.Project{ID: "a", VaultPath: "/a"}); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListProjects()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != "a" || got[1].ID != "b" {
		t.Fatalf("ListProjects = %+v, want a,b sorted", got)
	}
	if got[0].VaultPath != "/a" {
		t.Errorf("location not round-tripped: %+v", got[0])
	}
}

func TestProjectGetter(t *testing.T) {
	s := openTemp(t)
	if err := s.RegisterProject(api.Project{ID: "p", VaultPath: "/vaults/p"}); err != nil {
		t.Fatal(err)
	}
	p, err := s.Project("p")
	if err != nil {
		t.Fatal(err)
	}
	if p.ID != "p" || p.VaultPath != "/vaults/p" {
		t.Errorf("Project = %+v, want {p /vaults/p}", p)
	}
	// unregistered → error
	if _, err := s.Project("nope"); err == nil {
		t.Error("want error for an unregistered id")
	}
}

func TestRegisterDuplicate(t *testing.T) {
	s := openTemp(t)
	if err := s.RegisterProject(api.Project{ID: "p", VaultPath: "/p"}); err != nil {
		t.Fatal(err)
	}
	if err := s.RegisterProject(api.Project{ID: "p", VaultPath: "/p2"}); err == nil {
		t.Error("want error registering a duplicate id")
	}
}

func TestLoadConfigEmptyAndMissing(t *testing.T) {
	s := openTemp(t)
	if err := s.RegisterProject(api.Project{ID: "p", VaultPath: "/p"}); err != nil {
		t.Fatal(err)
	}
	// freshly registered → empty config carrying the project id
	pc, err := s.LoadConfig("p")
	if err != nil {
		t.Fatal(err)
	}
	if pc.ID != "p" || len(pc.Sources()) != 0 {
		t.Errorf("empty LoadConfig = %+v", pc)
	}
	// unregistered → error
	if _, err := s.LoadConfig("nope"); err == nil {
		t.Error("want error loading an unregistered project")
	}
}

func TestSaveConfigUnregistered(t *testing.T) {
	s := openTemp(t)
	if err := s.SaveConfig("nope", api.ProjectConfig{ID: "nope"}); err == nil {
		t.Error("want error saving config for an unregistered project")
	}
}

// Save a real parsed config, load it back, and confirm resolved fields — including
// the RawConfig yaml.Node — survive the YAML round-trip through the DB.
func TestConfigRoundTrip(t *testing.T) {
	s := openTemp(t)
	if err := s.RegisterProject(api.Project{ID: "p1", VaultPath: "/vaults/p1"}); err != nil {
		t.Fatal(err)
	}
	pc, err := config.Parse([]byte(`
project: p1
raw:
  folders:
    references:
      layout: "{title}.{ext}"
      sources:
        - { type: gdoc, key: arch, config: { doc_id: ABC } }
`))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SaveConfig("p1", pc); err != nil {
		t.Fatal(err)
	}
	got, err := s.LoadConfig("p1")
	if err != nil {
		t.Fatal(err)
	}

	srcs := got.Sources()
	if len(srcs) != 1 || srcs[0].Key != "arch" || srcs[0].Dest != "references" || srcs[0].NameTemplate != "{title}.{ext}" {
		t.Fatalf("round-trip lost resolved fields: %+v", srcs)
	}
	var cfg struct {
		DocID string `yaml:"doc_id"`
	}
	rc := srcs[0].RawConfig
	if err := rc.Decode(&cfg); err != nil || cfg.DocID != "ABC" {
		t.Errorf("RawConfig round-trip = %q (err %v)", cfg.DocID, err)
	}
}
