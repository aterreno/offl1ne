package takeout

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// GooglePhotoMeta models the JSON sidecar Google Takeout emits alongside Google Photos media.
type GooglePhotoMeta struct {
	Title          string `json:"title"`
	Description    string `json:"description"`
	PhotoTakenTime struct {
		Timestamp string `json:"timestamp"`
		Formatted string `json:"formatted"`
	} `json:"photoTakenTime"`
	CreationTime struct {
		Timestamp string `json:"timestamp"`
		Formatted string `json:"formatted"`
	} `json:"creationTime"`
	GeoData struct {
		Latitude  float64 `json:"latitude"`
		Longitude float64 `json:"longitude"`
		Altitude  float64 `json:"altitude"`
	} `json:"geoData"`
	GeoDataExif struct {
		Latitude  float64 `json:"latitude"`
		Longitude float64 `json:"longitude"`
		Altitude  float64 `json:"altitude"`
	} `json:"geoDataExif"`
}

// TakenTime returns the best capture timestamp available in the sidecar JSON.
func (m *GooglePhotoMeta) TakenTime() (time.Time, bool) {
	for _, raw := range []string{m.PhotoTakenTime.Timestamp, m.CreationTime.Timestamp} {
		if raw == "" {
			continue
		}
		sec, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
		if err == nil && sec > 0 {
			return time.Unix(sec, 0).UTC(), true
		}
	}
	return time.Time{}, false
}

// Coordinates returns the best non-zero latitude/longitude/altitude from GeoData or GeoDataExif.
func (m *GooglePhotoMeta) Coordinates() (lat, lon, alt float64, ok bool) {
	if m.GeoData.Latitude != 0 || m.GeoData.Longitude != 0 {
		return m.GeoData.Latitude, m.GeoData.Longitude, m.GeoData.Altitude, true
	}
	if m.GeoDataExif.Latitude != 0 || m.GeoDataExif.Longitude != 0 {
		return m.GeoDataExif.Latitude, m.GeoDataExif.Longitude, m.GeoDataExif.Altitude, true
	}
	return 0, 0, 0, false
}

// ParseSidecar reads and parses a Google Photos JSON sidecar file.
func ParseSidecar(path string) (*GooglePhotoMeta, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var meta GooglePhotoMeta
	if err := json.Unmarshal(data, &meta); err != nil {
		return nil, err
	}
	return &meta, nil
}

// SidecarIndex indexes collected Google Photos JSON sidecars across all extracted Takeout parts
// so media extracted from part-001 can still match sidecars extracted from part-002.
type SidecarIndex struct {
	// byDirAndLowerName maps normalized album dir -> lower(jsonFilename) -> full disk path
	byDir map[string]map[string]string
	// byLowerTitle maps lower(meta.Title) -> full disk path (fallback when Takeout truncates filenames)
	byTitle map[string]string
}

func NewSidecarIndex() *SidecarIndex {
	return &SidecarIndex{
		byDir:   make(map[string]map[string]string),
		byTitle: make(map[string]string),
	}
}

func (idx *SidecarIndex) Add(albumDir, jsonFilename, diskPath string) {
	dirKey := strings.ToLower(filepath.ToSlash(albumDir))
	if idx.byDir[dirKey] == nil {
		idx.byDir[dirKey] = make(map[string]string)
	}
	idx.byDir[dirKey][strings.ToLower(jsonFilename)] = diskPath

	// Only parse JSON eagerly for title fallback when filename looks truncated (>=44 chars)
	if len(jsonFilename) >= 44 {
		if meta, err := ParseSidecar(diskPath); err == nil && meta.Title != "" {
			tKey := dirKey + "/" + strings.ToLower(meta.Title)
			if _, exists := idx.byTitle[tKey]; !exists {
				idx.byTitle[tKey] = diskPath
			}
		}
	}
}

var numberedDupRegex = regexp.MustCompile(`^(.*?)(\(\d+\))(\.[^.]+)$`)
var editedSuffixes = []string{"-edited", "-effects", "-smile", "-mix", "-collage", "-animations", "_edited"}

// FindSidecar resolves all notorious Google Takeout sidecar naming quirks for a media file:
//  1. Exact: IMG_1234.JPG -> IMG_1234.JPG.json
//  2. Supplemental metadata (2024+): IMG_1234.JPG -> IMG_1234.JPG.supplemental-metadata.json
//  3. Truncated supplemental suffix: IMG_...JPG.suppl.json / .s.json / etc.
//  4. Numbered duplicate bug: IMG_1234(1).JPG -> IMG_1234.JPG(1).json or IMG_1234.JPG.supplemental-metadata(1).json
//  5. Edited variants: IMG_1234-edited.JPG -> IMG_1234.JPG.json
//  6. Live Photos / companion videos: IMG_1234.MP4 -> IMG_1234.HEIC.json / IMG_1234.JPG.json
//  7. Title fallback: matching parsed JSON "title" inside the same album directory
func (idx *SidecarIndex) FindSidecar(albumDir, mediaName string) (string, bool) {
	dirKey := strings.ToLower(filepath.ToSlash(albumDir))
	dirMap := idx.byDir[dirKey]
	if len(dirMap) == 0 {
		return "", false
	}

	lower := strings.ToLower(mediaName)

	// Candidate media base names to test in priority order
	candidates := []string{lower}

	// Handle numbered duplicates: photo(1).jpg -> photo.jpg with dupTag "(1)"
	dupTag := ""
	if m := numberedDupRegex.FindStringSubmatch(lower); m != nil {
		baseNoDup := m[1] + m[3]
		dupTag = m[2]
		candidates = append(candidates, baseNoDup)
	}

	// Handle edited suffixes: photo-edited.jpg -> photo.jpg
	ext := filepath.Ext(lower)
	stem := strings.TrimSuffix(lower, ext)
	for _, suf := range editedSuffixes {
		if strings.HasSuffix(stem, suf) {
			candidates = append(candidates, strings.TrimSuffix(stem, suf)+ext)
		}
	}

	// Handle Live Photos companion videos (.mp4/.mov sharing metadata with .heic/.jpg)
	if ext == ".mp4" || ext == ".mov" {
		for _, imgExt := range []string{".heic", ".jpg", ".jpeg", ".png"} {
			candidates = append(candidates, stem+imgExt)
		}
	}

	// 1. Direct exact checks
	for _, cand := range candidates {
		directNames := []string{
			cand + ".json",
			cand + ".supplemental-metadata.json",
		}
		if dupTag != "" {
			directNames = append(directNames,
				cand+dupTag+".json",
				cand+".supplemental-metadata"+dupTag+".json",
			)
		}
		for _, jn := range directNames {
			if p, ok := dirMap[jn]; ok {
				return p, true
			}
		}
	}

	// 2. Title match in the same album directory (handles Google's 46-char truncation cleanly!)
	for _, cand := range candidates {
		if p, ok := idx.byTitle[dirKey+"/"+cand]; ok {
			return p, true
		}
	}

	// 3. Prefix match for truncated ".supplemental-metadata" suffixes (e.g., ".suppl.json", ".supplemental-metad.json")
	for _, cand := range candidates {
		prefix := cand + "."
		// Google truncates filenames around 46 chars before ".json"
		shortPrefix := cand
		if len(shortPrefix) > 46 {
			shortPrefix = shortPrefix[:46]
		}
		for jName, diskPath := range dirMap {
			if strings.HasPrefix(jName, prefix) && strings.HasSuffix(jName, ".json") {
				if dupTag == "" || strings.Contains(jName, dupTag) {
					return diskPath, true
				}
			}
			if len(cand) > 46 && strings.HasPrefix(jName, shortPrefix) && strings.HasSuffix(jName, ".json") {
				return diskPath, true
			}
		}
	}

	return "", false
}

// ApplyTimestamp sets file modification & access time in pure Go (no external tools required).
func ApplyTimestamp(filePath string, taken time.Time) error {
	return os.Chtimes(filePath, taken, taken)
}

func buildExifArgs(filePath string, meta *GooglePhotoMeta) ([]string, bool) {
	args := []string{"-overwrite_original", "-ignoreMinorErrors", "-q", "-q"}
	hasField := false

	if taken, ok := meta.TakenTime(); ok {
		ts := taken.Format("2006:01:02 15:04:05")
		args = append(args,
			"-DateTimeOriginal="+ts,
			"-CreateDate="+ts,
			"-ModifyDate="+ts,
		)
		hasField = true
	}

	if lat, lon, alt, ok := meta.Coordinates(); ok {
		latRef := "N"
		if lat < 0 {
			latRef = "S"
			lat = -lat
		}
		lonRef := "E"
		if lon < 0 {
			lonRef = "W"
			lon = -lon
		}
		args = append(args,
			fmt.Sprintf("-GPSLatitude=%.6f", lat),
			"-GPSLatitudeRef="+latRef,
			fmt.Sprintf("-GPSLongitude=%.6f", lon),
			"-GPSLongitudeRef="+lonRef,
		)
		if alt != 0 {
			args = append(args, fmt.Sprintf("-GPSAltitude=%.2f", alt))
		}
		hasField = true
	}

	if desc := strings.TrimSpace(meta.Description); desc != "" {
		// Sanitize newlines so -@ argfile / -stay_open stdin never splits a value across lines
		cleanDesc := strings.ReplaceAll(strings.ReplaceAll(desc, "\r", " "), "\n", " ")
		args = append(args, "-ImageDescription="+cleanDesc, "-Caption-Abstract="+cleanDesc)
		hasField = true
	}

	if !hasField {
		return nil, false
	}
	args = append(args, filePath)
	return args, true
}

// WriteEXIF embeds timestamp, GPS coordinates, and description directly into media headers via exiftool if available.
func WriteEXIF(filePath string, meta *GooglePhotoMeta) error {
	exifBin, err := exec.LookPath("exiftool")
	if err != nil {
		return nil // Gracefully skip when exiftool is not installed
	}
	args, ok := buildExifArgs(filePath, meta)
	if !ok {
		return nil
	}
	cmd := exec.Command(exifBin, args...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("exiftool %s: %v (%s)", filepath.Base(filePath), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// ExifBatchWriter keeps a single persistent `exiftool -stay_open True -@ -` process alive,
// making EXIF updates 30-50x faster than spawning exiftool per file.
type ExifBatchWriter struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *bufio.Reader
	seq    int
}

// NewExifBatchWriter starts a persistent exiftool daemon. Returns (nil, nil) if exiftool is not installed.
func NewExifBatchWriter() (*ExifBatchWriter, error) {
	exifBin, err := exec.LookPath("exiftool")
	if err != nil {
		return nil, nil
	}
	cmd := exec.Command(exifBin, "-stay_open", "True", "-@", "-")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &ExifBatchWriter{
		cmd:    cmd,
		stdin:  stdin,
		stdout: bufio.NewReaderSize(stdoutPipe, 64*1024),
	}, nil
}

// Write sends one media file's EXIF update through the persistent exiftool process.
func (w *ExifBatchWriter) Write(filePath string, meta *GooglePhotoMeta) error {
	if w == nil {
		return nil
	}
	args, ok := buildExifArgs(filePath, meta)
	if !ok {
		return nil
	}
	w.seq++
	marker := fmt.Sprintf("{ready%d}", w.seq)
	var b strings.Builder
	for _, a := range args {
		b.WriteString(a)
		b.WriteByte('\n')
	}
	fmt.Fprintf(&b, "-execute%d\n", w.seq)
	if _, err := io.WriteString(w.stdin, b.String()); err != nil {
		return err
	}
	for {
		line, err := w.stdout.ReadString('\n')
		if strings.Contains(line, marker) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// Close shuts down the persistent exiftool process cleanly.
func (w *ExifBatchWriter) Close() {
	if w == nil {
		return
	}
	_, _ = io.WriteString(w.stdin, "-stay_open\nFalse\n")
	_ = w.stdin.Close()
	_ = w.cmd.Wait()
}

var mediaExtensions = map[string]bool{
	".jpg": true, ".jpeg": true, ".png": true, ".gif": true, ".webp": true,
	".heic": true, ".heif": true, ".avif": true, ".bmp": true, ".tif": true, ".tiff": true,
	".dng": true, ".cr2": true, ".nef": true, ".arw": true, ".raw": true,
	".mp4": true, ".mov": true, ".m4v": true, ".avi": true, ".mkv": true, ".3gp": true, ".webm": true,
}

func IsMediaFile(name string) bool {
	return mediaExtensions[strings.ToLower(filepath.Ext(name))]
}
