package drive

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/aterreno/offl1ne/internal/config"
	"github.com/aterreno/offl1ne/internal/doctor"
	"github.com/aterreno/offl1ne/internal/manifest"
)

type PullOptions struct {
	RemoteName     string
	RemoteSubpath  string
	ExportFormats  string
	Transfers      int
	Checkers       int
	MaxPerType     int // If > 0, cap pull/dry-run to at most N files per file type
	SharedWithMe   bool
	IncludeTakeout bool // If false (default), skips /Takeout/** so giant Takeout zips stay out of data/drive
	DryRun         bool
	AckAbuse       bool
	Out            io.Writer
}

// RemoteEntry models one file returned by `rclone lsjson -R --files-only`.
type RemoteEntry struct {
	Path     string `json:"Path"`
	Name     string `json:"Name"`
	Size     int64  `json:"Size"`
	MimeType string `json:"MimeType"`
	IsDir    bool   `json:"IsDir"`
}

// TypeBucket summarizes discovered vs. selected files for one file type.
type TypeBucket struct {
	Type        string
	TotalFiles  int
	SampleFiles int
	TotalBytes  int64
	SampleBytes int64
	Selected    []RemoteEntry
}

// SamplePlan is the output of sampling a remote Drive listing by file type.
type SamplePlan struct {
	MaxPerType  int
	Buckets     []TypeBucket
	Selected    []RemoteEntry
	TotalFiles  int
	TotalBytes  int64
	SampleBytes int64
}

// CheckRclone verifies rclone is installed and returns its path.
func CheckRclone() (string, error) {
	path, err := exec.LookPath("rclone")
	if err != nil {
		return "", fmt.Errorf("rclone is not installed (run 'brew install rclone' on macOS or 'sudo apt install rclone' on Linux)")
	}
	return path, nil
}

// ListRemotes returns the configured rclone remote names (without trailing ':').
func ListRemotes() ([]string, error) {
	rcloneBin, err := CheckRclone()
	if err != nil {
		return nil, err
	}
	out, err := exec.Command(rcloneBin, "listremotes").Output()
	if err != nil {
		return nil, fmt.Errorf("rclone listremotes: %w", err)
	}
	var remotes []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, ":"))
		if line != "" {
			remotes = append(remotes, line)
		}
	}
	return remotes, nil
}

// Setup launches interactive rclone OAuth setup for Google Drive and saves the remote name in offl1ne.json.
func Setup(cfg *config.Config, remoteName string) error {
	rcloneBin, err := CheckRclone()
	if err != nil {
		return err
	}
	if remoteName == "" {
		remoteName = cfg.Drive.RemoteName
		if remoteName == "" {
			remoteName = "gdrive"
		}
	}

	fmt.Printf("Launching rclone OAuth setup for Google Drive remote %q...\n", remoteName)
	fmt.Println("Tip: Read-only scope ('drive.readonly') is safest for pulling your data offline.")
	fmt.Println()

	// rclone config create <name> drive scope=drive.readonly opens the browser for OAuth automatically.
	cmd := exec.Command(rcloneBin, "config", "create", remoteName, "drive", "scope=drive.readonly")
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("rclone config create failed: %w", err)
	}

	cfg.Drive.RemoteName = remoteName
	if err := cfg.Save(); err != nil {
		return fmt.Errorf("save config: %w", err)
	}
	fmt.Printf("\nRemote %q configured and saved to offl1ne.json.\n", remoteName)
	fmt.Println("Next: run 'offl1ne drive pull --dry-run --max-per-type 20' to preview your Drive.")
	return nil
}

// ClassifyEntry maps a Google Drive entry to a readable file type bucket (Google Docs/Sheets/Slides or extension).
func ClassifyEntry(e RemoteEntry) string {
	switch e.MimeType {
	case "application/vnd.google-apps.document":
		return "google-doc"
	case "application/vnd.google-apps.spreadsheet":
		return "google-sheet"
	case "application/vnd.google-apps.presentation":
		return "google-slide"
	case "application/vnd.google-apps.drawing":
		return "google-drawing"
	case "application/vnd.google-apps.form":
		return "google-form"
	}
	ext := strings.ToLower(filepath.Ext(e.Name))
	if ext == "" {
		ext = strings.ToLower(filepath.Ext(e.Path))
	}
	if ext == "" {
		return "(no-ext)"
	}
	return ext
}

// SelectSampleByType caps a slice of remote entries to at most maxPerType files per classified file type.
func SelectSampleByType(entries []RemoteEntry, maxPerType int) *SamplePlan {
	plan := &SamplePlan{MaxPerType: maxPerType}
	byType := make(map[string]*TypeBucket)

	for _, e := range entries {
		if e.IsDir || e.Path == "" {
			continue
		}
		typ := ClassifyEntry(e)
		b, ok := byType[typ]
		if !ok {
			b = &TypeBucket{Type: typ}
			byType[typ] = b
		}
		b.TotalFiles++
		plan.TotalFiles++
		if e.Size > 0 {
			b.TotalBytes += e.Size
			plan.TotalBytes += e.Size
		}

		if maxPerType <= 0 || len(b.Selected) < maxPerType {
			b.Selected = append(b.Selected, e)
			b.SampleFiles++
			if e.Size > 0 {
				b.SampleBytes += e.Size
				plan.SampleBytes += e.Size
			}
			plan.Selected = append(plan.Selected, e)
		}
	}

	for _, b := range byType {
		plan.Buckets = append(plan.Buckets, *b)
	}
	sort.Slice(plan.Buckets, func(i, j int) bool {
		if plan.Buckets[i].TotalFiles != plan.Buckets[j].TotalFiles {
			return plan.Buckets[i].TotalFiles > plan.Buckets[j].TotalFiles
		}
		return plan.Buckets[i].Type < plan.Buckets[j].Type
	})
	return plan
}

// PrintSamplePlan prints a human-readable table of discovered file types and capped sample counts.
func PrintSamplePlan(w io.Writer, plan *SamplePlan) {
	fmt.Fprintf(w, "\nGoogle Drive Inventory & Sample Plan (max %d per type)\n", plan.MaxPerType)
	fmt.Fprintf(w, "%-16s %10s %10s %14s %14s\n", "FILE TYPE", "IN DRIVE", "SELECTED", "TOTAL SIZE", "SAMPLE SIZE")
	fmt.Fprintf(w, "%s\n", strings.Repeat("-", 68))
	for _, b := range plan.Buckets {
		fmt.Fprintf(w, "%-16s %10d %10d %14s %14s\n",
			b.Type,
			b.TotalFiles,
			b.SampleFiles,
			doctor.FormatBytes(uint64(b.TotalBytes)),
			doctor.FormatBytes(uint64(b.SampleBytes)),
		)
	}
	fmt.Fprintf(w, "%s\n", strings.Repeat("-", 68))
	fmt.Fprintf(w, "%-16s %10d %10d %14s %14s\n\n",
		"TOTAL",
		plan.TotalFiles,
		len(plan.Selected),
		doctor.FormatBytes(uint64(plan.TotalBytes)),
		doctor.FormatBytes(uint64(plan.SampleBytes)),
	)
}

func resolveRemoteAndFormats(cfg *config.Config, opts PullOptions) (src, dst, formats string, transfers, checkers int) {
	remote := opts.RemoteName
	if remote == "" {
		remote = cfg.Drive.RemoteName
	}
	if remote == "" {
		remote = "gdrive"
	}
	formats = opts.ExportFormats
	if formats == "" {
		formats = cfg.Drive.ExportFormats
	}
	if formats == "" {
		formats = "docx,xlsx,pptx,svg"
	}
	transfers = opts.Transfers
	if transfers <= 0 {
		transfers = cfg.Drive.Transfers
	}
	if transfers <= 0 {
		transfers = 4
	}
	checkers = opts.Checkers
	if checkers <= 0 {
		checkers = cfg.Drive.Checkers
	}
	if checkers <= 0 {
		checkers = 8
	}

	src = strings.TrimSuffix(remote, ":") + ":"
	if opts.RemoteSubpath != "" {
		src += strings.TrimPrefix(opts.RemoteSubpath, "/")
	}

	dst = cfg.DriveDir()
	if opts.SharedWithMe {
		dst = filepath.Join(cfg.DriveDir(), "_shared_with_me")
	}
	return src, dst, formats, transfers, checkers
}

// BuildPullArgs constructs the rclone command arguments (exported for testing and dry-run display).
func BuildPullArgs(cfg *config.Config, opts PullOptions, logFile, filesFromRaw string) []string {
	src, dst, formats, transfers, checkers := resolveRemoteAndFormats(cfg, opts)

	// IMPORTANT: Use "copy" (never "sync" with delete) so freeing space in Google Drive
	// to cancel your subscription will NEVER delete your local offline copy.
	args := []string{
		"copy",
		src,
		dst,
		"--drive-export-formats", formats,
		"--fast-list",
		"--transfers", fmt.Sprintf("%d", transfers),
		"--checkers", fmt.Sprintf("%d", checkers),
		"--stats", "5s",
		"--stats-one-line",
		"--progress",
		"--retries", "5",
		"--low-level-retries", "10",
		"--drive-skip-gdocs=false",
	}

	if filesFromRaw != "" {
		args = append(args, "--files-from-raw", filesFromRaw)
	}
	// Skip Google Takeout's "Add to Drive" /Takeout/ folder during regular Drive mirror
	// so raw 50GB export zips don't clutter data/drive (use 'offl1ne takeout pull' instead).
	if !opts.IncludeTakeout && opts.RemoteSubpath == "" && !opts.SharedWithMe && filesFromRaw == "" {
		args = append(args, "--exclude", "/Takeout/**")
	}
	if opts.SharedWithMe {
		args = append(args, "--drive-shared-with-me")
	}
	if opts.AckAbuse {
		args = append(args, "--drive-acknowledge-abuse")
	}
	if opts.DryRun {
		args = append(args, "--dry-run")
	}
	if logFile != "" {
		args = append(args, "--log-file", logFile, "--log-level", "INFO")
	}
	return args
}

func listRemoteFiles(rcloneBin string, cfg *config.Config, opts PullOptions) ([]RemoteEntry, error) {
	src, _, formats, _, _ := resolveRemoteAndFormats(cfg, opts)
	args := []string{
		"lsjson",
		src,
		"--recursive",
		"--files-only",
		"--fast-list",
		"--drive-export-formats", formats,
	}
	if opts.SharedWithMe {
		args = append(args, "--drive-shared-with-me")
	}
	if !opts.IncludeTakeout && opts.RemoteSubpath == "" && !opts.SharedWithMe {
		args = append(args, "--exclude", "/Takeout/**")
	}

	cmd := exec.Command(rcloneBin, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}

	var entries []RemoteEntry
	dec := json.NewDecoder(stdout)
	if err := dec.Decode(&entries); err != nil && err != io.EOF {
		_ = cmd.Wait()
		return nil, fmt.Errorf("parse rclone lsjson output: %w (stderr: %s)", err, strings.TrimSpace(stderr.String()))
	}
	if err := cmd.Wait(); err != nil {
		return nil, fmt.Errorf("rclone lsjson failed: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}
	return entries, nil
}

// Pull mirrors Google Drive into <vault>/data/drive with open-format exports for Google Docs/Sheets/Slides.
func Pull(cfg *config.Config, opts PullOptions) error {
	if opts.Out == nil {
		opts.Out = os.Stdout
	}
	rcloneBin, err := CheckRclone()
	if err != nil {
		return err
	}

	remote := opts.RemoteName
	if remote == "" {
		remote = cfg.Drive.RemoteName
	}
	remotes, err := ListRemotes()
	if err == nil {
		found := false
		for _, r := range remotes {
			if r == remote {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("rclone remote %q not found (configured remotes: %v). Run 'offl1ne drive setup --remote %s' first", remote, remotes, remote)
		}
	}

	if err := os.MkdirAll(cfg.LogsDir(), 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(cfg.DriveDir(), 0o755); err != nil {
		return err
	}

	var filesFromPath string
	if opts.MaxPerType > 0 {
		fmt.Fprintf(opts.Out, "Scanning Google Drive to build a <=%d files-per-type sample...\n", opts.MaxPerType)
		entries, err := listRemoteFiles(rcloneBin, cfg, opts)
		if err != nil {
			return err
		}
		plan := SelectSampleByType(entries, opts.MaxPerType)
		PrintSamplePlan(opts.Out, plan)

		if len(plan.Selected) == 0 {
			fmt.Fprintln(opts.Out, "No files matched on remote Drive.")
			return nil
		}

		tmpFile, err := os.CreateTemp(cfg.StateDir(), "drive-sample-*.txt")
		if err != nil {
			return err
		}
		filesFromPath = tmpFile.Name()
		defer os.Remove(filesFromPath)

		for _, e := range plan.Selected {
			if _, err := fmt.Fprintln(tmpFile, e.Path); err != nil {
				_ = tmpFile.Close()
				return err
			}
		}
		if err := tmpFile.Close(); err != nil {
			return err
		}
	}

	logFile := filepath.Join(cfg.LogsDir(), fmt.Sprintf("drive-pull-%s.log", time.Now().Format("20060102-150405")))
	args := BuildPullArgs(cfg, opts, logFile, filesFromPath)

	fmt.Fprintf(opts.Out, "Pulling Google Drive -> %s\n", cfg.DriveDir())
	fmt.Fprintf(opts.Out, "Command: rclone %s\n", strings.Join(args, " "))
	if opts.DryRun {
		fmt.Fprintln(opts.Out, "[DRY RUN] No files will be written.")
	}
	fmt.Fprintln(opts.Out)

	cmd := exec.Command(rcloneBin, args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = opts.Out
	cmd.Stderr = opts.Out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("rclone pull failed (see log %s): %w", logFile, err)
	}

	if !opts.DryRun {
		m, err := manifest.Load(cfg.ManifestPath())
		if err == nil {
			m.SetLastDriveSync(time.Now())
			_ = m.Save()
		}
	}

	fmt.Fprintf(opts.Out, "\nDrive pull complete. Log saved to %s\n", logFile)
	return nil
}

// BuildTakeoutPullArgs builds resumable rclone copy arguments for pulling Google Takeout archives
// delivered via "Add to Drive" (gdrive:Takeout) into <vault>/staging/takeout.
func BuildTakeoutPullArgs(cfg *config.Config, opts PullOptions, logFile string) []string {
	remote := opts.RemoteName
	if remote == "" {
		remote = cfg.Drive.RemoteName
	}
	if remote == "" {
		remote = "gdrive"
	}
	subpath := opts.RemoteSubpath
	if subpath == "" {
		subpath = "Takeout"
	}
	src := strings.TrimSuffix(remote, ":") + ":" + strings.TrimPrefix(subpath, "/")
	dst := cfg.StagingTakeoutDir()

	args := []string{
		"copy",
		src,
		dst,
		"--include", "*.zip",
		"--include", "*.tgz",
		"--include", "*.tar.gz",
		"--transfers", "2",
		"--multi-thread-streams", "4",
		"--stats", "5s",
		"--stats-one-line",
		"--progress",
		"--retries", "20",
		"--low-level-retries", "30",
	}
	if opts.DryRun {
		args = append(args, "--dry-run")
	}
	if logFile != "" {
		args = append(args, "--log-file", logFile, "--log-level", "INFO")
	}
	return args
}

// PullTakeout resumably downloads Google Takeout archives from Google Drive ("Add to Drive" delivery)
// into <vault>/staging/takeout so dropped connections never lose progress.
func PullTakeout(cfg *config.Config, opts PullOptions) error {
	if opts.Out == nil {
		opts.Out = os.Stdout
	}
	rcloneBin, err := CheckRclone()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(cfg.StagingTakeoutDir(), 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(cfg.LogsDir(), 0o755); err != nil {
		return err
	}

	logFile := filepath.Join(cfg.LogsDir(), fmt.Sprintf("takeout-pull-%s.log", time.Now().Format("20060102-150405")))
	args := BuildTakeoutPullArgs(cfg, opts, logFile)

	fmt.Fprintf(opts.Out, "Pulling Google Takeout archives from Google Drive -> %s\n", cfg.StagingTakeoutDir())
	fmt.Fprintf(opts.Out, "Command: rclone %s\n", strings.Join(args, " "))
	if opts.DryRun {
		fmt.Fprintln(opts.Out, "[DRY RUN] No archives will be downloaded.")
	}
	fmt.Fprintln(opts.Out)

	cmd := exec.Command(rcloneBin, args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = opts.Out
	cmd.Stderr = opts.Out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("takeout pull from Drive failed (make sure you chose 'Delivery method: Add to Drive' at takeout.google.com; see log %s): %w", logFile, err)
	}
	fmt.Fprintf(opts.Out, "\nTakeout download from Drive complete! Log saved to %s\n", logFile)
	return nil
}

// LocalStats returns count and total bytes of files currently mirrored in <vault>/data/drive.
func LocalStats(driveDir string) (files int, totalBytes int64, err error) {
	if _, err := os.Stat(driveDir); os.IsNotExist(err) {
		return 0, 0, nil
	}
	err = filepath.WalkDir(driveDir, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		files++
		totalBytes += info.Size()
		return nil
	})
	return files, totalBytes, err
}

// RemoteAbout queries rclone about <remote>: for quota usage (total/used/free).
func RemoteAbout(remote string) (string, error) {
	rcloneBin, err := CheckRclone()
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	cmd := exec.Command(rcloneBin, "about", strings.TrimSuffix(remote, ":")+":")
	cmd.Stdout = io.Writer(&buf)
	cmd.Stderr = io.Writer(&buf)
	if err := cmd.Run(); err != nil {
		return "", err
	}
	return strings.TrimSpace(buf.String()), nil
}
