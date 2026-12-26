package stack

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/aterreno/offl1ne/internal/config"
)

const DefaultImmichAdminEmail = "admin@offl1ne.local"

type Credentials struct {
	NextcloudUser     string
	NextcloudPassword string
	ImmichEmail       string
	ImmichPassword    string
	CollaboraUser     string
	CollaboraPassword string
}

// ReadCredentials parses the auto-generated user/password pairs from <vault>/stack/.env.
func ReadCredentials(cfg *config.Config) Credentials {
	creds := Credentials{
		NextcloudUser: "admin",
		ImmichEmail:   DefaultImmichAdminEmail,
		CollaboraUser: "admin",
	}
	f, err := os.Open(filepath.Join(cfg.StackDir(), ".env"))
	if err != nil {
		return creds
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch strings.TrimSpace(k) {
		case "NEXTCLOUD_ADMIN_USER":
			creds.NextcloudUser = strings.TrimSpace(v)
		case "NEXTCLOUD_ADMIN_PASSWORD":
			creds.NextcloudPassword = strings.TrimSpace(v)
		case "COLLABORA_ADMIN_USER":
			creds.CollaboraUser = strings.TrimSpace(v)
		case "COLLABORA_ADMIN_PASSWORD":
			creds.CollaboraPassword = strings.TrimSpace(v)
		}
	}
	// Unified password across Nextcloud & Immich for simplicity
	creds.ImmichPassword = creds.NextcloudPassword
	return creds
}

// EnsureDockerRunning verifies Docker is reachable; on macOS, automatically launches Docker Desktop
// (or OrbStack) and waits up to 90 seconds for the daemon to become ready.
func EnsureDockerRunning(out io.Writer) error {
	dockerBin, err := exec.LookPath("docker")
	if err != nil {
		return fmt.Errorf("Docker is not installed. Install Docker Desktop (https://docker.com) or OrbStack first")
	}
	if exec.Command(dockerBin, "info").Run() == nil {
		return nil
	}

	if runtime.GOOS == "darwin" {
		app := "Docker"
		if _, err := os.Stat("/Applications/OrbStack.app"); err == nil {
			if _, derr := os.Stat("/Applications/Docker.app"); derr != nil {
				app = "OrbStack"
			}
		}
		fmt.Fprintf(out, "Starting %s...\n", app)
		_ = exec.Command("open", "-a", app).Run()
		for i := 0; i < 45; i++ {
			time.Sleep(2 * time.Second)
			if exec.Command(dockerBin, "info").Run() == nil {
				fmt.Fprintln(out, "Docker is ready.")
				return nil
			}
		}
	}
	return fmt.Errorf("Docker daemon is not running — please open Docker Desktop and try again")
}

// ProvisionNextcloud waits until Nextcloud finishes initial setup and automatically wires:
//   - External storage mounting /mnt/offl1ne/drive as "Google Drive"
//   - Nextcloud Office (richdocuments) pointed at http://collabora:9980
//   - Contacts & Calendar apps
// Safe to run multiple times (idempotent).
func ProvisionNextcloud(cfg *config.Config, out io.Writer) error {
	if cfg.Stack.Profile == "photos" {
		return nil
	}
	dockerBin, err := exec.LookPath("docker")
	if err != nil {
		return err
	}

	fmt.Fprintln(out, "Waiting for Nextcloud to finish booting (first boot can take ~30-60s)...")
	ready := false
	for i := 0; i < 60; i++ {
		cmd := exec.Command(dockerBin, "exec", "-u", "www-data", "offl1ne_nextcloud", "php", "occ", "status")
		b, err := cmd.CombinedOutput()
		if err == nil && strings.Contains(string(b), "installed: true") {
			ready = true
			break
		}
		time.Sleep(3 * time.Second)
	}
	if !ready {
		return fmt.Errorf("Nextcloud is still initializing; run 'offl1ne stack setup-apps' in a minute")
	}

	occ := func(args ...string) (string, error) {
		full := append([]string{"exec", "-u", "www-data", "offl1ne_nextcloud", "php", "occ"}, args...)
		b, err := exec.Command(dockerBin, full...).CombinedOutput()
		return strings.TrimSpace(string(b)), err
	}

	// 1. Enable local external storage & mount /mnt/offl1ne/drive as "Google Drive"
	fmt.Fprintln(out, "  -> Mounting your offline Google Drive folder inside Nextcloud...")
	_, _ = occ("app:enable", "files_external")
	_, _ = occ("config:system:set", "filesystem_check_changes", "--type=integer", "--value=1")
	mountsOut, _ := occ("files_external:list")
	if !strings.Contains(mountsOut, "/mnt/offl1ne/drive") {
		if _, err := occ(
			"files_external:create",
			"Google Drive",
			"local",
			"null::null",
			"-c", "datadir=/mnt/offl1ne/drive",
		); err != nil {
			fmt.Fprintf(out, "     (note: could not auto-mount /mnt/offl1ne/drive: %v)\n", err)
		}
	}
	_, _ = occ("files:scan", "--path=/admin/files/Google Drive")

	// 2. Install & wire Collabora Office if the Collabora container is running
	if exec.Command(dockerBin, "inspect", "-f", "{{.State.Running}}", "offl1ne_collabora").Run() == nil {
		fmt.Fprintln(out, "  -> Wiring Collabora Online (Docs/Sheets/Slides editor)...")
		cClient := &http.Client{Timeout: 3 * time.Second}
		discURL := fmt.Sprintf("http://localhost:%d/hosting/discovery", cfg.Stack.CollaboraPort)
		for i := 0; i < 30; i++ {
			if r, err := cClient.Get(discURL); err == nil {
				_ = r.Body.Close()
				if r.StatusCode == http.StatusOK {
					break
				}
			}
			time.Sleep(2 * time.Second)
		}
		_, _ = occ("config:system:set", "allow_local_remote_servers", "--type=boolean", "--value=true")
		_, _ = occ("config:system:set", "trusted_domains", "4", "--value=nextcloud")
		_, _ = occ("app:install", "richdocuments")
		_, _ = occ("app:enable", "richdocuments")
		_, _ = occ("config:app:set", "richdocuments", "wopi_url", "--value=http://collabora:9980")
		_, _ = occ("config:app:set", "richdocuments", "wopi_allowlist", "--value=0.0.0.0/0,::/0")
		_, _ = occ("config:app:set", "richdocuments", "disable_certificate_verification", "--value=yes")
		_, _ = occ("richdocuments:activate-config")
		// Set public_wopi_url & wopi_callback_url AFTER activate-config so browser uses localhost:9980
		// and Collabora fetches/saves files over the internal Docker network (http://nextcloud).
		_, _ = occ("config:app:set", "richdocuments", "public_wopi_url", "--value="+fmt.Sprintf("http://localhost:%d", cfg.Stack.CollaboraPort))
		_, _ = occ("config:app:set", "richdocuments", "wopi_callback_url", "--value=http://nextcloud")
	}

	// 3. Install Contacts & Calendar apps
	fmt.Fprintln(out, "  -> Enabling Contacts & Calendar apps...")
	_, _ = occ("app:install", "contacts")
	_, _ = occ("app:enable", "contacts")
	_, _ = occ("app:install", "calendar")
	_, _ = occ("app:enable", "calendar")

	fmt.Fprintln(out, "Nextcloud is ready and wired!")
	return nil
}

// ProvisionImmich waits for Immich API readiness, creates the local admin account with the unified
// password (skipping the registration wizard!), and registers /mnt/offl1ne/photos as an External Library.
// Idempotent: safe to run on every `offl1ne start`.
func ProvisionImmich(cfg *config.Config, out io.Writer) error {
	if cfg.Stack.Profile == "drive" {
		return nil
	}
	baseURL := fmt.Sprintf("http://localhost:%d/api", cfg.Stack.ImmichPort)
	client := &http.Client{Timeout: 10 * time.Second}

	fmt.Fprintln(out, "Waiting for Immich to finish booting...")
	ready := false
	for i := 0; i < 45; i++ {
		resp, err := client.Get(baseURL + "/server/ping")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				ready = true
				break
			}
		}
		time.Sleep(2 * time.Second)
	}
	if !ready {
		return fmt.Errorf("Immich API not reachable yet on port %d", cfg.Stack.ImmichPort)
	}

	creds := ReadCredentials(cfg)
	if creds.ImmichPassword == "" {
		return fmt.Errorf("missing generated password in stack/.env")
	}

	// 1. Auto-create local Immich admin account (skips browser registration screen)
	signupPayload, _ := json.Marshal(map[string]string{
		"email":    creds.ImmichEmail,
		"password": creds.ImmichPassword,
		"name":     "Admin",
	})
	resp, err := client.Post(baseURL+"/auth/admin-sign-up", "application/json", bytes.NewReader(signupPayload))
	if err == nil {
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		switch resp.StatusCode {
		case http.StatusCreated, http.StatusOK:
			fmt.Fprintf(out, "  -> Created local Immich admin account (%s)\n", creds.ImmichEmail)
		case http.StatusBadRequest:
			// Already registered (either previously by offl1ne or manually by the user)
		default:
			fmt.Fprintf(out, "  -> Immich signup note (HTTP %d): %s\n", resp.StatusCode, strings.TrimSpace(string(body)))
		}
	}

	// 2. Authenticate to get an access token + user ID
	loginPayload, _ := json.Marshal(map[string]string{
		"email":    creds.ImmichEmail,
		"password": creds.ImmichPassword,
	})
	loginResp, err := client.Post(baseURL+"/auth/login", "application/json", bytes.NewReader(loginPayload))
	if err != nil {
		return fmt.Errorf("Immich login: %w", err)
	}
	loginBody, _ := io.ReadAll(loginResp.Body)
	_ = loginResp.Body.Close()
	if loginResp.StatusCode != http.StatusCreated && loginResp.StatusCode != http.StatusOK {
		// User may have already manually created their own Immich account with a different email/password
		fmt.Fprintln(out, "  -> Immich already has a custom admin account (skipping automatic library mount).")
		return nil
	}

	var loginData struct {
		AccessToken string `json:"accessToken"`
		UserID      string `json:"userId"`
	}
	if err := json.Unmarshal(loginBody, &loginData); err != nil || loginData.AccessToken == "" {
		return fmt.Errorf("parse Immich login token")
	}

	// 3. Check existing External Libraries for /mnt/offl1ne/photos
	req, _ := http.NewRequest(http.MethodGet, baseURL+"/libraries", nil)
	req.Header.Set("Authorization", "Bearer "+loginData.AccessToken)
	libResp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("list Immich libraries: %w", err)
	}
	libBody, _ := io.ReadAll(libResp.Body)
	_ = libResp.Body.Close()

	var libs []struct {
		ID          string   `json:"id"`
		Name        string   `json:"name"`
		ImportPaths []string `json:"importPaths"`
	}
	_ = json.Unmarshal(libBody, &libs)

	var libraryID string
	for _, l := range libs {
		for _, p := range l.ImportPaths {
			if p == "/mnt/offl1ne/photos" {
				libraryID = l.ID
				break
			}
		}
	}

	if libraryID == "" {
		fmt.Fprintln(out, "  -> Mounting /mnt/offl1ne/photos as an Immich External Library (zero duplicate storage)...")
		createPayload, _ := json.Marshal(map[string]any{
			"name":        "Google Photos (offl1ne)",
			"ownerId":     loginData.UserID,
			"importPaths": []string{"/mnt/offl1ne/photos"},
		})
		creq, _ := http.NewRequest(http.MethodPost, baseURL+"/libraries", bytes.NewReader(createPayload))
		creq.Header.Set("Authorization", "Bearer "+loginData.AccessToken)
		creq.Header.Set("Content-Type", "application/json")
		cresp, err := client.Do(creq)
		if err != nil {
			return fmt.Errorf("create Immich library: %w", err)
		}
		cbody, _ := io.ReadAll(cresp.Body)
		_ = cresp.Body.Close()
		if cresp.StatusCode >= 300 {
			return fmt.Errorf("create Immich library HTTP %d: %s", cresp.StatusCode, strings.TrimSpace(string(cbody)))
		}
		var created struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(cbody, &created); err == nil {
			libraryID = created.ID
		}
	}

	if libraryID != "" {
		sreq, _ := http.NewRequest(http.MethodPost, baseURL+"/libraries/"+libraryID+"/scan", nil)
		sreq.Header.Set("Authorization", "Bearer "+loginData.AccessToken)
		if sresp, err := client.Do(sreq); err == nil {
			_ = sresp.Body.Close()
		}
	}

	fmt.Fprintln(out, "Immich is ready and wired!")
	return nil
}
