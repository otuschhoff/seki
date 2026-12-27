package TimeAccess

import (
	"context"
	"strings"
	"sync"
)

// BadgeQueueItem represents one row in dbo.AUSWEISWARTESCHLANGE.
type BadgeQueueItem struct {
	CompanyID  int
	EmployeeNo int
}

// BadgeDirectoryEntry represents a badge-to-user mapping from TimeAccess
// (dbo.PERSONAL optionally enriched with dbo.WEBBENUTZER, dbo.FIRMEN,
// dbo.ZUTRITTSGRUPPEN, and Active Directory sAMAccountName).
type BadgeDirectoryEntry struct {
	BadgeID         string `json:"badge_id"`
	CompanyID       int    `json:"company_id"`
	CompanyName     string `json:"company_name,omitempty"`
	EmployeeNo      int    `json:"employee_no"`
	DisplayName     string `json:"display_name"`
	FirstName       string `json:"first_name,omitempty"`
	LoginName       string `json:"login_name,omitempty"`
	ADUsername      string `json:"ad_username,omitempty"`
	Email           string `json:"email,omitempty"`
	AccessGroup     string `json:"access_group,omitempty"`
	AccessGroupName string `json:"access_group_name,omitempty"`
	SequenceNo      string `json:"sequence_no,omitempty"`
	Active          bool   `json:"active"`
}

// AccessGroup models a row from TimeAccess dbo.ZUTRITTSGRUPPEN.
type AccessGroup struct {
	ID      int    `json:"id"`             // ZGLNR
	Code    string `json:"code,omitempty"` // ZGBEZGR
	Name    string `json:"name"`           // ZGNAME
	Deleted bool   `json:"deleted"`        // ZGLKZ <> 0
}

// BadgeDirectoryLoader is optionally implemented by Store backends that expose
// full badge-to-user directory inspection.
type BadgeDirectoryLoader interface {
	LoadBadgeDirectory(ctx context.Context) ([]BadgeDirectoryEntry, error)
}

// AccessGroupLoader is optionally implemented by Store backends that expose
// full access-group definitions from dbo.ZUTRITTSGRUPPEN.
type AccessGroupLoader interface {
	LoadAccessGroups(ctx context.Context) ([]AccessGroup, error)
}

// Store abstracts all SQL Server operations against TimeAccess so the
// bridge can run against live SQL Server (MSSQLStore) or in-memory (MemoryStore) for tests.
//
//nolint:interfacebloat // cohesive SQL persistence boundary for TimeAccess
type Store interface {
	LoadActiveTerminals(ctx context.Context) ([]Terminal, error)
	LoadActiveEmployees(ctx context.Context, filter []BadgeQueueItem) ([]Employee, error)
	LoadAccessRules(ctx context.Context) ([]AccessRule, error)
	PopBadgeQueue(ctx context.Context) ([]BadgeQueueItem, error)
	PollAndClearFlag(ctx context.Context, flnr int) (bool, error)
	InsertBooking(ctx context.Context, b ParsedBooking) error
	WriteEvent(ctx context.Context, level int, msg string) error
	Close() error
}

// Pinger is optionally implemented by Store backends that support health checks.
type Pinger interface {
	Ping(ctx context.Context) error
}

// MemoryStore is a thread-safe in-memory Store implementation for unit/integration tests.
type MemoryStore struct {
	mu           sync.Mutex
	Terminals    []Terminal
	Employees    []Employee
	AccessGroups []AccessGroup
	AccessRules  []AccessRule
	BadgeQueue   []BadgeQueueItem
	Flags        map[int]bool
	Bookings     []ParsedBooking
	Events       []string
	InsertErr    error // optional injected error to test fallback spooling
	PingErr      error // optional injected error to test DB health checks
}

// Ping returns PingErr (nil when healthy).
func (m *MemoryStore) Ping(_ context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.PingErr
}

// NewMemoryStore initializes an empty MemoryStore.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		Flags: make(map[int]bool),
	}
}

// LoadActiveTerminals returns all active terminals from the in-memory fixture.
func (m *MemoryStore) LoadActiveTerminals(_ context.Context) ([]Terminal, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Terminal, 0, len(m.Terminals))
	for _, t := range m.Terminals {
		if t.Active {
			out = append(out, t)
		}
	}
	return out, nil
}

// LoadActiveEmployees returns all (or filtered) employees from the in-memory fixture.
func (m *MemoryStore) LoadActiveEmployees(_ context.Context, filter []BadgeQueueItem) ([]Employee, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(filter) == 0 {
		out := make([]Employee, len(m.Employees))
		copy(out, m.Employees)
		return out, nil
	}
	want := make(map[BadgeQueueItem]struct{}, len(filter))
	for _, f := range filter {
		want[f] = struct{}{}
	}
	var out []Employee
	for _, e := range m.Employees {
		if _, ok := want[BadgeQueueItem{CompanyID: e.CompanyID, EmployeeNo: e.EmployeeNo}]; ok {
			out = append(out, e)
		}
	}
	return out, nil
}

// LoadBadgeDirectory returns badge-to-user mappings from the in-memory Employees slice.
func (m *MemoryStore) LoadBadgeDirectory(_ context.Context) ([]BadgeDirectoryEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return employeesToBadgeDirectory(m.Employees), nil
}

func employeesToBadgeDirectory(emps []Employee) []BadgeDirectoryEntry {
	out := make([]BadgeDirectoryEntry, 0, len(emps))
	for _, e := range emps {
		out = append(out, BadgeDirectoryEntry{
			BadgeID:     strings.TrimSpace(e.BadgeID),
			CompanyID:   e.CompanyID,
			EmployeeNo:  e.EmployeeNo,
			DisplayName: e.DisplayName,
			AccessGroup: e.AccessGroup,
			SequenceNo:  e.SequenceNo,
			Active:      e.Active && !e.DeletedBadge,
		})
	}
	return out
}

// LoadAccessRules returns a copy of the in-memory access rules.
func (m *MemoryStore) LoadAccessRules(_ context.Context) ([]AccessRule, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]AccessRule, len(m.AccessRules))
	copy(out, m.AccessRules)
	return out, nil
}

// LoadAccessGroups returns a copy of the in-memory access groups.
func (m *MemoryStore) LoadAccessGroups(_ context.Context) ([]AccessGroup, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]AccessGroup, len(m.AccessGroups))
	copy(out, m.AccessGroups)
	return out, nil
}

// PopBadgeQueue drains and returns queued badge-sync items.
func (m *MemoryStore) PopBadgeQueue(_ context.Context) ([]BadgeQueueItem, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.BadgeQueue) == 0 {
		return nil, nil
	}
	out := make([]BadgeQueueItem, len(m.BadgeQueue))
	copy(out, m.BadgeQueue)
	m.BadgeQueue = nil
	return out, nil
}

// PollAndClearFlag atomically clears flag flnr and reports whether it was set.
func (m *MemoryStore) PollAndClearFlag(_ context.Context, flnr int) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.Flags[flnr] {
		return false, nil
	}
	m.Flags[flnr] = false
	return true, nil
}

// InsertBooking appends b to Bookings or returns InsertErr if configured.
func (m *MemoryStore) InsertBooking(_ context.Context, b ParsedBooking) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.InsertErr != nil {
		return m.InsertErr
	}
	m.Bookings = append(m.Bookings, b)
	return nil
}

// WriteEvent appends msg to the in-memory Events log.
func (m *MemoryStore) WriteEvent(_ context.Context, _ int, msg string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Events = append(m.Events, msg)
	return nil
}

// Close is a no-op for MemoryStore.
func (m *MemoryStore) Close() error { return nil }

// RecordedBookings returns a snapshot of all inserted bookings.
func (m *MemoryStore) RecordedBookings() []ParsedBooking {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]ParsedBooking, len(m.Bookings))
	copy(out, m.Bookings)
	return out
}
