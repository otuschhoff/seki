package TimeAccess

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
	"strings"
	"sync"
	"time"

	"github.com/otuschhoff/seki/charset"
)

// LegacyBridgeACK16 is the exact 16-byte UTF-16BE "<ACK>\r\n\0" reply expected by terminal push client.
var LegacyBridgeACK16 = []byte{
	0x00, '<', 0x00, 'A', 0x00, 'C', 0x00, 'K', 0x00, '>', 0x00, '\r', 0x00, '\n', 0x00, 0x00,
}

const (
	netDialTimeout       = 5 * time.Second
	netIOTimeout         = 15 * time.Second
	netOrderPollInterval = 250 * time.Millisecond
)

// NetworkTransport talks to a standalone seki (or compatible external) instance
// using staged files in StagingDir, UTF-16BE XML over TCP :3001, and a UTF-16BE
// TCP :3005 server receiving live bookings.
type NetworkTransport struct {
	cfg    Config
	logger *slog.Logger

	mu     sync.Mutex
	ln     net.Listener
	cancel context.CancelFunc
	wg     sync.WaitGroup
	onBook BookingHandler
}

// NewNetworkTransport constructs a file+TCP Transport matching LegacyBridge's exact wire format.
func NewNetworkTransport(cfg Config, logger *slog.Logger) *NetworkTransport {
	if logger == nil {
		logger = slog.Default()
	}
	return &NetworkTransport{
		cfg:    cfg,
		logger: logger.With("transport", "network"),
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
func (t *NetworkTransport) Start(ctx context.Context, onBooking BookingHandler) error {
	if err := os.MkdirAll(t.cfg.StagingDir, 0o750); err != nil {
		return fmt.Errorf("create staging dir %q: %w", t.cfg.StagingDir, err)
	}
	t.mu.Lock()
	t.onBook = onBooking
	runCtx, cancel := context.WithCancel(ctx)
	t.cancel = cancel
	t.mu.Unlock()

	if strings.TrimSpace(t.cfg.BookingListen) == "" {
		return nil
	}
	ln, err := net.Listen("tcp", t.cfg.BookingListen)
	if err != nil {
		cancel()
		return fmt.Errorf("listen booking receiver %q: %w", t.cfg.BookingListen, err)
	}
	t.mu.Lock()
	t.ln = ln
	t.mu.Unlock()

	t.logger.Info("listening for Seki live bookings (UTF-16BE)", "addr", ln.Addr().String())
	t.wg.Add(1)
	go func() {
		defer t.wg.Done()
		t.acceptLoop(runCtx, ln)
	}()
	return nil
}

// Stop closes the TCP :3005 booking listener and waits for active connections to exit.
func (t *NetworkTransport) Stop(_ context.Context) error {
	t.mu.Lock()
	cancel := t.cancel
	ln := t.ln
	t.ln = nil
	t.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if ln != nil {
		_ = ln.Close()
	}
	t.wg.Wait()
	return nil
}

func (t *NetworkTransport) acceptLoop(ctx context.Context, ln net.Listener) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			t.logger.Warn("booking listener accept error", "err", err)
			continue
		}
		t.wg.Add(1)
		go func(c net.Conn) {
			defer t.wg.Done()
			t.handleBookingConn(ctx, c)
		}(conn)
	}
}

func (t *NetworkTransport) handleBookingConn(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	stopCancel := context.AfterFunc(ctx, func() {
		_ = conn.SetReadDeadline(time.Now())
	})
	defer stopCancel()

	r := bufio.NewReader(conn)
	for ctx.Err() == nil {
		line, err := readUTF16BELine(r)
		if err != nil {
			return
		}
		// Immediately ACK every frame with LegacyBridge's 16-byte UTF-16BE "<ACK>\r\n\0".
		_, _ = conn.Write(LegacyBridgeACK16)

		trimmed := strings.TrimRight(line, "\r\n\x00")
		if trimmed == "" || strings.Contains(trimmed, "<-c") || strings.Contains(trimmed, "0S7") {
			continue
		}
		if strings.Contains(trimmed, "<-e") {
			return
		}
		if t.onBook != nil {
			if err := t.onBook(ctx, trimmed); err != nil {
				t.logger.Error("booking handler error", "record", trimmed, "err", err)
			}
		}
	}
}

// ExecuteOrder stages p.Data to StagingDir (when present), submits WriteOrderDirect
// over UTF-16BE TCP :3001, and polls ReadOrderStatus until FinishedOK/FinishedError.
func (t *NetworkTransport) ExecuteOrder(ctx context.Context, p OrderPayload) (string, error) {
	filePath := ""
	if len(p.Data) > 0 && p.FileName != "" {
		filePath = filepath.Join(t.cfg.StagingDir, filepath.Base(p.FileName))
		if err := os.WriteFile(filePath, p.Data, 0o640); err != nil {
			return "", fmt.Errorf("stage file %q: %w", filePath, err)
		}
	}

	conn, err := (&net.Dialer{Timeout: netDialTimeout}).DialContext(ctx, "tcp", t.cfg.HelperAddr)
	if err != nil {
		return "", fmt.Errorf("dial Helper %q: %w", t.cfg.HelperAddr, err)
	}
	defer conn.Close()
	r := bufio.NewReader(conn)

	clientName := t.cfg.ClientName
	if clientName == "" {
		ans, err := t.sendHelperXML(conn, r, "<?xml version=\"1.0\"?>\r\n<HelperCommand Command=\"ReadClients\"/>\r\n")
		if err != nil {
			return "", err
		}
		if len(ans.Clients) == 0 {
			return "", errors.New("ReadClients returned no clients")
		}
		clientName = ans.Clients[0].ClientName
	}

	streams := t.cfg.Streams
	if len(streams) == 0 {
		ans, err := t.sendHelperXML(conn, r, fmt.Sprintf("<?xml version=\"1.0\"?>\r\n<HelperCommand Command=\"ReadStreams\" Client=%q/>\r\n", clientName))
		if err != nil {
			return "", err
		}
		for _, s := range ans.Streams {
			if !strings.HasPrefix(s.StreamName, "BCFT") {
				streams = append(streams, s.StreamName)
			}
		}
	}
	if len(streams) == 0 {
		return "", errors.New("no non-BCFT streams available")
	}

	gidStr, didStr := "*", "*"
	if p.GID >= 0 && p.DID >= 0 {
		gidStr = fmt.Sprintf("%d", p.GID)
		didStr = fmt.Sprintf("%d", p.DID)
	}

	lastStatus := ""
	for _, stream := range streams {
		if _, err := t.sendHelperXML(conn, r, fmt.Sprintf("<?xml version=\"1.0\"?>\r\n<HelperCommand Command=\"StartStream\" Client=%q Stream=%q/>\r\n", clientName, stream)); err != nil {
			return "", fmt.Errorf("StartStream %s: %w", stream, err)
		}
		writeCmd := fmt.Sprintf(
			"<?xml version=\"1.0\"?>\r\n<HelperCommand Command=\"WriteOrderDirect\" Client=%q Stream=%q>\r\n"+
				"<Order Command=%q Subcommand=%q Extension=%q Status=\"\" AlternativeID=\"*\" GID=%q DID=%q File=%q Data=\"\" Priority=\"2\" SchedulerActivated=\"N\" FTPEnabled=\"N\"/>\r\n"+
				"</HelperCommand>\r\n",
			clientName, stream, p.OrderType, p.Subcommand, p.Extension, gidStr, didStr, filePath,
		)
		ans, err := t.sendHelperXML(conn, r, writeCmd)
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
	_ = os.WriteFile(filepath.Join(t.cfg.StagingDir, "Fehler.dat"), []byte("Auftrag Beendet: "+lastStatus+"\r\n"), 0o640)
	return lastStatus, nil
}

func (t *NetworkTransport) pollOrderStatus(ctx context.Context, conn net.Conn, r *bufio.Reader, client, stream, orderID string) (string, error) {
	deadline := time.NewTimer(t.cfg.OrderPollTimeout.Std())
	defer deadline.Stop()
	ticker := time.NewTicker(netOrderPollInterval)
	defer ticker.Stop()

	req := fmt.Sprintf("<?xml version=\"1.0\"?>\r\n<HelperCommand Command=\"ReadOrderStatus\" Client=%q Stream=%q Section=%q/>\r\n", client, stream, orderID)
	for {
		ans, err := t.sendHelperXML(conn, r, req)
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

func (t *NetworkTransport) sendHelperXML(conn net.Conn, r *bufio.Reader, xmlReq string) (helperAnswer, error) {
	_ = conn.SetWriteDeadline(time.Now().Add(netIOTimeout))
	if _, err := conn.Write(charset.EncodeUTF16BE(xmlReq)); err != nil {
		return helperAnswer{}, fmt.Errorf("write HelperCommand: %w", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(netIOTimeout))
	line, err := readUTF16BELine(r)
	if err != nil {
		return helperAnswer{}, fmt.Errorf("read HelperAnswer: %w", err)
	}
	idx := strings.Index(line, "<HelperAnswer")
	if idx < 0 {
		return helperAnswer{}, fmt.Errorf("unexpected HelperAnswer: %q", line)
	}
	var ans helperAnswer
	if err := xml.Unmarshal([]byte(line[idx:]), &ans); err != nil {
		return helperAnswer{}, fmt.Errorf("parse HelperAnswer %q: %w", line, err)
	}
	return ans, nil
}

func readUTF16BELine(r *bufio.Reader) (string, error) {
	var raw []byte
	var pair [2]byte
	for {
		if _, err := io.ReadFull(r, pair[:]); err != nil {
			return "", err
		}
		if len(raw) == 0 && pair[0] == 0x00 && pair[1] == 0x00 {
			continue
		}
		raw = append(raw, pair[0], pair[1])
		if pair[0] == 0x00 && pair[1] == '\n' {
			return charset.DecodeUTF16BE(raw), nil
		}
	}
}
