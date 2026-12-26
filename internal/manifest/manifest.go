package manifest

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// ArchiveRecord tracks a processed Google Takeout archive so reruns are resumable.
type ArchiveRecord struct {
	Name          string    `json:"name"`
	SizeBytes     int64     `json:"size_bytes"`
	FilesExtracted int      `json:"files_extracted"`
	Duplicates    int       `json:"duplicates"`
	BytesSaved    int64     `json:"bytes_saved"`
	ProcessedAt   time.Time `json:"processed_at"`
	DeletedSource bool      `json:"deleted_source"`
}

// FileEntry tracks a deduplicated file by its SHA-256 hash.
type FileEntry struct {
	RelPath  string    `json:"rel_path"`
	Category string    `json:"category"`
	Size     int64     `json:"size"`
	AddedAt  time.Time `json:"added_at"`
}

// SuiteStats stores summary counts extracted from Mail/Contacts/Calendar archives.
type SuiteStats struct {
	MailMessages   int `json:"mail_messages"`
	ContactsCount  int `json:"contacts_count"`
	CalendarEvents int `json:"calendar_events"`
}

// Manifest persists extraction state, content hashes (for deduplication), and run history.
type Manifest struct {
	mu                sync.Mutex
	path              string
	UpdatedAt         time.Time                `json:"updated_at"`
	ProcessedArchives map[string]ArchiveRecord `json:"processed_archives"`
	Hashes            map[string]FileEntry     `json:"hashes"`
	DuplicatesSkipped int                      `json:"duplicates_skipped"`
	DuplicateBytes    int64                    `json:"duplicate_bytes"`
	LastDriveSync     *time.Time               `json:"last_drive_sync,omitempty"`
	Suite             SuiteStats               `json:"suite"`
}

// Load reads or initializes a manifest at path.
func Load(path string) (*Manifest, error) {
	m := &Manifest{
		path:              path,
		ProcessedArchives: make(map[string]ArchiveRecord),
		Hashes:            make(map[string]FileEntry),
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return m, nil
		}
		return nil, fmt.Errorf("read manifest: %w", err)
	}
	if err := json.Unmarshal(data, m); err != nil {
		return nil, fmt.Errorf("parse manifest: %w", err)
	}
	if m.ProcessedArchives == nil {
		m.ProcessedArchives = make(map[string]ArchiveRecord)
	}
	if m.Hashes == nil {
		m.Hashes = make(map[string]FileEntry)
	}
	return m, nil
}

// Save atomically persists the manifest to disk.
func (m *Manifest) Save() error {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.UpdatedAt = time.Now().UTC()
	if err := os.MkdirAll(filepath.Dir(m.path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp := m.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, m.path)
}

func (m *Manifest) IsArchiveProcessed(name string, size int64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.ProcessedArchives[name]
	return ok && rec.SizeBytes == size
}

func (m *Manifest) RecordArchive(rec ArchiveRecord) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ProcessedArchives[rec.Name] = rec
}

func (m *Manifest) HasHash(hash string) (FileEntry, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	entry, ok := m.Hashes[hash]
	return entry, ok
}

func (m *Manifest) RecordFile(hash string, entry FileEntry) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Hashes[hash] = entry
}

func (m *Manifest) RecordDuplicate(size int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.DuplicatesSkipped++
	m.DuplicateBytes += size
}

func (m *Manifest) UpdateRelPath(hash, newRelPath string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if entry, ok := m.Hashes[hash]; ok {
		entry.RelPath = newRelPath
		m.Hashes[hash] = entry
	}
}

func (m *Manifest) SetLastDriveSync(t time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	utc := t.UTC()
	m.LastDriveSync = &utc
}

func (m *Manifest) SetSuiteStats(s SuiteStats) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Suite = s
}
