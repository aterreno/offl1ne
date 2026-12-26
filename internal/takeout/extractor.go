package takeout

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aterreno/offl1ne/internal/config"
	"github.com/aterreno/offl1ne/internal/manifest"
)

type UnpackOptions struct {
	SourceDir      string
	OrganizeByDate bool
	WriteEXIF      bool
	KeepSidecars   bool
	DeleteArchives bool
	ForceReprocess bool
	DryRun         bool
	Out            io.Writer
}

type UnpackReport struct {
	ArchivesProcessed int
	ArchivesSkipped   int
	ArchivesDeleted   int
	FilesExtracted    int
	DuplicatesSkipped int
	DuplicateBytes    int64
	PhotosRepaired    int
	EXIFWritten       int
	Suite             manifest.SuiteStats
	Warnings          []string
}

type extractedMedia struct {
	diskPath string
	albumDir string
	origName string
	hash     string
}

// Unpack automates extracting a directory of multi-part Google Takeout archives into the vault:
//  1. Scans & validates archive sets (detects missing parts before starting).
//  2. Streams each archive one by one, routing services (Photos, Drive, Mail, Contacts, Calendar, Other).
//  3. Computes SHA-256 while writing to deduplicate duplicate files across albums/parts on the fly.
//  4. Checkpoints state in manifest.json after each archive and optionally deletes finished archives to save disk space.
//  5. Runs Pass 2 across all extracted media to match Google Photos JSON sidecars (even if split across parts!),
//     repair file timestamps, optionally embed EXIF metadata, and organize into YYYY/MM/ folders.
func Unpack(cfg *config.Config, opts UnpackOptions) (*UnpackReport, error) {
	if opts.Out == nil {
		opts.Out = os.Stdout
	}
	if opts.SourceDir == "" {
		opts.SourceDir = cfg.StagingTakeoutDir()
	}

	scan, err := ScanDir(opts.SourceDir, true)
	if err != nil {
		return nil, err
	}

	rep := &UnpackReport{
		Warnings: append([]string{}, scan.Warnings...),
	}
	if len(scan.AllFiles) == 0 {
		return rep, fmt.Errorf("no .zip, .tgz, or .tar.gz Takeout archives found in %s", opts.SourceDir)
	}

	m, err := manifest.Load(cfg.ManifestPath())
	if err != nil {
		return nil, err
	}

	sidecarStaging := filepath.Join(cfg.StateDir(), "sidecars")
	if !opts.DryRun {
		if err := os.MkdirAll(sidecarStaging, 0o755); err != nil {
			return nil, err
		}
	}

	sidecars := NewSidecarIndex()
	var photosToRepair []extractedMedia

	for i, af := range scan.AllFiles {
		if !af.Valid {
			fmt.Fprintf(opts.Out, "[%d/%d] SKIP (invalid): %s (%s)\n", i+1, len(scan.AllFiles), af.Name, af.Err)
			rep.ArchivesSkipped++
			continue
		}
		if !opts.ForceReprocess && m.IsArchiveProcessed(af.Name, af.SizeBytes) {
			fmt.Fprintf(opts.Out, "[%d/%d] SKIP (already processed): %s\n", i+1, len(scan.AllFiles), af.Name)
			rep.ArchivesSkipped++
			continue
		}

		fmt.Fprintf(opts.Out, "[%d/%d] Unpacking %s...\n", i+1, len(scan.AllFiles), af.Name)
		if opts.DryRun {
			rep.ArchivesProcessed++
			continue
		}

		rec, mediaList, err := unpackSingleArchive(cfg, m, af, sidecarStaging, sidecars)
		if err != nil {
			return rep, fmt.Errorf("unpack %s: %w", af.Name, err)
		}

		photosToRepair = append(photosToRepair, mediaList...)
		rep.ArchivesProcessed++
		rep.FilesExtracted += rec.FilesExtracted
		rep.DuplicatesSkipped += rec.Duplicates
		rep.DuplicateBytes += rec.BytesSaved

		if opts.DeleteArchives {
			if err := os.Remove(af.Path); err != nil {
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("could not delete %s: %v", af.Name, err))
			} else {
				rec.DeletedSource = true
				rep.ArchivesDeleted++
			}
		}

		m.RecordArchive(rec)
		if err := m.Save(); err != nil {
			return rep, fmt.Errorf("save manifest checkpoint: %w", err)
		}
		fmt.Fprintf(opts.Out, "    -> extracted %d files, skipped %d duplicates\n", rec.FilesExtracted, rec.Duplicates)
	}

	if opts.DryRun {
		return rep, nil
	}

	// Pass 2: Match Google Photos sidecar JSONs (even if media and JSON lived in different archive parts!)
	if len(photosToRepair) > 0 {
		fmt.Fprintf(opts.Out, "\nRepairing photo/video timestamps & metadata (%d media files)...\n", len(photosToRepair))
		for _, item := range photosToRepair {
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
							if rel, err := filepath.Rel(cfg.VaultRoot, organized); err == nil {
								m.UpdateRelPath(item.hash, filepath.ToSlash(rel))
							}
						}
					}
				}
			}

			if meta != nil {
				if opts.WriteEXIF {
					if err := WriteEXIF(targetPath, meta); err != nil {
						rep.Warnings = append(rep.Warnings, err.Error())
					} else {
						rep.EXIFWritten++
					}
				}
				if hasTaken {
					if err := ApplyTimestamp(targetPath, taken); err == nil {
						rep.PhotosRepaired++
					}
				}
			}
		}
		// Clean up empty album subdirectories left behind after YYYY/MM reorganization
		if opts.OrganizeByDate {
			pruneEmptyDirs(cfg.PhotosDir())
		}
	}

	// Remove temporary staged JSON sidecars unless user asked to keep them
	if !opts.KeepSidecars {
		_ = os.RemoveAll(sidecarStaging)
	}

	// Analyze Mail/Contacts/Calendar counts for vault summary
	suiteStats, err := AnalyzeSuite(cfg.MailDir(), cfg.ContactsDir(), cfg.CalendarDir())
	if err == nil {
		rep.Suite = suiteStats
		m.SetSuiteStats(suiteStats)
	}

	if err := m.Save(); err != nil {
		return rep, err
	}
	return rep, nil
}

func unpackSingleArchive(
	cfg *config.Config,
	m *manifest.Manifest,
	af ArchiveFile,
	sidecarStaging string,
	sidecars *SidecarIndex,
) (manifest.ArchiveRecord, []extractedMedia, error) {
	rec := manifest.ArchiveRecord{
		Name:        af.Name,
		SizeBytes:   af.SizeBytes,
		ProcessedAt: time.Now().UTC(),
	}
	var media []extractedMedia

	handleEntry := func(entryName string, modTime time.Time, r io.Reader) error {
		cleanName := strings.TrimPrefix(filepath.ToSlash(filepath.Clean(entryName)), "/")
		if cleanName == "" || cleanName == "." || strings.HasPrefix(cleanName, "..") || strings.Contains(cleanName, "/../") {
			return nil // Guard against zip-slip
		}
		base := filepath.Base(cleanName)
		if base == "" || base == ".DS_Store" || strings.HasPrefix(base, "._") {
			return nil
		}

		category, relSubpath := routeTakeoutPath(cleanName)
		if relSubpath == "" {
			return nil
		}

		// Route Google Photos JSON sidecars into staging index for Pass 2
		if category == "photos" && strings.EqualFold(filepath.Ext(base), ".json") {
			albumDir := filepath.Dir(relSubpath)
			dst := filepath.Join(sidecarStaging, filepath.FromSlash(relSubpath))
			if err := writeStreamToFile(dst, r); err != nil {
				return err
			}
			sidecars.Add(albumDir, base, dst)
			return nil
		}

		destRoot := categoryDir(cfg, category)
		dstPath := filepath.Join(destRoot, filepath.FromSlash(relSubpath))

		// Stream into temp file while hashing SHA-256 to deduplicate on the fly
		if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
			return err
		}
		tmpFile, err := os.CreateTemp(filepath.Dir(dstPath), ".offl1ne-*")
		if err != nil {
			return err
		}
		tmpPath := tmpFile.Name()

		hasher := sha256.New()
		written, copyErr := io.Copy(io.MultiWriter(tmpFile, hasher), r)
		closeErr := tmpFile.Close()
		if copyErr != nil {
			_ = os.Remove(tmpPath)
			return copyErr
		}
		if closeErr != nil {
			_ = os.Remove(tmpPath)
			return closeErr
		}

		hashHex := hex.EncodeToString(hasher.Sum(nil))

		// Deduplicate media & general files by content hash (huge win for Google Photos albums!)
		if written > 0 {
			if _, exists := m.HasHash(hashHex); exists {
				_ = os.Remove(tmpPath)
				rec.Duplicates++
				rec.BytesSaved += written
				m.RecordDuplicate(written)
				return nil
			}
		}

		finalPath := uniquePath(dstPath)
		if err := os.Rename(tmpPath, finalPath); err != nil {
			_ = os.Remove(tmpPath)
			return err
		}
		if !modTime.IsZero() {
			_ = os.Chtimes(finalPath, modTime, modTime)
		}

		relToVault, _ := filepath.Rel(cfg.VaultRoot, finalPath)
		m.RecordFile(hashHex, manifest.FileEntry{
			RelPath:  filepath.ToSlash(relToVault),
			Category: category,
			Size:     written,
			AddedAt:  time.Now().UTC(),
		})
		rec.FilesExtracted++

		if category == "photos" && IsMediaFile(base) {
			media = append(media, extractedMedia{
				diskPath: finalPath,
				albumDir: filepath.Dir(relSubpath),
				origName: base,
				hash:     hashHex,
			})
		}
		return nil
	}

	switch af.Format {
	case FormatZip:
		zr, err := zip.OpenReader(af.Path)
		if err != nil {
			return rec, nil, err
		}
		defer zr.Close()
		for _, f := range zr.File {
			if f.FileInfo().IsDir() {
				continue
			}
			rc, err := f.Open()
			if err != nil {
				return rec, nil, err
			}
			err = handleEntry(f.Name, f.Modified, rc)
			_ = rc.Close()
			if err != nil {
				return rec, nil, err
			}
		}
	case FormatTarGz:
		f, err := os.Open(af.Path)
		if err != nil {
			return rec, nil, err
		}
		defer f.Close()
		gz, err := gzip.NewReader(f)
		if err != nil {
			return rec, nil, err
		}
		defer gz.Close()
		tr := tar.NewReader(gz)
		for {
			hdr, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				return rec, nil, err
			}
			if hdr.Typeflag != tar.TypeReg {
				continue
			}
			if err := handleEntry(hdr.Name, hdr.ModTime, tr); err != nil {
				return rec, nil, err
			}
		}
	}

	return rec, media, nil
}

// routeTakeoutPath classifies a Takeout archive path into vault categories:
// photos, drive, mail, contacts, calendar, or other.
func routeTakeoutPath(slashPath string) (category, relPath string) {
	parts := strings.Split(slashPath, "/")
	// Strip leading "Takeout/" wrapper if present
	if len(parts) > 1 && strings.EqualFold(parts[0], "takeout") {
		parts = parts[1:]
	}
	if len(parts) == 0 {
		return "other", ""
	}
	top := strings.ToLower(parts[0])
	rest := strings.Join(parts[1:], "/")

	switch {
	case top == "google photos" || top == "google foto" || top == "fotos de google" || top == "photos":
		return "photos", rest
	case top == "drive" || top == "google drive":
		return "drive", rest
	case top == "mail" || top == "gmail" || top == "posta":
		return "mail", rest
	case top == "contacts" || top == "contatti" || top == "contactos":
		return "contacts", rest
	case top == "calendar" || top == "calendario":
		return "calendar", rest
	default:
		// Also route stray .mbox/.vcf/.ics files if at root
		ext := strings.ToLower(filepath.Ext(slashPath))
		switch ext {
		case ".mbox":
			return "mail", strings.Join(parts, "/")
		case ".vcf":
			return "contacts", strings.Join(parts, "/")
		case ".ics":
			return "calendar", strings.Join(parts, "/")
		default:
			return "other", strings.Join(parts, "/")
		}
	}
}

func categoryDir(cfg *config.Config, category string) string {
	switch category {
	case "photos":
		return cfg.PhotosDir()
	case "drive":
		return cfg.DriveDir()
	case "mail":
		return cfg.MailDir()
	case "contacts":
		return cfg.ContactsDir()
	case "calendar":
		return cfg.CalendarDir()
	default:
		return cfg.OtherDir()
	}
}

func writeStreamToFile(dst string, r io.Reader) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	f, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(f, r)
	return err
}

func uniquePath(path string) string {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return path
	}
	ext := filepath.Ext(path)
	stem := strings.TrimSuffix(path, ext)
	for i := 1; i < 10000; i++ {
		cand := fmt.Sprintf("%s_%d%s", stem, i, ext)
		if _, err := os.Stat(cand); os.IsNotExist(err) {
			return cand
		}
	}
	return path
}

func pruneEmptyDirs(root string) {
	var dirs []string
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err == nil && d.IsDir() && path != root {
			dirs = append(dirs, path)
		}
		return nil
	})
	// Walk bottom-up
	for i := len(dirs) - 1; i >= 0; i-- {
		entries, err := os.ReadDir(dirs[i])
		if err == nil && len(entries) == 0 {
			_ = os.Remove(dirs[i])
		}
	}
}
