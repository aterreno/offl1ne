package drive

import (
	"fmt"
	"slices"
	"testing"

	"github.com/aterreno/offl1ne/internal/config"
)

func TestBuildPullArgsUsesSafeCopyAndOpenFormats(t *testing.T) {
	cfg := config.DefaultConfig("/tmp/test-vault")
	args := BuildPullArgs(cfg, PullOptions{
		ExportFormats: "odt,ods,odp,pdf",
		SharedWithMe:  true,
		DryRun:        true,
	}, "/tmp/test-vault/state/logs/drive.log", "/tmp/sample.txt")

	if args[0] != "copy" {
		t.Fatalf("expected non-destructive rclone 'copy', got %q", args[0])
	}
	if !slices.Contains(args, "--drive-export-formats") || !slices.Contains(args, "odt,ods,odp,pdf") {
		t.Errorf("expected export formats in args: %v", args)
	}
	if !slices.Contains(args, "--drive-shared-with-me") {
		t.Errorf("expected --drive-shared-with-me in args: %v", args)
	}
	if !slices.Contains(args, "--files-from-raw") || !slices.Contains(args, "/tmp/sample.txt") {
		t.Errorf("expected --files-from-raw in args: %v", args)
	}

	// Default full Drive pull excludes /Takeout/** so raw Takeout zips stay out of data/drive
	rootArgs := BuildPullArgs(cfg, PullOptions{}, "", "")
	if !slices.Contains(rootArgs, "--exclude") || !slices.Contains(rootArgs, "/Takeout/**") {
		t.Errorf("expected /Takeout/** exclusion by default: %v", rootArgs)
	}

	// Takeout pull targets gdrive:Takeout -> staging/takeout with resilient retries
	tArgs := BuildTakeoutPullArgs(cfg, PullOptions{DryRun: true}, "")
	if tArgs[0] != "copy" || tArgs[1] != "gdrive:Takeout" {
		t.Errorf("unexpected takeout pull args: %v", tArgs)
	}
	if !slices.Contains(tArgs, "--dry-run") || !slices.Contains(tArgs, "*.zip") {
		t.Errorf("expected dry-run and zip include in takeout pull args: %v", tArgs)
	}
}

func TestSelectSampleByTypeCapsAtLimit(t *testing.T) {
	var entries []RemoteEntry
	// 35 PDFs
	for i := 1; i <= 35; i++ {
		entries = append(entries, RemoteEntry{
			Path:     fmt.Sprintf("docs/file-%02d.pdf", i),
			Name:     fmt.Sprintf("file-%02d.pdf", i),
			Size:     1000,
			MimeType: "application/pdf",
		})
	}
	// 25 Google Docs
	for i := 1; i <= 25; i++ {
		entries = append(entries, RemoteEntry{
			Path:     fmt.Sprintf("notes/doc-%02d.docx", i),
			Name:     fmt.Sprintf("doc-%02d.docx", i),
			Size:     -1,
			MimeType: "application/vnd.google-apps.document",
		})
	}
	// 7 JPGs
	for i := 1; i <= 7; i++ {
		entries = append(entries, RemoteEntry{
			Path:     fmt.Sprintf("pics/img-%02d.JPG", i),
			Name:     fmt.Sprintf("img-%02d.JPG", i),
			Size:     5000,
			MimeType: "image/jpeg",
		})
	}

	plan := SelectSampleByType(entries, 20)
	if plan.TotalFiles != 67 {
		t.Fatalf("expected 67 total files, got %d", plan.TotalFiles)
	}
	// 20 PDFs + 20 Google Docs + 7 JPGs = 47
	if len(plan.Selected) != 47 {
		t.Fatalf("expected 47 selected files, got %d", len(plan.Selected))
	}
	if len(plan.Buckets) != 3 {
		t.Fatalf("expected 3 file type buckets, got %d", len(plan.Buckets))
	}
	// Sorted descending by total count: .pdf (35), google-doc (25), .jpg (7)
	if plan.Buckets[0].Type != ".pdf" || plan.Buckets[0].SampleFiles != 20 {
		t.Errorf("unexpected first bucket: %+v", plan.Buckets[0])
	}
	if plan.Buckets[1].Type != "google-doc" || plan.Buckets[1].SampleFiles != 20 {
		t.Errorf("unexpected second bucket: %+v", plan.Buckets[1])
	}
	if plan.Buckets[2].Type != ".jpg" || plan.Buckets[2].SampleFiles != 7 {
		t.Errorf("unexpected third bucket: %+v", plan.Buckets[2])
	}
}
