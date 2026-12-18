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
)

// State represents the execution status of a Seki order (matching standard Helper XML status strings).
type State string

const (
	StatePending       State = "Pending"
	StateRunning       State = "Running"
	StateFinishedOK    State = "FinishedOK"
	StateFinishedError State = "FinishedError"

	maxRetainedOrders = 500
)

// Order is a persisted order record.
type Order struct {
	ID           string    `json:"id"`
	Client       string    `json:"client"`
	Stream       string    `json:"stream"`
	OrderType    string    `json:"order_type"` // MasterRecordDownload, ParameterDownload, ParameterBackup, etc.
	File         string    `json:"file"`
	GID          int       `json:"gid"`
	DID          int       `json:"did"`
	State        State     `json:"state"`
	RecordsSent  int       `json:"records_sent"`
	RecordsTotal int       `json:"records_total"`
	ErrorMessage string    `json:"error_message,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
	StartedAt    time.Time `json:"started_at,omitempty"`
	FinishedAt   time.Time `json:"finished_at,omitempty"`
}

// Store persists Orders in an atomic JSON file.
type Store struct {
	path   string
	mu     sync.RWMutex
	orders map[string]Order
}

// NewStore opens or creates an order store at path.
func NewStore(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return nil, fmt.Errorf("create store dir: %w", err)
	}
	s := &Store{
		path:   path,
		orders: make(map[string]Order),
	}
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

// Get returns an Order by ID.
func (s *Store) Get(id string) (Order, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	o, ok := s.orders[id]
	return o, ok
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
		if !found || o.CreatedAt.After(best.CreatedAt) || (o.CreatedAt.Equal(best.CreatedAt) && o.ID > best.ID) {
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
	slices.SortFunc(out, func(a, b Order) int {
		if a.CreatedAt.After(b.CreatedAt) {
			return -1
		}
		if a.CreatedAt.Before(b.CreatedAt) {
			return 1
		}
		if a.ID > b.ID {
			return -1
		}
		if a.ID < b.ID {
			return 1
		}
		return 0
	})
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
		slices.SortFunc(list, func(a, b Order) int {
			if a.CreatedAt.After(b.CreatedAt) {
				return -1
			}
			if a.CreatedAt.Before(b.CreatedAt) {
				return 1
			}
			return strings.Compare(b.ID, a.ID)
		})
		for _, drop := range list[maxRetainedOrders:] {
			delete(s.orders, drop.ID)
		}
		list = list[:maxRetainedOrders]
	}
	raw, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(s.path, raw, 0o640)
}
