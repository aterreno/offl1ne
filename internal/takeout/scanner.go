package takeout

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

type ArchiveFormat string

const (
	FormatZip   ArchiveFormat = "zip"
	FormatTarGz ArchiveFormat = "tgz"
)

// ArchiveFile represents one discovered Google Takeout archive on disk.
type ArchiveFile struct {
	Path      string
	Name      string
	GroupKey  string
	PartNum   int // 0 if unnumbered single archive
	Format    ArchiveFormat
	SizeBytes int64
	Valid     bool
	Err       string
}

// ArchiveGroup groups multi-part Takeout archives (e.g., takeout-20261226T100000Z-001.zip .. -012.zip).
type ArchiveGroup struct {
	GroupKey     string
	Archives     []ArchiveFile
	TotalBytes   int64
	MissingParts []int
}

// ScanResult summarizes all Takeout archives discovered in a directory.
type ScanResult struct {
	Dir        string
	Groups     []ArchiveGroup
	AllFiles   []ArchiveFile
	TotalBytes int64
	Warnings   []string
}

// Matches common Google Takeout archive names:
//   takeout-20261226T101500Z-001.zip
//   takeout-20261226T101500Z-3-001.zip
//   takeout-20261226T101500Z-001.tgz
//   takeout-20261226T101500Z-001.tar.gz
var partRegex = regexp.MustCompile(`^(?i)(.+?)[-_](\d{1,4})\.(zip|tgz|tar\.gz)$`)

// ScanDir discovers Takeout archives in dir, sorts parts naturally, detects missing part gaps,
// and optionally validates each archive header.
func ScanDir(dir string, validate bool) (*ScanResult, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read directory %s: %w", dir, err)
	}

	groupMap := make(map[string][]ArchiveFile)
	var warnings []string

	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		lower := strings.ToLower(name)
		// Skip macOS AppleDouble files or partial downloads
		if strings.HasPrefix(name, "._") || strings.HasSuffix(lower, ".part") || strings.HasSuffix(lower, ".crdownload") || strings.HasSuffix(lower, ".download") {
			if strings.HasSuffix(lower, ".part") || strings.HasSuffix(lower, ".crdownload") || strings.HasSuffix(lower, ".download") {
				warnings = append(warnings, fmt.Sprintf("incomplete download detected: %s", name))
			}
			continue
		}

		var format ArchiveFormat
		switch {
		case strings.HasSuffix(lower, ".zip"):
			format = FormatZip
		case strings.HasSuffix(lower, ".tgz") || strings.HasSuffix(lower, ".tar.gz"):
			format = FormatTarGz
		default:
			continue
		}

		info, err := e.Info()
		if err != nil {
			continue
		}
		fullPath := filepath.Join(dir, name)
		af := ArchiveFile{
			Path:      fullPath,
			Name:      name,
			Format:    format,
			SizeBytes: info.Size(),
			Valid:     true,
		}

		if m := partRegex.FindStringSubmatch(name); m != nil {
			af.GroupKey = m[1]
			af.PartNum, _ = strconv.Atoi(m[2])
		} else {
			af.GroupKey = strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(name, ".zip"), ".tgz"), ".tar.gz")
			af.PartNum = 0
		}

		if validate {
			if err := ValidateArchive(af); err != nil {
				af.Valid = false
				af.Err = err.Error()
				warnings = append(warnings, fmt.Sprintf("corrupt or unreadable archive %s: %v", name, err))
			}
		}

		groupMap[af.GroupKey] = append(groupMap[af.GroupKey], af)
	}

	var keys []string
	for k := range groupMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	res := &ScanResult{
		Dir:      dir,
		Warnings: warnings,
	}

	for _, k := range keys {
		files := groupMap[k]
		sort.Slice(files, func(i, j int) bool {
			if files[i].PartNum != files[j].PartNum {
				return files[i].PartNum < files[j].PartNum
			}
			return files[i].Name < files[j].Name
		})

		grp := ArchiveGroup{
			GroupKey: k,
			Archives: files,
		}

		seenParts := make(map[int]bool)
		maxPart := 0
		for _, f := range files {
			grp.TotalBytes += f.SizeBytes
			res.TotalBytes += f.SizeBytes
			res.AllFiles = append(res.AllFiles, f)
			if f.PartNum > 0 {
				seenParts[f.PartNum] = true
				if f.PartNum > maxPart {
					maxPart = f.PartNum
				}
			}
		}

		// Detect missing part numbers in a multi-part Takeout set (1..maxPart)
		if maxPart > 1 {
			for p := 1; p <= maxPart; p++ {
				if !seenParts[p] {
					grp.MissingParts = append(grp.MissingParts, p)
				}
			}
			if len(grp.MissingParts) > 0 {
				res.Warnings = append(res.Warnings, fmt.Sprintf("archive set %q is missing part(s): %v", k, grp.MissingParts))
			}
		}

		res.Groups = append(res.Groups, grp)
	}

	return res, nil
}

// ValidateArchive performs a lightweight structural check on a zip or tar.gz archive.
func ValidateArchive(af ArchiveFile) error {
	switch af.Format {
	case FormatZip:
		r, err := zip.OpenReader(af.Path)
		if err != nil {
			return err
		}
		defer r.Close()
		if len(r.File) == 0 {
			return fmt.Errorf("archive contains no entries")
		}
		return nil
	case FormatTarGz:
		f, err := os.Open(af.Path)
		if err != nil {
			return err
		}
		defer f.Close()
		gz, err := gzip.NewReader(f)
		if err != nil {
			return err
		}
		defer gz.Close()
		tr := tar.NewReader(gz)
		_, err = tr.Next()
		if err == io.EOF {
			return fmt.Errorf("archive contains no entries")
		}
		return err
	default:
		return fmt.Errorf("unsupported archive format %q", af.Format)
	}
}
