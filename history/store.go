// Package history runs workflows with a local, crash-recoverable journal.
// Use a private directory on a filesystem supporting advisory locks and
// atomic rename. Checkpoints may contain sensitive component and input data.
package history

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/gofrs/flock"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/flow"
	"github.com/thanksloving/starriver/internal/core"
)

const (
	// Running includes processes that exited before writing a final outcome.
	Running starriver.PipelineStatus = "running"
	// Interrupted marks such a session when a later process takes it over.
	Interrupted   starriver.PipelineStatus = "interrupted"
	formatVersion                          = 1
)

var (
	ErrExists       = errors.New("run already exists")
	ErrBusy         = errors.New("run is in use")
	ErrNotResumable = errors.New("run is already terminal")
	validID         = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,95}$`)
)

// Store is safe to share between callers and processes.
type Store struct{ dir string }

// Summary is the latest state of a run, across all resumptions.
type Summary struct {
	ID        string                   `json:"id"`
	Pipeline  string                   `json:"pipeline"`
	Status    starriver.PipelineStatus `json:"status"`
	CreatedAt time.Time                `json:"created_at"`
	UpdatedAt time.Time                `json:"updated_at"`
}

type Session struct {
	StartedAt time.Time `json:"started_at"`
	// Interrupted sessions have no known end time.
	FinishedAt *time.Time               `json:"finished_at,omitempty"`
	Status     starriver.PipelineStatus `json:"status"`
}

// Record contains committed results and execution events, without the
// private checkpoint used by Resume. JSON numbers retain their precision.
type Record struct {
	Summary
	State    map[string]starriver.TaskStatus `json:"state"`
	Data     map[string]any                  `json:"data,omitempty"`
	Error    string                          `json:"error,omitempty"`
	Sessions []Session                       `json:"sessions"`
	Events   []starriver.Event               `json:"events"`
}

type entry struct {
	original json.RawMessage
	Loops    map[string]string `json:"loops,omitempty"`
	Children core.Children     `json:"children,omitempty"`
	Record
	Version  int             `json:"version"`
	Snapshot json.RawMessage `json:"snapshot,omitempty"`
}

// Open creates dir if needed. No files are held open between calls.
func Open(dir string) (*Store, error) {
	if dir == "" {
		return nil, errors.New("history directory is required")
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	return &Store{dir: dir}, nil
}

func (s *Store) path(id string) (string, error) {
	if !validID.MatchString(id) {
		return "", fmt.Errorf("invalid run ID %q", id)
	}
	return filepath.Join(s.dir, "run-"+id+".json"), nil
}

func (s *Store) lock(id string) (*flock.Flock, error) {
	path, err := s.path(id)
	if err != nil {
		return nil, err
	}
	l := flock.New(path+".lock", flock.SetPermissions(0600))
	owned, err := l.TryLock()
	if err != nil {
		return nil, err
	}
	if !owned {
		return nil, fmt.Errorf("%w: %s", ErrBusy, id)
	}
	return l, nil
}

// Get reads one committed revision even while its runner is active.
func (s *Store) Get(id string) (Record, error) {
	e, err := s.read(id)
	if err != nil {
		return Record{}, err
	}
	return e.Record, nil
}

func (s *Store) read(id string) (*entry, error) {
	path, err := s.path(id)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var e entry
	decoder := json.NewDecoder(bytes.NewReader(b))
	decoder.UseNumber()
	if err := decoder.Decode(&e); err != nil {
		return nil, fmt.Errorf("%w: read run %q: %w", flow.ErrCheckpoint, id, err)
	}
	if decoder.Decode(new(any)) != io.EOF || e.Version != formatVersion || e.ID != id || len(e.Sessions) == 0 || e.Sessions[len(e.Sessions)-1].Status != e.Status {
		return nil, fmt.Errorf("%w: invalid history for run %q", flow.ErrCheckpoint, id)
	}
	switch e.Status {
	case Running, starriver.PipelineStatusBlocked:
		if len(e.Snapshot) == 0 {
			return nil, fmt.Errorf("%w: missing snapshot for %q", flow.ErrCheckpoint, id)
		}
	case starriver.PipelineStatusSuccess, starriver.PipelineStatusFailure:
	default:
		return nil, fmt.Errorf("%w: unknown run status %q", flow.ErrCheckpoint, e.Status)
	}
	e.original = b
	return &e, nil
}

// List returns the most recently updated runs first. Temporary files and
// lock files never appear in the result.
func (s *Store) List() ([]Summary, error) {
	files, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, err
	}
	list := make([]Summary, 0)
	for _, f := range files {
		name := f.Name()
		if !f.Type().IsRegular() || !strings.HasPrefix(name, "run-") || !strings.HasSuffix(name, ".json") {
			continue
		}
		id := strings.TrimSuffix(strings.TrimPrefix(name, "run-"), ".json")
		e, err := s.read(id)
		if err != nil {
			return nil, err
		}
		list = append(list, e.Summary)
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].UpdatedAt.After(list[j].UpdatedAt) })
	return list, nil
}

func (s *Store) save(e *entry) error {
	path, err := s.path(e.ID)
	if err != nil {
		return err
	}
	e.UpdatedAt = time.Now().UTC()
	return writeAtomic(path, e)
}

// Sync the complete revision before replacing its predecessor. The lock is
// on a separate, stable inode so a rename cannot release another writer.
func writeAtomic(path string, e any) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".starriver-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(e)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		return nil
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
