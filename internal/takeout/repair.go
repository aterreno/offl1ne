package takeout

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aterreno/offl1ne/internal/config"
	"github.com/aterreno/offl1ne/internal/manifest"
)

type RepairOptions struct {
	OrganizeByDate bool
	WriteEXIF      bool
	KeepSidecars   bool
	Workers        int
	Out            io.Writer
}

type RepairResult struct {
	TotalMedia     int
	PhotosRepaired int
	EXIFWritten    int
	Organized      int
	Warnings       int
}

// repairMediaBatch processes extracted media in parallel using persistent `exiftool -stay_open` workers.
func repairMediaBatch(
	cfg *config.Config,
	m *manifest.Manifest,
	sidecars *SidecarIndex,
	items []extractedMedia,
	opts RepairOptions,
) RepairResult {
	if opts.Out == nil {
		opts.Out = os.Stdout
	}
	workers := opts.Workers
	if workers <= 0 {
		workers = runtime.NumCPU()
		if workers > 6 {
			workers = 6
		}
		if workers < 2 {
			workers = 2
		}
	}

	res := RepairResult{TotalMedia: len(items)}
	if len(items) == 0 {
		return res
	}

	// Step 1 (fast, single-threaded for collision-safe rename):
	// Match sidecars, parse metadata, move to YYYY/MM/ if OrganizeByDate is enabled, and queue EXIF jobs.
	type exifJob struct {
		path  string
		meta  *GooglePhotoMeta
		taken time.Time
		hasT  bool
	}

	jobs := make(chan exifJob, 512)
	var exifCount atomic.Int64
	var repairedCount atomic.Int64
	var warnCount atomic.Int64
	var processed atomic.Int64
	start := time.Now()

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var bw *ExifBatchWriter
			if opts.WriteEXIF {
				bw, _ = NewExifBatchWriter()
				defer bw.Close()
			}
			for job := range jobs {
				if opts.WriteEXIF && bw != nil && job.meta != nil {
					if err := bw.Write(job.path, job.meta); err != nil {
						// Restart exiftool worker if pipe broke
						bw.Close()
						bw, _ = NewExifBatchWriter()
						warnCount.Add(1)
					} else {
						exifCount.Add(1)
					}
				}
				if job.hasT {
					if err := ApplyTimestamp(job.path, job.taken); err == nil {
						repairedCount.Add(1)
					}
				}
				n := processed.Add(1)
				if n%2000 == 0 || int(n) == len(items) {
					elapsed := time.Since(start).Seconds()
					rate := float64(n) / maxFloat(elapsed, 0.1)
					fmt.Fprintf(opts.Out, "  Progress: %d / %d media files (%.0f files/sec, EXIF written: %d)\n",
						n, len(items), rate, exifCount.Load())
				}
			}
		}()
	}

	for _, item := range items {
		var taken time.Time
		var hasTaken bool
		var meta *GooglePhotoMeta

		if sidecarPath, ok := sidecars.FindSidecar(item.albumDir, item.origName); ok {
			if parsed, err := ParseSidecar(sidecarPath); err == nil {
				meta = parsed
				taken, hasTaken = parsed.TakenTime()
			}
		}

		targetPath := item.diskPath
		if opts.OrganizeByDate && hasTaken {
			organized := uniquePath(filepath.Join(
				cfg.PhotosDir(),
				taken.Format("2006"),
				taken.Format("01"),
				item.origName,
			))
			if organized != item.diskPath {
				if err := os.MkdirAll(filepath.Dir(organized), 0o755); err == nil {
					if err := os.Rename(item.diskPath, organized); err == nil {
						targetPath = organized
						res.Organized++
						if m != nil && item.hash != "" {
							if rel, err := filepath.Rel(cfg.VaultRoot, organized); err == nil {
								m.UpdateRelPath(item.hash, filepath.ToSlash(rel))
							}
						}
					}
				}
			}
		}

		if meta != nil {
			jobs <- exifJob{path: targetPath, meta: meta, taken: taken, hasT: hasTaken}
		} else {
			n := processed.Add(1)
			if n%2000 == 0 || int(n) == len(items) {
				elapsed := time.Since(start).Seconds()
				rate := float64(n) / maxFloat(elapsed, 0.1)
				fmt.Fprintf(opts.Out, "  Progress: %d / %d media files (%.0f files/sec, EXIF written: %d)\n",
					n, len(items), rate, exifCount.Load())
			}
		}
	}

	close(jobs)
	wg.Wait()

	res.PhotosRepaired = int(repairedCount.Load())
	res.EXIFWritten = int(exifCount.Load())
	res.Warnings = int(warnCount.Load())
	return res
}

var yearDirRegex = regexp.MustCompile(`^(19|20)\d{2}$`)

// RepairStagedPhotos resumes or re-runs fast parallel EXIF/date repair and YYYY/MM/ organization
// across any unorganized media in <vault>/data/photos using staged JSON sidecars in <vault>/state/sidecars.
func RepairStagedPhotos(cfg *config.Config, opts RepairOptions) (*RepairResult, error) {
	if opts.Out == nil {
		opts.Out = os.Stdout
	}
	sidecarStaging := filepath.Join(cfg.StateDir(), "sidecars")
	if _, err := os.Stat(sidecarStaging); os.IsNotExist(err) {
		return nil, fmt.Errorf("no staged JSON sidecars found in %s (nothing left to repair)", sidecarStaging)
	}

	fmt.Fprintf(opts.Out, "Indexing staged Google Photos JSON sidecars in %s...\n", sidecarStaging)
	sidecars := NewSidecarIndex()
	sidecarCount := 0
	err := filepath.WalkDir(sidecarStaging, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return walkErr
		}
		if !filepath.IsAbs(path) {
			return nil
		}
		rel, err := filepath.Rel(sidecarStaging, path)
		if err != nil {
			return nil
		}
		sidecars.Add(filepath.Dir(rel), d.Name(), path)
		sidecarCount++
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk sidecars: %w", err)
	}
	fmt.Fprintf(opts.Out, "Indexed %d JSON sidecars. Scanning remaining media in %s...\n", sidecarCount, cfg.PhotosDir())

	var items []extractedMedia
	err = filepath.WalkDir(cfg.PhotosDir(), func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			// Skip already-organized top-level YYYY folders (e.g. data/photos/2024/...)
			if filepath.Dir(path) == cfg.PhotosDir() && yearDirRegex.MatchString(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !IsMediaFile(d.Name()) {
			return nil
		}
		rel, err := filepath.Rel(cfg.PhotosDir(), path)
		if err != nil {
			return nil
		}
		items = append(items, extractedMedia{
			diskPath: path,
			albumDir: filepath.Dir(rel),
			origName: d.Name(),
		})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk photos: %w", err)
	}

	fmt.Fprintf(opts.Out, "Repairing %d remaining media files in parallel...\n", len(items))
	res := repairMediaBatch(cfg, nil, sidecars, items, opts)

	if opts.OrganizeByDate {
		pruneEmptyDirs(cfg.PhotosDir())
	}
	if !opts.KeepSidecars {
		_ = os.RemoveAll(sidecarStaging)
	}

	m, err := manifest.Load(cfg.ManifestPath())
	if err == nil {
		if suiteStats, serr := AnalyzeSuite(cfg.MailDir(), cfg.ContactsDir(), cfg.CalendarDir()); serr == nil {
			m.SetSuiteStats(suiteStats)
		}
		_ = m.Save()
	}

	return &res, nil
}

func maxFloat(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}
