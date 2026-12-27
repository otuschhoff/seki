package orders

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/otuschhoff/seki/internal/fsutil"
)

// State represents the execution status of a Seki order (matching standard Helper XML status strings).
type State string

const (
	// StatePending indicates the order is persisted and waiting in the worker queue.
	StatePending State = "Pending"
	// StateRunning indicates the worker is currently transmitting the order to terminals.
	StateRunning State = "Running"
	// StateFinishedOK indicates all targeted records were delivered and accepted.
	StateFinishedOK State = "FinishedOK"
	// StateFinishedError indicates one or more records failed or were NACKed.
	StateFinishedError State = "FinishedError"

	maxRetainedOrders = 500
)

// Order is a persisted order record.
type Order struct {
	ID           string    `json:"id"`
	Client       string    `json:"client"`
	Stream       string    `json:"stream"`
	OrderType    string    `json:"order_type"`           // MasterRecordDownload, ParameterDownload, DaylightSavingTime, etc.
	Subcommand   string    `json:"subcommand,omitempty"` // e.g. "SystemSeconds", "T0", "T1", "T2"
	File         string    `json:"file"`
	Data         []byte    `json:"-"` // optional in-memory payload; never serialized to orders.json
	GID          int       `json:"gid"`
	DID          int       `json:"did"`
	State        State     `json:"state"`
	RecordsSent  int       `json:"records_sent"`
	RecordsTotal int       `json:"records_total"`
	ErrorMessage string    `json:"error_message,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
	StartedAt    time.Time `json:"started_at,omitzero"`
	FinishedAt   time.Time `json:"finished_at,omitzero"`
}

// Store persists Orders in an atomic JSON file.
type Store struct {
	path   string
	mu     sync.RWMutex
	orders map[string]Order
}

// NewStore opens or creates an atomic JSON order store at path.
func NewStore(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), fsutil.DirPerm); err != nil {
		return nil, fmt.Errorf("create store dir: %w", err)
	}
	s := &Store{
		path:   path,
		orders: make(map[string]Order),
	}
	//nolint:gosec // G304: path is the configured local order store path
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return s, nil
		}
		return nil, fmt.Errorf("read order store %q: %w", path, err)
	}
	var list []Order
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &list); err != nil {
			return nil, fmt.Errorf("parse order store %q: %w", path, err)
		}
		for _, o := range list {
			s.orders[o.ID] = o
		}
	}
	return s, nil
}

// Put inserts or updates an Order and atomically flushes to disk.
func (s *Store) Put(o Order) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.orders[o.ID] = o
	return s.flushLocked()
}

// PutMemoryOnly updates an Order in memory without triggering a full-file fsync
// (used for transient Running state transitions between durable Pending and Finished states).
func (s *Store) PutMemoryOnly(o Order) {
	s.mu.Lock()
	s.orders[o.ID] = o
	s.mu.Unlock()
}

// Get returns an Order by ID.
func (s *Store) Get(id string) (Order, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	o, ok := s.orders[id]
	return o, ok
}

func compareOrdersDesc(a, b Order) int {
	if a.CreatedAt.After(b.CreatedAt) {
		return -1
	}
	if a.CreatedAt.Before(b.CreatedAt) {
		return 1
	}
	return strings.Compare(b.ID, a.ID)
}

// Latest returns the most recently created order for (client, stream).
func (s *Store) Latest(client, stream string) (Order, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var best Order
	found := false
	for _, o := range s.orders {
		if (client != "" && o.Client != client) || (stream != "" && o.Stream != stream) {
			continue
		}
		if !found || compareOrdersDesc(o, best) < 0 {
			best = o
			found = true
		}
	}
	return best, found
}

// List returns orders matching optional client/stream filters, newest first.
func (s *Store) List(client, stream string) []Order {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Order, 0, len(s.orders))
	for _, o := range s.orders {
		if (client != "" && o.Client != client) || (stream != "" && o.Stream != stream) {
			continue
		}
		out = append(out, o)
	}
	slices.SortFunc(out, compareOrdersDesc)
	return out
}

// Delete removes a single order by ID and flushes to disk.
func (s *Store) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.orders, id)
	return s.flushLocked()
}

// Clear removes all orders for (client, stream), implementing DeleteOrderFile.
func (s *Store) Clear(client, stream string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, o := range s.orders {
		if (client == "" || o.Client == client) && (stream == "" || o.Stream == stream) {
			delete(s.orders, id)
		}
	}
	return s.flushLocked()
}

func (s *Store) flushLocked() error {
	list := make([]Order, 0, len(s.orders))
	for _, o := range s.orders {
		list = append(list, o)
	}
	if len(list) > maxRetainedOrders {
		slices.SortFunc(list, compareOrdersDesc)
		for _, drop := range list[maxRetainedOrders:] {
			delete(s.orders, drop.ID)
		}
		list = list[:maxRetainedOrders]
	}
	raw, err := json.Marshal(list)
	if err != nil {
		return fmt.Errorf("marshal order store: %w", err)
	}
	if err := fsutil.AtomicWriteFile(s.path, raw, fsutil.FilePerm); err != nil {
		return fmt.Errorf("write order store %q: %w", s.path, err)
	}
	return nil
}
