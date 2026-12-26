package takeout

import (
	"bufio"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/aterreno/offl1ne/internal/manifest"
)

// AnalyzeSuite scans extracted Mail (.mbox), Contacts (.vcf), and Calendar (.ics) directories
// using streaming line readers (safe for multi-gigabyte Gmail MBOX archives).
func AnalyzeSuite(mailDir, contactsDir, calendarDir string) (manifest.SuiteStats, error) {
	var stats manifest.SuiteStats

	if err := walkFiles(mailDir, ".mbox", func(path string) error {
		n, err := countPrefixLines(path, "From ")
		if err == nil {
			stats.MailMessages += n
		}
		return nil
	}); err != nil {
		return stats, err
	}

	if err := walkFiles(contactsDir, ".vcf", func(path string) error {
		n, err := countPrefixLines(path, "BEGIN:VCARD")
		if err == nil {
			stats.ContactsCount += n
		}
		return nil
	}); err != nil {
		return stats, err
	}

	if err := walkFiles(calendarDir, ".ics", func(path string) error {
		n, err := countPrefixLines(path, "BEGIN:VEVENT")
		if err == nil {
			stats.CalendarEvents += n
		}
		return nil
	}); err != nil {
		return stats, err
	}

	return stats, nil
}

func walkFiles(dir, ext string, fn func(path string) error) error {
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		return nil
	}
	return filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if strings.EqualFold(filepath.Ext(d.Name()), ext) {
			return fn(path)
		}
		return nil
	})
}

func countPrefixLines(path, prefix string) (int, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()

	// Use bufio.Reader instead of Scanner so arbitrarily long lines in MBOX attachments never fail.
	r := bufio.NewReaderSize(f, 256*1024)
	count := 0
	for {
		line, err := r.ReadString('\n')
		if strings.HasPrefix(line, prefix) {
			count++
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return count, err
		}
	}
	return count, nil
}
