package stack

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aterreno/offl1ne/internal/config"
)

func TestGenerateProfilesAndPreserveEnv(t *testing.T) {
	vaultRoot := t.TempDir()
	cfg, err := config.InitVault(vaultRoot, false)
	if err != nil {
		t.Fatal(err)
	}

	// Generate full stack
	if err := Generate(cfg, "full", false); err != nil {
		t.Fatalf("Generate full failed: %v", err)
	}

	composePath := filepath.Join(cfg.StackDir(), "docker-compose.yml")
	envPath := filepath.Join(cfg.StackDir(), ".env")
	portalPath := filepath.Join(cfg.StackDir(), "portal", "index.html")

	compose, err := os.ReadFile(composePath)
	if err != nil {
		t.Fatal(err)
	}
	s := string(compose)
	for _, want := range []string{"immich-server:", "immich-machine-learning:", "nextcloud:", "collabora:", "/mnt/offl1ne/photos:ro", "/mnt/offl1ne/drive"} {
		if !strings.Contains(s, want) {
			t.Errorf("expected docker-compose.yml to contain %q", want)
		}
	}

	env1, err := os.ReadFile(envPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(env1), "IMMICH_DB_PASSWORD=") {
		t.Errorf("expected generated secrets in .env")
	}

	if _, err := os.Stat(portalPath); err != nil {
		t.Fatalf("expected portal/index.html: %v", err)
	}

	// Regenerating with profile=photos without forceEnv must preserve existing .env secrets
	if err := Generate(cfg, "photos", false); err != nil {
		t.Fatalf("Generate photos failed: %v", err)
	}
	env2, _ := os.ReadFile(envPath)
	if string(env1) != string(env2) {
		t.Errorf("expected .env secrets to be preserved when forceEnv=false")
	}
	composePhotos, _ := os.ReadFile(composePath)
	if strings.Contains(string(composePhotos), "nextcloud:") {
		t.Errorf("expected photos profile to omit nextcloud")
	}
}
