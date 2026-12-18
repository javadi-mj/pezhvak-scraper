package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"pezhvak-scraper/internal/model"
)

const (
	configFileName   = "config.json"
	projectsFileName = "projects.json"
)

// Store handles thread-safe portable JSON persistence stored strictly next to the executable.
type Store struct {
	mu           sync.Mutex
	baseDir      string
	configPath   string
	projectsPath string
}

// NewPortable initializes a Store rooted strictly in the directory containing the running executable.
func NewPortable() (*Store, error) {
	exePath, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("resolve executable path: %w", err)
	}
	if resolved, evalErr := filepath.EvalSymlinks(exePath); evalErr == nil && resolved != "" {
		exePath = resolved
	}
	return NewAtDir(filepath.Dir(exePath))
}

// NewAtDir initializes a Store in a specific base directory.
func NewAtDir(baseDir string) (*Store, error) {
	absDir, err := filepath.Abs(strings.TrimSpace(baseDir))
	if err != nil {
		return nil, fmt.Errorf("resolve store directory: %w", err)
	}
	if err := os.MkdirAll(absDir, 0o755); err != nil {
		return nil, fmt.Errorf("ensure store directory %q: %w", absDir, err)
	}
	return &Store{
		baseDir:      absDir,
		configPath:   filepath.Join(absDir, configFileName),
		projectsPath: filepath.Join(absDir, projectsFileName),
	}, nil
}

// BaseDir returns the portable directory containing config.json and projects.json.
func (s *Store) BaseDir() string {
	return s.baseDir
}

// DefaultConfig returns portable application defaults rooted beside the executable.
func (s *Store) DefaultConfig() model.AppConfig {
	return model.AppConfig{
		OutputRoot:     filepath.Join(s.baseDir, "projects"),
		DefaultOptions: model.DefaultBuildOptions(),
		Theme:          "dark",
		Language:       "fa",
		MaxConcurrency: 2,
	}
}

// LoadConfig loads config.json next to the executable, returning portable defaults if missing.
func (s *Store) LoadConfig() (model.AppConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	cfg := s.DefaultConfig()
	data, err := os.ReadFile(s.configPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return cfg, nil
		}
		return cfg, fmt.Errorf("read %s: %w", configFileName, err)
	}

	if len(bytes.TrimSpace(data)) == 0 {
		return cfg, nil
	}

	if err := json.Unmarshal(data, &cfg); err != nil {
		return s.DefaultConfig(), fmt.Errorf("parse %s: %w", configFileName, err)
	}

	if strings.TrimSpace(cfg.OutputRoot) == "" {
		cfg.OutputRoot = filepath.Join(s.baseDir, "projects")
	}
	if cfg.Theme == "" {
		cfg.Theme = "dark"
	}
	if cfg.Language == "" {
		cfg.Language = "fa"
	}
	if cfg.MaxConcurrency <= 0 {
		cfg.MaxConcurrency = 2
	}

	return cfg, nil
}

// SaveConfig atomically persists config.json next to the executable.
func (s *Store) SaveConfig(cfg model.AppConfig) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if strings.TrimSpace(cfg.OutputRoot) == "" {
		cfg.OutputRoot = filepath.Join(s.baseDir, "projects")
	}
	if cfg.MaxConcurrency <= 0 {
		cfg.MaxConcurrency = 2
	}
	return writeJSONAtomic(s.configPath, cfg)
}

// ListProjects returns all persisted project history records sorted newest-first.
func (s *Store) ListProjects() ([]model.ProjectRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	records, err := s.readProjectsLocked()
	if err != nil {
		return nil, err
	}

	sort.Slice(records, func(i, j int) bool {
		return records[i].CreatedAt.After(records[j].CreatedAt)
	})
	return records, nil
}

// GetProject retrieves a single project record by ID.
func (s *Store) GetProject(id string) (model.ProjectRecord, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	records, err := s.readProjectsLocked()
	if err != nil {
		return model.ProjectRecord{}, false, err
	}
	for _, r := range records {
		if r.ID == id {
			return r, true, nil
		}
	}
	return model.ProjectRecord{}, false, nil
}

// UpsertProject adds a new ProjectRecord or updates an existing one matching ID or OutputDir.
func (s *Store) UpsertProject(rec model.ProjectRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	records, err := s.readProjectsLocked()
	if err != nil {
		return err
	}

	normDir := strings.ToLower(filepath.Clean(rec.OutputDir))
	updated := false
	for i := range records {
		sameID := rec.ID != "" && records[i].ID == rec.ID
		sameDir := normDir != "" && strings.ToLower(filepath.Clean(records[i].OutputDir)) == normDir
		if sameID || sameDir {
			records[i] = rec
			updated = true
			break
		}
	}
	if !updated {
		records = append(records, rec)
	}

	sort.Slice(records, func(i, j int) bool {
		return records[i].CreatedAt.After(records[j].CreatedAt)
	})
	return writeJSONAtomic(s.projectsPath, records)
}

// DeleteProject removes a project record from projects.json by ID.
func (s *Store) DeleteProject(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	records, err := s.readProjectsLocked()
	if err != nil {
		return err
	}

	filtered := make([]model.ProjectRecord, 0, len(records))
	for _, r := range records {
		if r.ID != id {
			filtered = append(filtered, r)
		}
	}
	return writeJSONAtomic(s.projectsPath, filtered)
}

func (s *Store) readProjectsLocked() ([]model.ProjectRecord, error) {
	data, err := os.ReadFile(s.projectsPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []model.ProjectRecord{}, nil
		}
		return nil, fmt.Errorf("read %s: %w", projectsFileName, err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return []model.ProjectRecord{}, nil
	}

	var records []model.ProjectRecord
	if err := json.Unmarshal(data, &records); err != nil {
		return nil, fmt.Errorf("parse %s: %w", projectsFileName, err)
	}
	if records == nil {
		records = []model.ProjectRecord{}
	}
	return records, nil
}

func writeJSONAtomic(targetPath string, payload any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(payload); err != nil {
		return fmt.Errorf("marshal JSON for %s: %w", filepath.Base(targetPath), err)
	}

	tmpPath := targetPath + ".tmp"
	if err := os.WriteFile(tmpPath, buf.Bytes(), 0o644); err != nil {
		return fmt.Errorf("write temp file %s: %w", filepath.Base(tmpPath), err)
	}

	if err := os.Rename(tmpPath, targetPath); err != nil {
		_ = os.Remove(targetPath)
		if retryErr := os.Rename(tmpPath, targetPath); retryErr != nil {
			_ = os.Remove(tmpPath)
			return fmt.Errorf("commit %s: %w", filepath.Base(targetPath), retryErr)
		}
	}
	return nil
}