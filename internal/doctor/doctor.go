package doctor

import (
	"bytes"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
)

type ToolCheck struct {
	Name        string
	RequiredFor string
	Installed   bool
	Version     string
	InstallHint string
}

type DiskInfo struct {
	Path       string
	TotalBytes uint64
	FreeBytes  uint64
}

type Report struct {
	OS     string
	Arch   string
	Tools  []ToolCheck
	Disk   *DiskInfo
	DockerRunning bool
}

func Run(vaultPath string) Report {
	isMac := runtime.GOOS == "darwin"

	checks := []ToolCheck{
		checkTool("docker", "Running local/NAS Google Suite stack (Immich, Nextcloud, Collabora)",
			[]string{"--version"},
			pick(isMac, "brew install --cask docker  # or OrbStack / Colima", "curl -fsSL https://get.docker.com | sh")),
		checkTool("rclone", "Direct Google Drive pull (Docs/Sheets/Slides export without Takeout zips)",
			[]string{"--version"},
			pick(isMac, "brew install rclone", "sudo apt install rclone  # or https://rclone.org/install.sh")),
		checkTool("exiftool", "Optional: embedding Takeout JSON dates/GPS directly inside photo/video EXIF headers",
			[]string{"-ver"},
			pick(isMac, "brew install exiftool", "sudo apt install libimage-exiftool-perl")),
		checkTool("immich-go", "Optional: high-speed bulk Takeout importer for Immich",
			[]string{"version"},
			"https://github.com/simulot/immich-go/releases"),
	}

	dockerRunning := false
	if _, err := exec.LookPath("docker"); err == nil {
		if err := exec.Command("docker", "info").Run(); err == nil {
			dockerRunning = true
		}
	}

	var disk *DiskInfo
	if vaultPath != "" {
		if d, err := checkDisk(vaultPath); err == nil {
			disk = d
		}
	}

	return Report{
		OS:            runtime.GOOS,
		Arch:          runtime.GOARCH,
		Tools:         checks,
		Disk:          disk,
		DockerRunning: dockerRunning,
	}
}

func checkTool(name, requiredFor string, args []string, hint string) ToolCheck {
	tc := ToolCheck{
		Name:        name,
		RequiredFor: requiredFor,
		InstallHint: hint,
	}
	path, err := exec.LookPath(name)
	if err != nil {
		return tc
	}
	tc.Installed = true
	cmd := exec.Command(path, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err == nil {
		raw := strings.TrimSpace(stdout.String())
		if raw == "" {
			raw = strings.TrimSpace(stderr.String())
		}
		lines := strings.Split(raw, "\n")
		if len(lines) > 0 {
			tc.Version = strings.TrimSpace(lines[0])
		}
	}
	return tc
}

func checkDisk(path string) (*DiskInfo, error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return nil, err
	}
	bsize := uint64(stat.Bsize)
	return &DiskInfo{
		Path:       path,
		TotalBytes: stat.Blocks * bsize,
		FreeBytes:  stat.Bavail * bsize,
	}, nil
}

func pick(cond bool, a, b string) string {
	if cond {
		return a
	}
	return b
}

func FormatBytes(b uint64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := uint64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(b)/float64(div), "KMGTPE"[exp])
}
