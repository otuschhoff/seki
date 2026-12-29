package timeaccess

import (
	"bufio"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/otuschhoff/seki/charset"
	"github.com/otuschhoff/seki/internal/fsutil"
)

const (
	// bridgeACK16 is the exact 16-byte UTF-16BE "<ACK>\r\n\0" reply expected by terminal push client.
	bridgeACK16 = "\x00<\x00A\x00C\x00K\x00>\x00\r\x00\n\x00\x00"
	// bridgeNAK16 is the UTF-16BE "<NAK>\r\n\0" reply signaling a transient downstream error
	// so Seki retains the booking in its spool and retries.
	bridgeNAK16 = "\x00<\x00N\x00A\x00K\x00>\x00\r\x00\n\x00\x00"

	netDialTimeout        = 5 * time.Second
	netIOTimeout          = 15 * time.Second
	bookingReadTimeout    = 5 * time.Minute
	netOrderPollInterval  = 250 * time.Millisecond
	defaultOrderPollTO    = 30 * time.Second
	maxBookingConns       = 16
	maxUTF16LineBytes     = 64 * 1024
	maxLeadingNULs        = 4
	initBookingLineBufCap = 256
	rejectLogInterval     = 100
	handshakeMarker       = "<-c"
	disconnectMarker      = "<-e"
	statusKeepaliveMarker = "0S7"
	statusKeepaliveOffset = 2
)

// NetworkTransport talks to a standalone seki (or compatible external) instance
// using staged files in StagingDir, UTF-16BE XML over TCP :3001, and a UTF-16BE
// TCP :3005 server receiving live bookings.
type NetworkTransport struct {
	cfg    Config
	logger *slog.Logger

	mu            sync.Mutex
	started       bool
	ln            net.Listener
	sem           chan struct{}
	cancel        context.CancelFunc
	wg            sync.WaitGroup
	rejectedConns atomic.Uint64

	helperMu      sync.Mutex
	helperConn    net.Conn
	helperReader  *bufio.Reader
	helperAddr    string
	cachedClient  string
	cachedStreams []string
}

// NewNetworkTransport constructs a file+TCP Transport matching LegacyBridge's exact wire format.
func NewNetworkTransport(cfg Config, logger *slog.Logger) *NetworkTransport {
	if logger == nil {
		logger = slog.Default()
	}
	return &NetworkTransport{
		cfg:    cfg,
		logger: logger.With("transport", "network"),
		sem:    make(chan struct{}, maxBookingConns),
	}
}

// BookingAddr returns the bound TCP :3005 listener address (nil if not listening).
func (t *NetworkTransport) BookingAddr() net.Addr {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.ln == nil {
		return nil
	}
	return t.ln.Addr()
}

// Start creates StagingDir and starts the UTF-16BE TCP :3005 booking receiver if configured.
// Calling Start more than once while running is a safe no-op.
func (t *NetworkTransport) Start(ctx context.Context, onBooking BookingHandler) error {
	if err := os.MkdirAll(t.cfg.StagingDir, fsutil.DirPerm); err != nil {
		return fmt.Errorf("create staging dir %q: %w", t.cfg.StagingDir, err)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.started {
		return nil
	}
	runCtx, cancel := context.WithCancel(ctx)
	if strings.TrimSpace(t.cfg.BookingListen) == "" {
		t.cancel = cancel
		t.started = true
		return nil
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", t.cfg.BookingListen)
	if err != nil {
		cancel()
		return fmt.Errorf("listen booking receiver %q: %w", t.cfg.BookingListen, err)
	}
	t.cancel = cancel
	t.ln = ln
	t.started = true

	t.logger.InfoContext(ctx, "listening for Seki live bookings (UTF-16BE)", "addr", ln.Addr().String())
	// Register acceptLoop with t.wg while holding t.mu so concurrent Stop()
	// cannot race wg.Wait() against wg.Add(1).
	t.wg.Go(func() {
		t.acceptLoop(runCtx, ln, onBooking)
	})
	return nil
}

// Stop closes the TCP :3005 booking listener, pooled TCP :3001 Helper connection,
// and waits for active connections to exit. Safe to call multiple times.
func (t *NetworkTransport) Stop(_ context.Context) error {
	t.mu.Lock()
	cancel := t.cancel
	t.cancel = nil
	ln := t.ln
	t.ln = nil
	t.started = false
	t.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if ln != nil {
		_ = ln.Close()
	}
	t.closeHelperConn()
	t.wg.Wait()
	return nil
}

func (t *NetworkTransport) closeHelperConn() {
	t.helperMu.Lock()
	defer t.helperMu.Unlock()
	if t.helperConn != nil {
		_ = t.helperConn.Close()
		t.helperConn = nil
		t.helperReader = nil
	}
}

func (t *NetworkTransport) acceptLoop(ctx context.Context, ln net.Listener, onBook BookingHandler) {
	defer func() {
		if r := recover(); r != nil {
			t.logger.ErrorContext(ctx, "panic recovered in booking acceptLoop", "panic", r, "stack", string(debug.Stack()))
		}
	}()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			t.logger.WarnContext(ctx, "booking listener accept error", "err", err)
			continue
		}
		select {
		case t.sem <- struct{}{}:
		default:
			n := t.rejectedConns.Add(1)
			if n == 1 || n%rejectLogInterval == 0 {
				t.logger.WarnContext(ctx, "max concurrent booking connections reached; rejecting", "remote", conn.RemoteAddr().String(), "rejected_total", n)
			}
			_ = conn.Close()
			continue
		}
		t.wg.Go(func() {
			defer func() { <-t.sem }()
			t.handleBookingConn(ctx, conn, onBook)
		})
	}
}

func (t *NetworkTransport) writeBookingAck(conn net.Conn, frame string) error {
	_ = conn.SetWriteDeadline(time.Now().Add(netIOTimeout))
	if _, err := io.WriteString(conn, frame); err != nil {
		return fmt.Errorf("write booking frame: %w", err)
	}
	return nil
}

func isStatusKeepaliveFrame(trimmed string) bool {
	return len(trimmed) >= statusKeepaliveOffset+len(statusKeepaliveMarker) &&
		trimmed[statusKeepaliveOffset:statusKeepaliveOffset+len(statusKeepaliveMarker)] == statusKeepaliveMarker
}

// handleBookingLine processes one decoded UTF-16BE booking/control line and
// returns true if the connection should continue reading subsequent lines.
// Control frames ("<-c ...", "<-e", and "<2B-addr>0S7...") are matched
// positionally so real booking payloads containing those substrings are never
// silently dropped.
func (t *NetworkTransport) handleBookingLine(ctx context.Context, conn net.Conn, trimmed string, onBook BookingHandler) bool {
	if trimmed == "" || strings.HasPrefix(trimmed, handshakeMarker) || isStatusKeepaliveFrame(trimmed) {
		if err := t.writeBookingAck(conn, bridgeACK16); err != nil {
			t.logger.WarnContext(ctx, "booking handshake ACK write error", "remote", conn.RemoteAddr().String(), "err", err)
			return false
		}
		return true
	}
	if strings.HasPrefix(trimmed, disconnectMarker) {
		if err := t.writeBookingAck(conn, bridgeACK16); err != nil {
			t.logger.DebugContext(ctx, "booking disconnect ACK write error", "remote", conn.RemoteAddr().String(), "err", err)
		}
		return false
	}
	// Persist booking BEFORE sending <ACK> so a transient SQL failure causes Seki
	// to retain the swipe in its spool and retry instead of losing data.
	if onBook != nil {
		if err := onBook(ctx, trimmed); err != nil {
			t.logger.ErrorContext(ctx, "booking handler error; returning <NAK>",
				"prefix", safePrefix(trimmed, logPrefixRunes), "len", len(trimmed), "err", err)
			if werr := t.writeBookingAck(conn, bridgeNAK16); werr != nil {
				t.logger.WarnContext(ctx, "booking NAK write error", "remote", conn.RemoteAddr().String(), "err", werr)
			}
			return false
		}
	}
	if err := t.writeBookingAck(conn, bridgeACK16); err != nil {
		t.logger.WarnContext(ctx, "booking ACK write error", "remote", conn.RemoteAddr().String(), "err", err)
		return false
	}
	return true
}

func (t *NetworkTransport) handleBookingConn(ctx context.Context, conn net.Conn, onBook BookingHandler) {
	defer func() { _ = conn.Close() }()
	defer func() {
		if r := recover(); r != nil {
			t.logger.ErrorContext(ctx, "panic recovered in booking connection handler",
				"remote", conn.RemoteAddr().String(), "panic", r, "stack", string(debug.Stack()))
		}
	}()
	stopCancel := context.AfterFunc(ctx, func() {
		_ = conn.SetDeadline(time.Now())
	})
	defer stopCancel()

	r := bufio.NewReader(conn)
	lineBuf := make([]byte, 0, initBookingLineBufCap)
	for ctx.Err() == nil {
		_ = conn.SetReadDeadline(time.Now().Add(bookingReadTimeout))
		line, err := charset.ReadUTF16BELine(r, maxUTF16LineBytes, maxLeadingNULs, &lineBuf)
		if err != nil {
			if ctx.Err() == nil && !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
				t.logger.WarnContext(ctx, "booking connection read error", "remote", conn.RemoteAddr().String(), "err", err)
			}
			return
		}
		if !t.handleBookingLine(ctx, conn, strings.TrimRight(line, "\r\n\x00"), onBook) {
			return
		}
	}
}

type helperCmdXML struct {
	XMLName xml.Name        `xml:"HelperCommand"`
	Command string          `xml:"Command,attr"`
	Client  string          `xml:"Client,attr,omitempty"`
	Stream  string          `xml:"Stream,attr,omitempty"`
	Section string          `xml:"Section,attr,omitempty"`
	Order   *helperOrderXML `xml:"Order,omitempty"`
}

type helperOrderXML struct {
	Command            string `xml:"Command,attr"`
	Subcommand         string `xml:"Subcommand,attr"`
	Extension          string `xml:"Extension,attr"`
	Status             string `xml:"Status,attr"`
	AlternativeID      string `xml:"AlternativeID,attr"`
	GID                string `xml:"GID,attr"`
	DID                string `xml:"DID,attr"`
	File               string `xml:"File,attr"`
	Data               string `xml:"Data,attr"`
	Priority           string `xml:"Priority,attr"`
	SchedulerActivated string `xml:"SchedulerActivated,attr"`
	FTPEnabled         string `xml:"FTPEnabled,attr"`
}

func marshalHelperCmd(cmd helperCmdXML) (string, error) {
	b, err := xml.Marshal(cmd)
	if err != nil {
		return "", fmt.Errorf("marshal HelperCommand %s: %w", cmd.Command, err)
	}
	return "<?xml version=\"1.0\"?>\r\n" + string(b) + "\r\n", nil
}

// ExecuteOrder stages p.Data atomically to StagingDir (when present), submits WriteOrderDirect
// over a reused UTF-16BE TCP :3001 Helper connection using [xml.Marshal], and polls ReadOrderStatus
// until FinishedOK/FinishedError. Automatically redials once if a pooled connection was closed.
func (t *NetworkTransport) ExecuteOrder(ctx context.Context, p OrderPayload) (string, error) {
	filePath := ""
	if len(p.Data) > 0 && p.FileName != "" {
		filePath = filepath.Join(t.cfg.StagingDir, filepath.Base(p.FileName))
		if err := fsutil.AtomicWriteFile(filePath, p.Data, fsutil.FilePerm); err != nil {
			return "", fmt.Errorf("stage file %q: %w", filePath, err)
		}
	}

	t.helperMu.Lock()
	defer t.helperMu.Unlock()

	reused := t.helperConn != nil && t.helperAddr == t.cfg.HelperAddr
	status, err := t.executeOrderLocked(ctx, p, filePath)
	if err != nil && reused && ctx.Err() == nil {
		// Pooled TCP :3001 connection may have been closed by peer idle timeout; redial once.
		t.resetHelperConnLocked()
		status, err = t.executeOrderLocked(ctx, p, filePath)
	}
	if err != nil {
		t.resetHelperConnLocked()
		return status, err
	}
	fehlerPath := filepath.Join(t.cfg.StagingDir, "Fehler.dat")
	if err := fsutil.AtomicWriteFile(fehlerPath, []byte("Auftrag Beendet: "+status+"\r\n"), fsutil.FilePerm); err != nil {
		t.logger.WarnContext(ctx, "failed writing Fehler.dat status file", "path", fehlerPath, "err", err)
	}
	return status, nil
}

func (t *NetworkTransport) resetHelperConnLocked() {
	if t.helperConn != nil {
		_ = t.helperConn.Close()
		t.helperConn = nil
		t.helperReader = nil
	}
}

func (t *NetworkTransport) ensureHelperConnLocked(ctx context.Context) (net.Conn, *bufio.Reader, error) {
	if t.helperConn != nil && t.helperAddr == t.cfg.HelperAddr {
		return t.helperConn, t.helperReader, nil
	}
	t.resetHelperConnLocked()
	conn, err := (&net.Dialer{Timeout: netDialTimeout}).DialContext(ctx, "tcp", t.cfg.HelperAddr)
	if err != nil {
		return nil, nil, fmt.Errorf("dial Helper %q: %w", t.cfg.HelperAddr, err)
	}
	t.helperConn = conn
	t.helperReader = bufio.NewReader(conn)
	t.helperAddr = t.cfg.HelperAddr
	return t.helperConn, t.helperReader, nil
}

func (t *NetworkTransport) resolveHelperTargetLocked(ctx context.Context, conn net.Conn, r *bufio.Reader) (string, []string, error) {
	clientName := t.cfg.ClientName
	if clientName == "" {
		clientName = t.cachedClient
	}
	if clientName == "" {
		ans, err := t.sendHelperCmd(ctx, conn, r, helperCmdXML{Command: "ReadClients"})
		if err != nil {
			return "", nil, err
		}
		if len(ans.Clients) == 0 {
			return "", nil, errors.New("ReadClients returned no clients")
		}
		clientName = ans.Clients[0].ClientName
		t.cachedClient = clientName
	}

	streams := t.cfg.Streams
	if len(streams) == 0 {
		streams = t.cachedStreams
	}
	if len(streams) == 0 {
		ans, err := t.sendHelperCmd(ctx, conn, r, helperCmdXML{Command: "ReadStreams", Client: clientName})
		if err != nil {
			return "", nil, err
		}
		for _, s := range ans.Streams {
			if !strings.HasPrefix(s.StreamName, "BCFT") {
				streams = append(streams, s.StreamName)
			}
		}
		t.cachedStreams = streams
	}
	if len(streams) == 0 {
		return "", nil, errors.New("no non-BCFT streams available")
	}
	return clientName, streams, nil
}

func (t *NetworkTransport) executeOrderLocked(ctx context.Context, p OrderPayload, filePath string) (string, error) {
	conn, r, err := t.ensureHelperConnLocked(ctx)
	if err != nil {
		return "", err
	}
	clientName, streams, err := t.resolveHelperTargetLocked(ctx, conn, r)
	if err != nil {
		return "", err
	}

	gidStr, didStr := "*", "*"
	if p.GID >= 0 && p.DID >= 0 {
		gidStr = strconv.Itoa(p.GID)
		didStr = strconv.Itoa(p.DID)
	}

	lastStatus := ""
	for _, stream := range streams {
		if _, err := t.sendHelperCmd(ctx, conn, r, helperCmdXML{Command: "StartStream", Client: clientName, Stream: stream}); err != nil {
			return "", fmt.Errorf("StartStream %s: %w", stream, err)
		}
		ans, err := t.sendHelperCmd(ctx, conn, r, helperCmdXML{
			Command: "WriteOrderDirect",
			Client:  clientName,
			Stream:  stream,
			Order: &helperOrderXML{
				Command:            p.OrderType,
				Subcommand:         p.Subcommand,
				Extension:          p.Extension,
				Status:             "",
				AlternativeID:      "*",
				GID:                gidStr,
				DID:                didStr,
				File:               filePath,
				Data:               "",
				Priority:           "2",
				SchedulerActivated: "N",
				FTPEnabled:         "N",
			},
		})
		if err != nil {
			return "", fmt.Errorf("WriteOrderDirect %s/%s: %w", stream, p.OrderType, err)
		}
		if ans.Status != "ACK" || len(ans.Orders) == 0 {
			return "", fmt.Errorf("WriteOrderDirect NACK (%s): %s", ans.Status, strings.TrimSpace(ans.Message))
		}
		orderID := ans.Orders[0].SectionName
		status, err := t.pollOrderStatus(ctx, conn, r, clientName, stream, orderID)
		if err != nil {
			return status, err
		}
		lastStatus = status
	}
	return lastStatus, nil
}

func (t *NetworkTransport) pollOrderStatus(ctx context.Context, conn net.Conn, r *bufio.Reader, client, stream, orderID string) (string, error) {
	pollTO := t.cfg.OrderPollTimeout.Std()
	if pollTO <= 0 {
		pollTO = defaultOrderPollTO
	}
	deadline := time.NewTimer(pollTO)
	defer deadline.Stop()
	ticker := time.NewTicker(netOrderPollInterval)
	defer ticker.Stop()

	req := helperCmdXML{Command: "ReadOrderStatus", Client: client, Stream: stream, Section: orderID}
	for {
		ans, err := t.sendHelperCmd(ctx, conn, r, req)
		if err != nil {
			return "", err
		}
		if ans.Status == "ACK" && len(ans.Orders) > 0 {
			st := ans.Orders[0].Status
			if strings.HasPrefix(st, "Finish") {
				if st != "FinishedOK" {
					return st, fmt.Errorf("order %s finished with %s (%s)", orderID, st, ans.Orders[0].Error)
				}
				return st, nil
			}
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-deadline.C:
			return "", fmt.Errorf("order %s timed out waiting for Finish", orderID)
		case <-ticker.C:
		}
	}
}

type helperAnswer struct {
	Status  string `xml:"Status,attr"`
	Clients []struct {
		ClientName string `xml:"ClientName,attr"`
	} `xml:"Client"`
	Streams []struct {
		StreamName string `xml:"StreamName,attr"`
	} `xml:"Stream"`
	Orders []struct {
		SectionName string `xml:"SectionName,attr"`
		Status      string `xml:"Status,attr"`
		Error       string `xml:"Error,attr"`
	} `xml:"Order"`
	Message string `xml:",chardata"`
}

func (t *NetworkTransport) sendHelperCmd(ctx context.Context, conn net.Conn, r *bufio.Reader, cmd helperCmdXML) (helperAnswer, error) {
	xmlReq, err := marshalHelperCmd(cmd)
	if err != nil {
		return helperAnswer{}, fmt.Errorf("marshal HelperCommand %s: %w", cmd.Command, err)
	}
	stopCancel := context.AfterFunc(ctx, func() {
		_ = conn.SetDeadline(time.Now())
	})
	defer stopCancel()

	_ = conn.SetWriteDeadline(time.Now().Add(netIOTimeout))
	if _, err = conn.Write(charset.EncodeUTF16BE(xmlReq)); err != nil {
		return helperAnswer{}, fmt.Errorf("write HelperCommand: %w", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(netIOTimeout))
	line, err := charset.ReadUTF16BELine(r, maxUTF16LineBytes, maxLeadingNULs, nil)
	if err != nil {
		return helperAnswer{}, fmt.Errorf("read HelperAnswer: %w", err)
	}
	idx := strings.Index(line, "<HelperAnswer")
	if idx < 0 {
		return helperAnswer{}, fmt.Errorf("unexpected HelperAnswer: %q", line)
	}
	var ans helperAnswer
	dec := xml.NewDecoder(strings.NewReader(line[idx:]))
	dec.Entity = map[string]string{} // explicitly disable internal entity expansion
	if err := dec.Decode(&ans); err != nil {
		return helperAnswer{}, fmt.Errorf("parse HelperAnswer %q: %w", line, err)
	}
	return ans, nil
}
