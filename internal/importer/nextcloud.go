package importer

import (
	"bufio"
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aterreno/offl1ne/internal/config"
	"github.com/aterreno/offl1ne/internal/stack"
)

type NextcloudImportOptions struct {
	BaseURL  string
	Username string
	Password string
	Workers  int
	Out      io.Writer
}

type DAVImportSummary struct {
	Imported int
	Failed   int
	Targets  []string
}

func resolveNextcloudOpts(cfg *config.Config, opts NextcloudImportOptions) NextcloudImportOptions {
	if opts.Out == nil {
		opts.Out = os.Stdout
	}
	if opts.BaseURL == "" {
		opts.BaseURL = fmt.Sprintf("http://localhost:%d", cfg.Stack.NextcloudPort)
	}
	opts.BaseURL = strings.TrimRight(opts.BaseURL, "/")
	creds := stack.ReadCredentials(cfg)
	if opts.Username == "" {
		opts.Username = creds.NextcloudUser
	}
	if opts.Password == "" {
		opts.Password = creds.NextcloudPassword
	}
	if opts.Workers <= 0 {
		opts.Workers = 8
	}
	return opts
}

// ImportContacts imports Google Takeout vCard (.vcf) files into Nextcloud Contacts via CardDAV.
// Prefers "All Contacts.vcf" when present so label-subset exports don't create duplicates.
func ImportContacts(cfg *config.Config, srcDir string, opts NextcloudImportOptions) (*DAVImportSummary, error) {
	opts = resolveNextcloudOpts(cfg, opts)
	if srcDir == "" {
		srcDir = cfg.ContactsDir()
	}

	var vcfFiles []string
	var allContactsFile string
	_ = filepath.WalkDir(srcDir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if strings.EqualFold(filepath.Ext(d.Name()), ".vcf") {
			info, statErr := d.Info()
			if statErr == nil && info.Size() > 0 {
				if strings.EqualFold(d.Name(), "All Contacts.vcf") {
					allContactsFile = path
				}
				vcfFiles = append(vcfFiles, path)
			}
		}
		return nil
	})

	if allContactsFile != "" {
		vcfFiles = []string{allContactsFile}
		fmt.Fprintf(opts.Out, "Using superset %s (skipping label subsets to avoid duplicates)\n", allContactsFile)
	}
	if len(vcfFiles) == 0 {
		return &DAVImportSummary{}, fmt.Errorf("no non-empty .vcf files found in %s", srcDir)
	}

	var cards []string
	for _, f := range vcfFiles {
		parsed, err := splitBlocks(f, "BEGIN:VCARD", "END:VCARD")
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", f, err)
		}
		cards = append(cards, parsed...)
	}

	fmt.Fprintf(opts.Out, "Importing %d contacts into Nextcloud CardDAV...\n", len(cards))
	baseCol := fmt.Sprintf("%s/remote.php/dav/addressbooks/users/%s/contacts/", opts.BaseURL, url.PathEscape(opts.Username))

	sum := &DAVImportSummary{Targets: []string{"contacts"}}
	client := &http.Client{Timeout: 30 * time.Second}

	jobs := make(chan string, 128)
	var okCount, failCount atomic.Int64
	var wg sync.WaitGroup

	for w := 0; w < opts.Workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for card := range jobs {
				uid := extractOrHashUID(card, "offl1ne-card-")
				if !strings.Contains(card, "\nUID:") && !strings.Contains(card, "\r\nUID:") {
					card = strings.Replace(card, "END:VCARD", "UID:"+uid+"\r\nEND:VCARD", 1)
				}
				reqURL := baseCol + url.PathEscape(uid+".vcf")
				req, err := http.NewRequest(http.MethodPut, reqURL, strings.NewReader(card))
				if err != nil {
					failCount.Add(1)
					continue
				}
				req.SetBasicAuth(opts.Username, opts.Password)
				req.Header.Set("Content-Type", "text/vcard; charset=utf-8")
				resp, err := client.Do(req)
				if err != nil {
					failCount.Add(1)
					continue
				}
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
				if resp.StatusCode >= 200 && resp.StatusCode < 300 {
					n := okCount.Add(1)
					if n%200 == 0 || int(n) == len(cards) {
						fmt.Fprintf(opts.Out, "  Contacts imported: %d / %d\n", n, len(cards))
					}
				} else {
					failCount.Add(1)
				}
			}
		}()
	}

	for _, c := range cards {
		jobs <- c
	}
	close(jobs)
	wg.Wait()

	sum.Imported = int(okCount.Load())
	sum.Failed = int(failCount.Load())
	return sum, nil
}

var slugRegex = regexp.MustCompile(`[^a-z0-9]+`)

func calendarSlug(name string) string {
	s := strings.ToLower(strings.TrimSpace(name))
	s = slugRegex.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if s == "" {
		h := sha1.Sum([]byte(name))
		return "cal-" + hex.EncodeToString(h[:4])
	}
	return s
}

// ImportCalendars imports each Google Takeout .ics file as its own named calendar in Nextcloud CalDAV.
func ImportCalendars(cfg *config.Config, srcDir string, opts NextcloudImportOptions) (*DAVImportSummary, error) {
	opts = resolveNextcloudOpts(cfg, opts)
	if srcDir == "" {
		srcDir = cfg.CalendarDir()
	}

	var icsFiles []string
	_ = filepath.WalkDir(srcDir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if strings.EqualFold(filepath.Ext(d.Name()), ".ics") {
			if info, statErr := d.Info(); statErr == nil && info.Size() > 0 {
				icsFiles = append(icsFiles, path)
			}
		}
		return nil
	})
	if len(icsFiles) == 0 {
		return &DAVImportSummary{}, fmt.Errorf("no .ics files found in %s", srcDir)
	}

	client := &http.Client{Timeout: 30 * time.Second}
	sum := &DAVImportSummary{}

	for _, icsPath := range icsFiles {
		displayName := strings.TrimSuffix(filepath.Base(icsPath), filepath.Ext(icsPath))
		slug := calendarSlug(displayName)
		calURL := fmt.Sprintf("%s/remote.php/dav/calendars/%s/%s/", opts.BaseURL, url.PathEscape(opts.Username), url.PathEscape(slug))

		// Create calendar collection (idempotent; 405 Method Not Allowed means it already exists)
		mkBody := fmt.Sprintf(`<?xml version="1.0" encoding="utf-8" ?>
<C:mkcalendar xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav">
  <D:set><D:prop><D:displayname>%s</D:displayname></D:prop></D:set>
</C:mkcalendar>`, xmlEscape(displayName))
		mkReq, _ := http.NewRequest("MKCALENDAR", calURL, strings.NewReader(mkBody))
		mkReq.SetBasicAuth(opts.Username, opts.Password)
		mkReq.Header.Set("Content-Type", "application/xml; charset=utf-8")
		if mkResp, err := client.Do(mkReq); err == nil {
			_, _ = io.Copy(io.Discard, mkResp.Body)
			_ = mkResp.Body.Close()
		}

		tzBlocks, _ := splitBlocks(icsPath, "BEGIN:VTIMEZONE", "END:VTIMEZONE")
		tzJoined := strings.Join(tzBlocks, "\r\n")
		events, err := splitBlocks(icsPath, "BEGIN:VEVENT", "END:VEVENT")
		if err != nil {
			return sum, fmt.Errorf("parse %s: %w", icsPath, err)
		}

		fmt.Fprintf(opts.Out, "Importing calendar %q (%d events) -> /%s/...\n", displayName, len(events), slug)
		sum.Targets = append(sum.Targets, displayName)

		// Group recurring overrides sharing the same UID into one single VCALENDAR object (RFC 4791 requirement!)
		byUID := make(map[string][]string)
		var uidOrder []string
		for _, ev := range events {
			uid := extractOrHashUID(ev, "offl1ne-ev-")
			if _, exists := byUID[uid]; !exists {
				uidOrder = append(uidOrder, uid)
			}
			byUID[uid] = append(byUID[uid], ev)
		}

		type calJob struct {
			uid  string
			body string
		}
		jobs := make(chan calJob, 128)
		var okCount, failCount atomic.Int64
		var wg sync.WaitGroup

		for w := 0; w < opts.Workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for j := range jobs {
					reqURL := calURL + url.PathEscape(j.uid+".ics")
					req, err := http.NewRequest(http.MethodPut, reqURL, strings.NewReader(j.body))
					if err != nil {
						failCount.Add(1)
						continue
					}
					req.SetBasicAuth(opts.Username, opts.Password)
					req.Header.Set("Content-Type", "text/calendar; charset=utf-8")
					resp, err := client.Do(req)
					if err != nil {
						failCount.Add(1)
						continue
					}
					_, _ = io.Copy(io.Discard, resp.Body)
					_ = resp.Body.Close()
					if resp.StatusCode >= 200 && resp.StatusCode < 300 {
						n := okCount.Add(1)
						if n%500 == 0 || int(n) == len(uidOrder) {
							fmt.Fprintf(opts.Out, "  %s: %d / %d event series imported\n", displayName, n, len(uidOrder))
						}
					} else {
						failCount.Add(1)
					}
				}
			}()
		}

		for _, uid := range uidOrder {
			var b strings.Builder
			b.WriteString("BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//offl1ne//Takeout Import//EN\r\n")
			if tzJoined != "" {
				b.WriteString(tzJoined)
				b.WriteString("\r\n")
			}
			for _, ev := range byUID[uid] {
				b.WriteString(ev)
				b.WriteString("\r\n")
			}
			b.WriteString("END:VCALENDAR\r\n")
			jobs <- calJob{uid: uid, body: b.String()}
		}
		close(jobs)
		wg.Wait()

		sum.Imported += int(okCount.Load())
		sum.Failed += int(failCount.Load())
	}

	return sum, nil
}

func splitBlocks(path, startMarker, endMarker string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var blocks []string
	var cur bytes.Buffer
	inBlock := false

	r := bufio.NewReaderSize(f, 256*1024)
	for {
		line, err := r.ReadString('\n')
		trimmed := strings.TrimSpace(line)
		if trimmed == startMarker {
			cur.Reset()
			inBlock = true
		}
		if inBlock {
			cur.WriteString(line)
		}
		if trimmed == endMarker && inBlock {
			blocks = append(blocks, strings.TrimSpace(cur.String()))
			inBlock = false
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return blocks, err
		}
	}
	return blocks, nil
}

func extractOrHashUID(block, prefix string) string {
	for _, line := range strings.Split(block, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(strings.ToUpper(line), "UID:") {
			uid := strings.TrimSpace(line[4:])
			// Sanitize characters unsafe for DAV URL filenames
			uid = strings.ReplaceAll(uid, "/", "_")
			uid = strings.ReplaceAll(uid, "\\", "_")
			if uid != "" {
				return uid
			}
		}
	}
	h := sha1.Sum([]byte(block))
	return prefix + hex.EncodeToString(h[:8])
}

func xmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&apos;")
	return r.Replace(s)
}
