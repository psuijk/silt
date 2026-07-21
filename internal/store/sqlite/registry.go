package sqlite

import (
	"database/sql"
	"errors"
	"fmt"

	"github.com/psuijk/silt/internal/api"
	"gopkg.in/yaml.v3"
)

// RegisterProject adds a vault to the registry (silt init). Errors if the id is
// already registered.
func (s *Store) RegisterProject(v api.Vault) error {
	if v.ID == "" || v.Location == "" {
		return fmt.Errorf("store: RegisterProject: id and location are required")
	}
	if _, err := s.db.Exec(
		`INSERT INTO project (id, location, config_json) VALUES (?, ?, '')`, v.ID, v.Location,
	); err != nil {
		return fmt.Errorf("store: RegisterProject %q: %w", v.ID, err)
	}
	return nil
}

// ListProjects returns all registered vaults, ordered by id (silt list).
func (s *Store) ListProjects() ([]api.Vault, error) {
	rows, err := s.db.Query(`SELECT id, location FROM project ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("store: ListProjects: %w", err)
	}
	defer rows.Close()

	var out []api.Vault
	for rows.Next() {
		var v api.Vault
		if err := rows.Scan(&v.ID, &v.Location); err != nil {
			return nil, fmt.Errorf("store: ListProjects scan: %w", err)
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// LoadConfig returns a project's config. A freshly-registered vault with no config
// yet returns an empty ProjectConfig carrying the project id.
func (s *Store) LoadConfig(project string) (api.ProjectConfig, error) {
	var cj string
	err := s.db.QueryRow(`SELECT config_json FROM project WHERE id=?`, project).Scan(&cj)
	if errors.Is(err, sql.ErrNoRows) {
		return api.ProjectConfig{}, fmt.Errorf("store: LoadConfig: project %q not registered", project)
	}
	if err != nil {
		return api.ProjectConfig{}, fmt.Errorf("store: LoadConfig %q: %w", project, err)
	}
	if cj == "" {
		return api.ProjectConfig{Project: project}, nil
	}
	var pc api.ProjectConfig
	if err := yaml.Unmarshal([]byte(cj), &pc); err != nil {
		return api.ProjectConfig{}, fmt.Errorf("store: LoadConfig %q: decode: %w", project, err)
	}
	return pc, nil
}

// SaveConfig persists a project's config (UI config-write, 0013). Errors if the
// project is not registered. Config is serialized as YAML (round-trips yaml.Node);
// project.yml import/export is a separate concern (internal/config).
func (s *Store) SaveConfig(project string, cfg api.ProjectConfig) error {
	data, err := yaml.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("store: SaveConfig %q: encode: %w", project, err)
	}
	res, err := s.db.Exec(`UPDATE project SET config_json=? WHERE id=?`, string(data), project)
	if err != nil {
		return fmt.Errorf("store: SaveConfig %q: %w", project, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("store: SaveConfig: project %q not registered", project)
	}
	return nil
}
