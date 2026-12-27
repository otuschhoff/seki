package control

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
)

const (
	defaultEventHistoryCap = 256
	maxEventSubscribers    = 32
	eventSubBufSize        = 64
)

// Event represents one real-time daemon event/action streamed to `sekictl monitor`.
type Event struct {
	Seq       uint64         `json:"seq"`
	Timestamp time.Time      `json:"timestamp"`
	Level     string         `json:"level"`
	Component string         `json:"component,omitempty"`
	Message   string         `json:"message"`
	Attrs     map[string]any `json:"attrs,omitempty"`
}

// EventStreamOptions configures filtering and history replay for `GET /v1/events`.
type EventStreamOptions struct {
	History   int    // number of recent buffered events to replay before streaming live (0 = none)
	MinLevel  string // debug, info, warn, error (empty = info)
	Component string // optional component filter (case-insensitive substring match)
}

// EventHub is a thread-safe, non-blocking pub/sub hub with an O(1) bounded
// circular ring buffer of recent daemon events. Slow subscribers drop events
// rather than blocking sekid.
type EventHub struct {
	mu      sync.Mutex
	ring    []Event
	head    int // index of oldest entry when count == cap, or next write index when count < cap
	count   int
	cap     int
	nextSeq uint64
	subs    map[uint64]chan Event
	nextSub uint64
}

// NewEventHub creates an EventHub retaining up to historyCap recent events.
func NewEventHub(historyCap int) *EventHub {
	if historyCap <= 0 {
		historyCap = defaultEventHistoryCap
	}
	return &EventHub{
		ring: make([]Event, historyCap),
		cap:  historyCap,
		subs: make(map[uint64]chan Event),
	}
}

// Publish records ev in the O(1) circular ring buffer and fans it out non-blockingly to all subscribers.
func (h *EventHub) Publish(ev Event) {
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}
	if ev.Level == "" {
		ev.Level = "INFO"
	}

	h.mu.Lock()
	h.nextSeq++
	ev.Seq = h.nextSeq
	if h.count < h.cap {
		idx := (h.head + h.count) % h.cap
		h.ring[idx] = ev
		h.count++
	} else {
		h.ring[h.head] = ev
		h.head = (h.head + 1) % h.cap
	}
	for _, ch := range h.subs {
		select {
		case ch <- ev:
		default:
			// Slow monitor client; drop event instead of stalling daemon.
		}
	}
	h.mu.Unlock()
}

// Subscribe returns up to historyCount recent events, a live event channel, and an
// unsubscribe function. Returns an error if maxEventSubscribers is already reached.
func (h *EventHub) Subscribe(historyCount int) ([]Event, <-chan Event, func(), error) {
	h.mu.Lock()
	defer h.mu.Unlock()

	if len(h.subs) >= maxEventSubscribers {
		return nil, nil, nil, fmt.Errorf("max concurrent monitor subscribers (%d) reached", maxEventSubscribers)
	}

	var replay []Event
	if historyCount > 0 && h.count > 0 {
		n := min(historyCount, h.count)
		replay = make([]Event, n)
		start := (h.head + h.count - n) % h.cap
		for i := range n {
			replay[i] = h.ring[(start+i)%h.cap]
		}
	}

	h.nextSub++
	id := h.nextSub
	ch := make(chan Event, eventSubBufSize)
	h.subs[id] = ch

	var once sync.Once
	unsub := func() {
		once.Do(func() {
			h.mu.Lock()
			delete(h.subs, id)
			h.mu.Unlock()
		})
	}
	return replay, ch, unsub, nil
}

// LogHandler returns a [slog.Handler] that publishes every log record at or above
// minLevel into the EventHub so `sekictl monitor` observes all daemon actions.
func (h *EventHub) LogHandler(minLevel slog.Level) slog.Handler {
	return &eventLogHandler{
		hub:   h,
		level: minLevel,
	}
}

type eventLogHandler struct {
	hub   *EventHub
	level slog.Level
	attrs []slog.Attr
	group string
}

func (h *eventLogHandler) Enabled(_ context.Context, lvl slog.Level) bool {
	return lvl >= h.level
}

func joinEventAttrKey(prefix, key string) string {
	if prefix == "" {
		return key
	}
	if key == "" {
		return prefix
	}
	return prefix + "." + key
}

func eventAttrValue(v slog.Value) any {
	switch v.Kind() {
	case slog.KindString:
		return v.String()
	case slog.KindInt64:
		return v.Int64()
	case slog.KindUint64:
		return v.Uint64()
	case slog.KindBool:
		return v.Bool()
	case slog.KindFloat64:
		return v.Float64()
	case slog.KindDuration:
		return v.Duration().String()
	case slog.KindTime:
		return v.Time().UTC().Format(time.RFC3339)
	case slog.KindAny, slog.KindGroup, slog.KindLogValuer:
		return fmt.Sprint(v.Any())
	default:
		return fmt.Sprint(v.Any())
	}
}

func (h *eventLogHandler) Handle(_ context.Context, r slog.Record) error {
	ev := Event{
		Timestamp: r.Time.UTC(),
		Level:     r.Level.String(),
		Message:   r.Message,
	}
	var attrs map[string]any
	var addAttr func(prefix string, a slog.Attr)
	addAttr = func(prefix string, a slog.Attr) {
		if a.Equal(slog.Attr{}) {
			return
		}
		v := a.Value.Resolve()
		if v.Kind() == slog.KindGroup {
			nextPrefix := joinEventAttrKey(prefix, a.Key)
			for _, ga := range v.Group() {
				addAttr(nextPrefix, ga)
			}
			return
		}
		key := joinEventAttrKey(prefix, a.Key)
		if key == "component" && ev.Component == "" {
			ev.Component = v.String()
			return
		}
		if attrs == nil {
			attrs = make(map[string]any, len(h.attrs)+r.NumAttrs())
		}
		attrs[key] = eventAttrValue(v)
	}
	// Pre-attached h.attrs already carry any group prefix active when WithAttrs
	// was called, per log/slog.Handler semantics.
	for _, a := range h.attrs {
		addAttr("", a)
	}
	r.Attrs(func(a slog.Attr) bool {
		addAttr(h.group, a)
		return true
	})
	ev.Attrs = attrs
	h.hub.Publish(ev)
	return nil
}

func (h *eventLogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	cp := *h
	cp.attrs = make([]slog.Attr, len(h.attrs), len(h.attrs)+len(attrs))
	copy(cp.attrs, h.attrs)
	for _, a := range attrs {
		if h.group != "" && a.Key != "" {
			a.Key = joinEventAttrKey(h.group, a.Key)
		}
		cp.attrs = append(cp.attrs, a)
	}
	return &cp
}

func (h *eventLogHandler) WithGroup(name string) slog.Handler {
	cp := *h
	cp.group = joinEventAttrKey(cp.group, name)
	return &cp
}

const (
	eventLevelDebug = 0
	eventLevelInfo  = 1
	eventLevelWarn  = 2
	eventLevelError = 3
)

func eventLevelRank(level string) int {
	switch strings.ToUpper(strings.TrimSpace(level)) {
	case "DEBUG":
		return eventLevelDebug
	case "INFO", "":
		return eventLevelInfo
	case "WARN", "WARNING":
		return eventLevelWarn
	case "ERROR":
		return eventLevelError
	default:
		return eventLevelInfo
	}
}

func matchesEventFilter(ev Event, minRank int, component string) bool {
	if eventLevelRank(ev.Level) < minRank {
		return false
	}
	if component != "" && !strings.Contains(strings.ToLower(ev.Component), strings.ToLower(component)) {
		return false
	}
	return true
}
