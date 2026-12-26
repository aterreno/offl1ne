package importer

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/aterreno/offl1ne/internal/config"
	"github.com/aterreno/offl1ne/internal/takeout"
)

type PhotosImportOptions struct {
	SourceDir   string
	ImmichURL   string
	APIKey      string
	UseImmichGo bool
	DryRun      bool
	Out         io.Writer
}

type ImportSummary struct {
	Uploaded   int
	Duplicates int
	Failed     int
}

// ImportPhotos imports cleaned photos from <vault>/data/photos into a running Immich instance.
// If UseImmichGo is true and immich-go is installed, delegates to immich-go.
// Otherwise uploads directly via Immich's REST API (/api/assets) in pure Go.
func ImportPhotos(cfg *config.Config, opts PhotosImportOptions) (*ImportSummary, error) {
	if opts.Out == nil {
		opts.Out = os.Stdout
	}
	if opts.SourceDir == "" {
		opts.SourceDir = cfg.PhotosDir()
	}
	if opts.ImmichURL == "" {
		opts.ImmichURL = fmt.Sprintf("http://localhost:%d", cfg.Stack.ImmichPort)
	}
	opts.ImmichURL = strings.TrimRight(opts.ImmichURL, "/")

	if opts.APIKey == "" {
		return nil, fmt.Errorf("missing --api-key (create one in Immich -> Account Settings -> API Keys)")
	}

	if opts.UseImmichGo {
		if bin, err := exec.LookPath("immich-go"); err == nil {
			args := []string{
				"upload", "from-folder",
				"--server=" + opts.ImmichURL,
				"--api-key=" + opts.APIKey,
			}
			if opts.DryRun {
				args = append(args, "--dry-run")
			}
			args = append(args, opts.SourceDir)
			fmt.Fprintf(opts.Out, "Delegating upload to immich-go...\n")
			cmd := exec.Command(bin, args...)
			cmd.Stdout = opts.Out
			cmd.Stderr = opts.Out
			return &ImportSummary{}, cmd.Run()
		}
	}

	var files []string
	err := filepath.WalkDir(opts.SourceDir, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return walkErr
		}
		if takeout.IsMediaFile(d.Name()) {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("scan photos dir: %w", err)
	}
	if len(files) == 0 {
		return &ImportSummary{}, fmt.Errorf("no media files found in %s", opts.SourceDir)
	}

	client := &http.Client{Timeout: 5 * time.Minute}
	summary := &ImportSummary{}

	for i, path := range files {
		rel, _ := filepath.Rel(opts.SourceDir, path)
		if opts.DryRun {
			fmt.Fprintf(opts.Out, "[DRY RUN %d/%d] would upload %s\n", i+1, len(files), rel)
			summary.Uploaded++
			continue
		}

		status, err := uploadAsset(client, opts.ImmichURL, opts.APIKey, path, rel)
		if err != nil {
			fmt.Fprintf(opts.Out, "[%d/%d] FAIL %s: %v\n", i+1, len(files), rel, err)
			summary.Failed++
			continue
		}
		if status == "duplicate" {
			summary.Duplicates++
		} else {
			summary.Uploaded++
		}
		if (i+1)%25 == 0 || i+1 == len(files) {
			fmt.Fprintf(opts.Out, "Progress: %d/%d (uploaded: %d, duplicates: %d, failed: %d)\n",
				i+1, len(files), summary.Uploaded, summary.Duplicates, summary.Failed)
		}
	}

	return summary, nil
}

func uploadAsset(client *http.Client, baseURL, apiKey, filePath, relPath string) (string, error) {
	info, err := os.Stat(filePath)
	if err != nil {
		return "", err
	}
	f, err := os.Open(filePath)
	if err != nil {
		return "", err
	}
	defer f.Close()

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)

	deviceAssetID := fmt.Sprintf("offl1ne-%s-%d", filepath.ToSlash(relPath), info.Size())
	ts := info.ModTime().UTC().Format(time.RFC3339)

	_ = mw.WriteField("deviceAssetId", deviceAssetID)
	_ = mw.WriteField("deviceId", "offl1ne-cli")
	_ = mw.WriteField("fileCreatedAt", ts)
	_ = mw.WriteField("fileModifiedAt", ts)

	part, err := mw.CreateFormFile("assetData", filepath.Base(filePath))
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(part, f); err != nil {
		return "", err
	}
	if err := mw.Close(); err != nil {
		return "", err
	}

	req, err := http.NewRequest(http.MethodPost, baseURL+"/api/assets", &body)
	if err != nil {
		return "", err
	}
	req.Header.Set("x-api-key", apiKey)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", mw.FormDataContentType())

	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	respBytes, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		return "", fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}

	var parsed struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(respBytes, &parsed); err == nil && parsed.Status != "" {
		return parsed.Status, nil
	}
	return "created", nil
}
