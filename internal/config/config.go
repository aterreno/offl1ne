package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

const (
	ConfigFileName = "offl1ne.json"
	EnvVaultPath   = "OFFL1NE_VAULT"
)

// Config holds the portable configuration for an offl1ne vault.
// All data paths are derived relative to VaultRoot so the entire vault directory
// can be moved verbatim from a Mac/external drive onto a NAS later.
type Config struct {
	Version        string       `json:"version"`
	CreatedAt      time.Time    `json:"created_at"`
	VaultRoot      string       `json:"-"` // Runtime resolved absolute path, not hardcoded in file for NAS portability
	Drive          DriveConfig  `json:"drive"`
	Photos         PhotosConfig `json:"photos"`
	Stack          StackConfig  `json:"stack"`
}

type DriveConfig struct {
	RemoteName    string `json:"remote_name"`
	ExportFormats string `json:"export_formats"`
	Transfers     int    `json:"transfers"`
	Checkers      int    `json:"checkers"`
}

type PhotosConfig struct {
	OrganizeByDate bool `json:"organize_by_date"`
	WriteEXIF      bool `json:"write_exif"`
	KeepSidecars   bool `json:"keep_sidecars"`
}

type StackConfig struct {
	Profile       string `json:"profile"` // full, photos, drive
	Timezone      string `json:"timezone"`
	PortalPort    int    `json:"portal_port"`
	ImmichPort    int    `json:"immich_port"`
	NextcloudPort int    `json:"nextcloud_port"`
	CollaboraPort int    `json:"collabora_port"`
}

// DefaultConfig returns sensible defaults for a new vault.
func DefaultConfig(vaultRoot string) *Config {
	tz := os.Getenv("TZ")
	if tz == "" {
		tz = "UTC"
	}
	return &Config{
		Version:   "1",
		CreatedAt: time.Now().UTC(),
		VaultRoot: vaultRoot,
		Drive: DriveConfig{
			RemoteName:    "gdrive",
			ExportFormats: "docx,xlsx,pptx,svg",
			Transfers:     4,
			Checkers:      8,
		},
		Photos: PhotosConfig{
			OrganizeByDate: true,
			WriteEXIF:      true,
			KeepSidecars:   false,
		},
		Stack: StackConfig{
			Profile:       "full",
			Timezone:      tz,
			PortalPort:    8000,
			ImmichPort:    2283,
			NextcloudPort: 8080,
			CollaboraPort: 9980,
		},
	}
}

// ResolveVaultPath determines the vault root from explicit flag, OFFL1NE_VAULT env,
// ./offl1ne.json (if present), or ~/offl1ne-vault (default for zero-flag simplicity).
func ResolveVaultPath(explicit string) (string, error) {
	p := explicit
	if p == "" {
		p = os.Getenv(EnvVaultPath)
	}
	if p == "" {
		if _, err := os.Stat(ConfigFileName); err == nil {
			p = "."
		} else if home, err := os.UserHomeDir(); err == nil && home != "" {
			p = filepath.Join(home, "offl1ne-vault")
		} else {
			p = "vault"
		}
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", fmt.Errorf("resolve vault path: %w", err)
	}
	return abs, nil
}

// InitVault creates the portable vault directory tree and writes offl1ne.json if missing.
func InitVault(vaultRoot string, force bool) (*Config, error) {
	absRoot, err := filepath.Abs(vaultRoot)
	if err != nil {
		return nil, err
	}

	dirs := []string{
		absRoot,
		filepath.Join(absRoot, "staging", "takeout"),
		filepath.Join(absRoot, "data", "drive"),
		filepath.Join(absRoot, "data", "photos"),
		filepath.Join(absRoot, "data", "mail"),
		filepath.Join(absRoot, "data", "contacts"),
		filepath.Join(absRoot, "data", "calendar"),
		filepath.Join(absRoot, "data", "other"),
		filepath.Join(absRoot, "state", "logs"),
		filepath.Join(absRoot, "stack"),
	}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return nil, fmt.Errorf("create directory %s: %w", d, err)
		}
	}

	cfgPath := filepath.Join(absRoot, ConfigFileName)
	if !force {
		if _, err := os.Stat(cfgPath); err == nil {
			return Load(absRoot)
		}
	}

	cfg := DefaultConfig(absRoot)
	if err := cfg.Save(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// Load reads offl1ne.json from vaultRoot.
func Load(vaultRoot string) (*Config, error) {
	absRoot, err := filepath.Abs(vaultRoot)
	if err != nil {
		return nil, err
	}
	cfgPath := filepath.Join(absRoot, ConfigFileName)
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("vault not initialized at %s (run 'offl1ne init --vault %s' first)", absRoot, absRoot)
		}
		return nil, fmt.Errorf("read config: %w", err)
	}
	cfg := DefaultConfig(absRoot)
	if err := json.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", cfgPath, err)
	}
	cfg.VaultRoot = absRoot
	return cfg, nil
}

// Save writes offl1ne.json to disk atomically.
func (c *Config) Save() error {
	cfgPath := filepath.Join(c.VaultRoot, ConfigFileName)
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp := cfgPath + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, cfgPath)
}

func (c *Config) StagingTakeoutDir() string { return filepath.Join(c.VaultRoot, "staging", "takeout") }
func (c *Config) DriveDir() string          { return filepath.Join(c.VaultRoot, "data", "drive") }
func (c *Config) PhotosDir() string         { return filepath.Join(c.VaultRoot, "data", "photos") }
func (c *Config) MailDir() string           { return filepath.Join(c.VaultRoot, "data", "mail") }
func (c *Config) ContactsDir() string       { return filepath.Join(c.VaultRoot, "data", "contacts") }
func (c *Config) CalendarDir() string       { return filepath.Join(c.VaultRoot, "data", "calendar") }
func (c *Config) OtherDir() string          { return filepath.Join(c.VaultRoot, "data", "other") }
func (c *Config) StateDir() string          { return filepath.Join(c.VaultRoot, "state") }
func (c *Config) LogsDir() string           { return filepath.Join(c.VaultRoot, "state", "logs") }
func (c *Config) ManifestPath() string      { return filepath.Join(c.VaultRoot, "state", "manifest.json") }
func (c *Config) StackDir() string          { return filepath.Join(c.VaultRoot, "stack") }
