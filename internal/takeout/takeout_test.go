package takeout

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aterreno/offl1ne/internal/config"
)

func createZip(t *testing.T, path string, files map[string][]byte) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zw := zip.NewWriter(f)
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
}

func createTarGz(t *testing.T, path string, files map[string][]byte) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		hdr := &tar.Header{
			Name:    name,
			Mode:    0o644,
			Size:    int64(len(content)),
			ModTime: time.Now(),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestScanDirDetectsMissingPartsAndOrder(t *testing.T) {
	dir := t.TempDir()
	createZip(t, filepath.Join(dir, "takeout-20261226T100000Z-001.zip"), map[string][]byte{"Takeout/Drive/a.txt": []byte("a")})
	createZip(t, filepath.Join(dir, "takeout-20261226T100000Z-003.zip"), map[string][]byte{"Takeout/Drive/c.txt": []byte("c")})
	// Missing part 002!

	res, err := ScanDir(dir, true)
	if err != nil {
		t.Fatalf("ScanDir error: %v", err)
	}
	if len(res.Groups) != 1 {
		t.Fatalf("expected 1 group, got %d", len(res.Groups))
	}
	g := res.Groups[0]
	if len(g.Archives) != 2 || g.Archives[0].PartNum != 1 || g.Archives[1].PartNum != 3 {
		t.Fatalf("unexpected parts order: %+v", g.Archives)
	}
	if len(g.MissingParts) != 1 || g.MissingParts[0] != 2 {
		t.Fatalf("expected missing part [2], got %v", g.MissingParts)
	}
	if len(res.Warnings) == 0 {
		t.Fatalf("expected warning about missing part")
	}
}

func TestSidecarResolutionQuirks(t *testing.T) {
	dir := t.TempDir()
	idx := NewSidecarIndex()

	writeJSON := func(name, title string) string {
		p := filepath.Join(dir, name)
		content := `{"title":"` + title + `","photoTakenTime":{"timestamp":"1700000000"}}`
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}

	// 1. Standard supplemental-metadata.json
	idx.Add("Photos from 2023", "IMG_0001.JPG.supplemental-metadata.json", writeJSON("1.json", "IMG_0001.JPG"))
	// 2. Numbered duplicate bug: IMG_0002(1).JPG -> IMG_0002.JPG(1).json
	idx.Add("Photos from 2023", "IMG_0002.JPG(1).json", writeJSON("2.json", "IMG_0002.JPG"))
	// 3. Truncated supplemental suffix
	idx.Add("Photos from 2023", "IMG_0003.JPG.suppl.json", writeJSON("3.json", "IMG_0003.JPG"))
	// 4. HEIC photo sidecar reused by Live Photo MP4
	idx.Add("Photos from 2023", "IMG_0004.HEIC.json", writeJSON("4.json", "IMG_0004.HEIC"))

	cases := []string{
		"IMG_0001.JPG",
		"IMG_0001-edited.JPG",
		"IMG_0002(1).JPG",
		"IMG_0003.JPG",
		"IMG_0004.MP4",
	}
	for _, c := range cases {
		if _, ok := idx.FindSidecar("Photos from 2023", c); !ok {
			t.Errorf("failed to resolve sidecar for %s", c)
		}
	}
}

func TestEndToEndMultiPartUnpackDedupeAndRepair(t *testing.T) {
	vaultRoot := t.TempDir()
	cfg, err := config.InitVault(vaultRoot, false)
	if err != nil {
		t.Fatal(err)
	}

	srcDir := cfg.StagingTakeoutDir()
	photoBytes := []byte("fake-jpeg-binary-content-unique-12345")
	// 2024-07-15 12:00:00 UTC = 1721044800
	photoSidecar := []byte(`{
		"title": "beach.jpg",
		"description": "Summer trip",
		"photoTakenTime": {"timestamp": "1721044800"},
		"geoData": {"latitude": 41.9028, "longitude": 12.4964, "altitude": 21.0}
	}`)

	// Part 1 (zip): has the photo, a Drive doc, a Gmail mbox, Contacts vcf, Calendar ics
	createZip(t, filepath.Join(srcDir, "takeout-20261226T100000Z-001.zip"), map[string][]byte{
		"Takeout/Google Photos/Photos from 2024/beach.jpg": photoBytes,
		"Takeout/Drive/Taxes/2024.pdf":                     []byte("pdf-bytes"),
		"Takeout/Mail/All mail.mbox":                       []byte("From a@b.com Mon Jan 1 00:00:00 2024\nSubject: Hi\n\nBody\nFrom c@d.com Tue Jan 2 00:00:00 2024\nSubject: Two\n\nBody2\n"),
		"Takeout/Contacts/All Contacts.vcf":                []byte("BEGIN:VCARD\nFN:Alice\nEND:VCARD\nBEGIN:VCARD\nFN:Bob\nEND:VCARD\n"),
		"Takeout/Calendar/Primary.ics":                     []byte("BEGIN:VCALENDAR\nBEGIN:VEVENT\nSUMMARY:Dentist\nEND:VEVENT\nEND:VCALENDAR\n"),
	})

	// Part 2 (tar.gz): has the JSON sidecar (split across archives!) AND a duplicate copy of beach.jpg in an album!
	createTarGz(t, filepath.Join(srcDir, "takeout-20261226T100000Z-002.tar.gz"), map[string][]byte{
		"Takeout/Google Photos/Photos from 2024/beach.jpg.supplemental-metadata.json": photoSidecar,
		"Takeout/Google Photos/Holiday Album/beach.jpg":                               photoBytes, // duplicate!
	})

	var logBuf bytes.Buffer
	rep, err := Unpack(cfg, UnpackOptions{
		SourceDir:      srcDir,
		OrganizeByDate: true,
		WriteEXIF:      false,
		KeepSidecars:   false,
		DeleteArchives: true,
		Out:            &logBuf,
	})
	if err != nil {
		t.Fatalf("Unpack error: %v\nLog:\n%s", err, logBuf.String())
	}

	if rep.ArchivesProcessed != 2 {
		t.Errorf("expected 2 archives processed, got %d", rep.ArchivesProcessed)
	}
	if rep.ArchivesDeleted != 2 {
		t.Errorf("expected 2 archives deleted, got %d", rep.ArchivesDeleted)
	}
	if rep.DuplicatesSkipped != 1 {
		t.Errorf("expected 1 duplicate skipped, got %d", rep.DuplicatesSkipped)
	}
	if rep.PhotosRepaired != 1 {
		t.Errorf("expected 1 photo timestamp repaired, got %d", rep.PhotosRepaired)
	}
	if rep.Suite.MailMessages != 2 || rep.Suite.ContactsCount != 2 || rep.Suite.CalendarEvents != 1 {
		t.Errorf("unexpected suite stats: %+v", rep.Suite)
	}

	// Verify photo was organized into data/photos/2024/07/beach.jpg with repaired mtime!
	expectedPhoto := filepath.Join(cfg.PhotosDir(), "2024", "07", "beach.jpg")
	info, err := os.Stat(expectedPhoto)
	if err != nil {
		t.Fatalf("expected organized photo at %s: %v", expectedPhoto, err)
	}
	if info.ModTime().UTC().Unix() != 1721044800 {
		t.Errorf("expected mtime 1721044800, got %d", info.ModTime().UTC().Unix())
	}

	// Verify Drive file landed in data/drive/Taxes/2024.pdf
	if _, err := os.Stat(filepath.Join(cfg.DriveDir(), "Taxes", "2024.pdf")); err != nil {
		t.Errorf("expected Drive file to be routed cleanly: %v", err)
	}

	// Verify source archives were cleaned up after extraction
	entries, _ := os.ReadDir(srcDir)
	if len(entries) != 0 {
		t.Errorf("expected staging archives deleted, still found %d files", len(entries))
	}
}
