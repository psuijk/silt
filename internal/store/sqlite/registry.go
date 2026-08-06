package sqlite

import (
	"database/sql"
	"errors"
	"fmt"

	"github.com/psuijk/silt/internal/api"
	"gopkg.in/yaml.v3"
)

// RegisterProject adds a project to the registry (silt init). Errors if the id is
// already registered. The `location` column holds the project's vault path.
func (s *Store) RegisterProject(p api.Project) error {
	if p.ID == "" || p.VaultPath == "" {
		return fmt.Errorf("store: RegisterProject: id and vault path are required")
	}
	if _, err := s.db.Exec(
		`INSERT INTO project (id, location, config_json) VALUES (?, ?, '')`, p.ID, p.VaultPath,
	); err != nil {
		return fmt.Errorf("store: RegisterProject %q: %w", p.ID, err)
	}
	return nil
}

// ListProjects returns all registered projects, ordered by id (silt list).
func (s *Store) ListProjects() ([]api.Project, error) {
	rows, err := s.db.Query(`SELECT id, location FROM project ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("store: ListProjects: %w", err)
	}
	defer rows.Close()

	var out []api.Project
	for rows.Next() {
		var p api.Project
		if err := rows.Scan(&p.ID, &p.VaultPath); err != nil {
			return nil, fmt.Errorf("store: ListProjects scan: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// Project returns one registry entry by id — its stable id and vault path. Errors
// if the id is not registered. Used to resolve a run's raw/ root (the vault path).
func (s *Store) Project(id string) (api.Project, error) {
	var p api.Project
	err := s.db.QueryRow(`SELECT id, location FROM project WHERE id=?`, id).Scan(&p.ID, &p.VaultPath)
	if errors.Is(err, sql.ErrNoRows) {
		return api.Project{}, fmt.Errorf("store: Project: %q not registered", id)
	}
	if err != nil {
		return api.Project{}, fmt.Errorf("store: Project %q: %w", id, err)
	}
	return p, nil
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
		return api.ProjectConfig{ID: project}, nil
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

// DeleteProject removes a project and all its data — config/registry row, index, cursors,
// run history, watermark (source_cache cascades from raw_artifact). silt just forgets the
// project; the vault's raw/ files on disk are left untouched.
func (s *Store) DeleteProject(id string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("store: DeleteProject %q: %w", id, err)
	}
	defer tx.Rollback()
	for _, t := range []string{"raw_artifact", "cursor", "ingest_watermark", "run"} {
		if _, err := tx.Exec("DELETE FROM "+t+" WHERE project=?", id); err != nil {
			return fmt.Errorf("store: DeleteProject %q (%s): %w", id, t, err)
		}
	}
	if _, err := tx.Exec("DELETE FROM project WHERE id=?", id); err != nil {
		return fmt.Errorf("store: DeleteProject %q: %w", id, err)
	}
	return tx.Commit()
}

// DeleteSourceData removes a source's indexed artifacts + cursor (identity = source_key
// within a project). The config entry is removed separately (SaveConfig); raw/ files on
// disk are left in place.
func (s *Store) DeleteSourceData(project, sourceKey string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("store: DeleteSourceData: %w", err)
	}
	defer tx.Rollback()
	for _, t := range []string{"raw_artifact", "cursor"} {
		if _, err := tx.Exec("DELETE FROM "+t+" WHERE project=? AND source_key=?", project, sourceKey); err != nil {
			return fmt.Errorf("store: DeleteSourceData %s: %w", t, err)
		}
	}
	return tx.Commit()
}
