package stack

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"text/template"

	"github.com/aterreno/offl1ne/internal/config"
)

type TemplateData struct {
	Profile                string
	Timezone               string
	PortalPort             int
	ImmichPort             int
	NextcloudPort          int
	CollaboraPort          int
	HasImmich              bool
	HasNextcloud           bool
	ImmichDBPassword       string
	NextcloudDBPassword    string
	NextcloudAdminPassword string
	CollaboraAdminPassword string
}

// Generate writes docker-compose.yml, .env (if missing or force=true), and the local Portal HTML inside <vault>/stack.
func Generate(cfg *config.Config, profile string, forceEnv bool) error {
	if profile == "" {
		profile = cfg.Stack.Profile
	}
	if profile == "" {
		profile = "full"
	}
	switch profile {
	case "full", "photos", "drive":
	default:
		return fmt.Errorf("invalid stack profile %q (expected: full, photos, or drive)", profile)
	}

	stackDir := cfg.StackDir()
	portalDir := filepath.Join(stackDir, "portal")
	for _, d := range []string{
		stackDir,
		portalDir,
		filepath.Join(stackDir, "volumes", "immich-library"),
		filepath.Join(stackDir, "volumes", "immich-postgres"),
		filepath.Join(stackDir, "volumes", "nextcloud-html"),
		filepath.Join(stackDir, "volumes", "nextcloud-postgres"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return fmt.Errorf("create stack directory %s: %w", d, err)
		}
	}

	data := TemplateData{
		Profile:                profile,
		Timezone:               cfg.Stack.Timezone,
		PortalPort:             cfg.Stack.PortalPort,
		ImmichPort:             cfg.Stack.ImmichPort,
		NextcloudPort:          cfg.Stack.NextcloudPort,
		CollaboraPort:          cfg.Stack.CollaboraPort,
		HasImmich:              profile == "full" || profile == "photos",
		HasNextcloud:           profile == "full" || profile == "drive",
		ImmichDBPassword:       randomSecret(16),
		NextcloudDBPassword:    randomSecret(16),
		NextcloudAdminPassword: randomSecret(12),
		CollaboraAdminPassword: randomSecret(12),
	}

	// Render docker-compose.yml
	var composeSrc strings.Builder
	composeSrc.WriteString(ComposeHeader)
	if data.HasImmich {
		composeSrc.WriteString(ComposeImmich)
	}
	if data.HasNextcloud {
		composeSrc.WriteString(ComposeNextcloud)
	}
	if data.HasImmich || data.HasNextcloud {
		composeSrc.WriteString(ComposeVolumesImmich)
	}

	composeBytes, err := render(composeSrc.String(), data)
	if err != nil {
		return fmt.Errorf("render docker-compose.yml: %w", err)
	}
	if err := os.WriteFile(filepath.Join(stackDir, "docker-compose.yml"), composeBytes, 0o644); err != nil {
		return err
	}

	// Render .env (preserve existing secrets unless forceEnv is true)
	envPath := filepath.Join(stackDir, ".env")
	if forceEnv || !fileExists(envPath) {
		envBytes, err := render(EnvTemplate, data)
		if err != nil {
			return fmt.Errorf("render .env: %w", err)
		}
		if err := os.WriteFile(envPath, envBytes, 0o600); err != nil {
			return err
		}
	}

	// Render Portal index.html
	portalBytes, err := render(PortalHTML, data)
	if err != nil {
		return fmt.Errorf("render portal/index.html: %w", err)
	}
	if err := os.WriteFile(filepath.Join(portalDir, "index.html"), portalBytes, 0o644); err != nil {
		return err
	}

	cfg.Stack.Profile = profile
	return cfg.Save()
}

// RunCompose executes `docker compose <args...>` inside <vault>/stack.
func RunCompose(cfg *config.Config, args ...string) error {
	dockerBin, err := exec.LookPath("docker")
	if err != nil {
		return fmt.Errorf("docker is not installed (install Docker Desktop, OrbStack, or Docker Engine on Linux/NAS)")
	}
	composeFile := filepath.Join(cfg.StackDir(), "docker-compose.yml")
	if !fileExists(composeFile) {
		return fmt.Errorf("stack not generated yet at %s (run 'offl1ne stack init' first)", composeFile)
	}

	cmdArgs := append([]string{"compose"}, args...)
	cmd := exec.Command(dockerBin, cmdArgs...)
	cmd.Dir = cfg.StackDir()
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// StatusOutput returns `docker compose ps` output or a friendly message if not running.
func StatusOutput(cfg *config.Config) (string, error) {
	composeFile := filepath.Join(cfg.StackDir(), "docker-compose.yml")
	if !fileExists(composeFile) {
		return "not initialized (run 'offl1ne stack init')", nil
	}
	dockerBin, err := exec.LookPath("docker")
	if err != nil {
		return "docker not installed", nil
	}
	cmd := exec.Command(dockerBin, "compose", "ps")
	cmd.Dir = cfg.StackDir()
	out, err := cmd.CombinedOutput()
	if err != nil {
		return strings.TrimSpace(string(out)), err
	}
	return strings.TrimSpace(string(out)), nil
}

func render(tpl string, data any) ([]byte, error) {
	t, err := template.New("tpl").Parse(tpl)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := t.Execute(&buf, data); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func randomSecret(numBytes int) string {
	b := make([]byte, numBytes)
	if _, err := rand.Read(b); err != nil {
		return "change-me-immediately"
	}
	return hex.EncodeToString(b)
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
