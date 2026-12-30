package helperxml

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/otuschhoff/seki/charset"
)

const (
	maxFrameBytes       = 64 * 1024
	maxConcurrentConns  = 16
	connReadTimeout     = 30 * time.Second
	connWriteTimeout    = 10 * time.Second
	connReadBufSize     = 4096
	rejectLogInterval   = 100
	utf16BytesPerUnit   = 2
	utf16ASCIIHiByte    = 0x00
	utf16BOMHi          = 0xFE
	utf16BOMLo          = 0xFF
	initialLineBufCap   = 256
	initialRespBufCap   = 512
	maxPooledRespBufCap = 64 << 10

	helperCmdOpenTag  = "<HelperCommand"
	helperCmdCloseTag = "</HelperCommand>"
	frameTooLargeNACK = xmlHeader + `<HelperAnswer Status="NACK">frame too large</HelperAnswer>`
)

var (
	// ErrServerStarted is returned if [Server.Start] is called more than once.
	ErrServerStarted = errors.New("helperxml: server already started")
	// ErrServerStopped is returned if [Server.Start] is called after [Server.Stop].
	ErrServerStopped = errors.New("helperxml: server already stopped")

	errFrameTooLarge = errors.New("helperxml frame exceeded limit")
)

// AuditHook receives every Helper XML TCP :3001 rx/tx frame (and rejected peers).
type AuditHook func(dir, peer, command, status string, dur time.Duration, file, payload string, opErr error)

// Server listens on TCP :3001 and serves Helper XML commands.
type Server struct {
	listenAddr string
	handler    *Handler
	logger     *slog.Logger

	mu            sync.RWMutex
	ln            net.Listener
	cancel        context.CancelFunc
	started       bool
	allowedPeers  map[netip.Addr]struct{}
	auditHook     atomic.Pointer[AuditHook]
	sem           chan struct{}
	respPool      sync.Pool
	wg            sync.WaitGroup
	stopped       atomic.Bool
	rejectedConns atomic.Uint64
}

// SetAllowedPeers restricts incoming Helper XML TCP connections to the given
// remote IP addresses (empty slice allows all peers).
func (s *Server) SetAllowedPeers(ips []netip.Addr) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(ips) == 0 {
		s.allowedPeers = nil
		return
	}
	m := make(map[netip.Addr]struct{}, len(ips))
	for _, ip := range ips {
		if ip.IsValid() {
			m[ip.Unmap()] = struct{}{}
		}
	}
	s.allowedPeers = m
}

// SetAuditHook installs or clears the callback invoked for every Helper XML
// command/response and rejected connection.
func (s *Server) SetAuditHook(fn AuditHook) {
	if fn == nil {
		s.auditHook.Store(nil)
		return
	}
	s.auditHook.Store(&fn)
}

func (s *Server) emitAudit(dir, peer, command, status string, dur time.Duration, file, payload string, opErr error) {
	if ptr := s.auditHook.Load(); ptr != nil && *ptr != nil {
		(*ptr)(dir, peer, command, status, dur, file, payload, opErr)
	}
}

func (s *Server) isPeerAllowed(remote net.Addr) bool {
	s.mu.RLock()
	allowed := s.allowedPeers
	s.mu.RUnlock()
	if len(allowed) == 0 {
		return true
	}
	tcpAddr, ok := remote.(*net.TCPAddr)
	if !ok {
		return false
	}
	ip, ok := netip.AddrFromSlice(tcpAddr.IP)
	if !ok {
		return false
	}
	_, found := allowed[ip.Unmap()]
	return found
}

// NewServer creates a Helper XML TCP server wired to streams and ord.
// If logger is nil, [slog.Default] is used.
func NewServer(listenAddr string, streams StreamController, ord OrderController, logger *slog.Logger) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	return &Server{
		listenAddr: listenAddr,
		handler:    NewHandler(streams, ord, logger),
		logger:     logger.With("component", "helperxml"),
		sem:        make(chan struct{}, maxConcurrentConns),
		respPool: sync.Pool{
			New: func() any {
				b := make([]byte, 0, initialRespBufCap)
				return &b
			},
		},
	}
}

// Start binds the TCP listener and begins accepting LegacyBridge connections.
// Calling Start more than once returns [ErrServerStarted]; calling Start after
// [Server.Stop] returns [ErrServerStopped].
func (s *Server) Start(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped.Load() {
		return ErrServerStopped
	}
	if s.started {
		return ErrServerStarted
	}

	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", s.listenAddr)
	if err != nil {
		return fmt.Errorf("listen helperxml %q: %w", s.listenAddr, err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	s.ln = ln
	s.cancel = cancel
	s.started = true

	s.wg.Go(func() {
		s.acceptLoop(runCtx)
	})
	if tcpAddr, ok := ln.Addr().(*net.TCPAddr); ok && !tcpAddr.IP.IsLoopback() {
		if len(s.allowedPeers) > 0 {
			s.logger.InfoContext(ctx, "helper XML server bound to non-loopback address with peer IP allowlist", "addr", ln.Addr().String(), "allowed_peers", len(s.allowedPeers))
		} else {
			s.logger.WarnContext(ctx, "helper XML server bound to non-loopback address without authentication", "addr", ln.Addr().String())
		}
	}
	s.logger.InfoContext(ctx, "helper XML server listening", "addr", ln.Addr().String())
	return nil
}

// Addr returns the bound TCP address, or nil if the server has not started.
func (s *Server) Addr() net.Addr {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.ln == nil {
		return nil
	}
	return s.ln.Addr()
}

// Stop closes the listener and waits for active client handlers to drain.
// Calling Stop multiple times is safe and idempotent.
func (s *Server) Stop() error {
	if !s.stopped.CompareAndSwap(false, true) {
		return nil
	}
	s.mu.Lock()
	cancel := s.cancel
	ln := s.ln
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	var err error
	if ln != nil {
		err = ln.Close()
	}
	s.wg.Wait()
	return err
}

func (s *Server) acceptLoop(ctx context.Context) {
	defer func() {
		if r := recover(); r != nil {
			s.logger.ErrorContext(ctx, "panic recovered in helperxml acceptLoop", "panic", r, "stack", string(debug.Stack()))
		}
	}()
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			s.logger.ErrorContext(ctx, "accept failed", "err", err)
			continue
		}
		if !s.isPeerAllowed(conn.RemoteAddr()) {
			peer := conn.RemoteAddr().String()
			s.logger.WarnContext(ctx, "rejected helperxml connection from non-allowlisted peer", "remote", peer)
			s.emitAudit("rx", peer, "connect", "REJECTED", 0, "", "", errors.New("peer IP not in helper_allowed_ips"))
			_ = conn.Close()
			continue
		}
		select {
		case s.sem <- struct{}{}:
		default:
			n := s.rejectedConns.Add(1)
			if n == 1 || n%rejectLogInterval == 0 {
				s.logger.WarnContext(ctx, "max concurrent helperxml connections reached; rejecting",
					"remote", conn.RemoteAddr().String(), "rejected_total", n)
			}
			_ = conn.Close()
			continue
		}
		s.wg.Go(func() {
			defer func() { <-s.sem }()
			s.handleConn(ctx, conn)
		})
	}
}

func (s *Server) handleConn(ctx context.Context, conn net.Conn) {
	defer func() { _ = conn.Close() }()
	defer func() {
		if r := recover(); r != nil {
			s.logger.ErrorContext(ctx, "panic recovered in helperxml handleConn",
				"remote", conn.RemoteAddr().String(), "panic", r, "stack", string(debug.Stack()))
		}
	}()
	// Cancel both blocked reads and stalled writes immediately on Stop().
	stopCancel := context.AfterFunc(ctx, func() {
		_ = conn.SetDeadline(time.Now())
	})
	defer stopCancel()

	// Wrap conn in a LimitedReader reset per frame so even a single line without '\n'
	// can never allocate more than maxFrameBytes+1 bytes (2× for UTF-16BE + optional BOM).
	lr := &io.LimitedReader{R: conn, N: maxFrameBytes*utf16BytesPerUnit + utf16BytesPerUnit}
	reader := bufio.NewReaderSize(lr, connReadBufSize)

	_ = conn.SetReadDeadline(time.Now().Add(connReadTimeout))
	utf16be := detectUTF16BE(reader)
	frameLimit := int64(maxFrameBytes)
	if utf16be {
		frameLimit = maxFrameBytes * utf16BytesPerUnit
	}
	lr.N = max(frameLimit+1-int64(reader.Buffered()), 0)

	var buf bytes.Buffer
	var lineRaw []byte
	if utf16be {
		lineRaw = make([]byte, 0, initialLineBufCap)
	}

	for ctx.Err() == nil {
		_ = conn.SetReadDeadline(time.Now().Add(connReadTimeout))
		line, err := readHelperLine(reader, utf16be, maxFrameBytes, &lineRaw)
		if errors.Is(err, errFrameTooLarge) || buf.Len()+len(line) > maxFrameBytes {
			s.logger.WarnContext(ctx, "helperxml frame exceeded limit; closing connection",
				"remote", conn.RemoteAddr().String(), "limit", maxFrameBytes)
			_ = s.writeResponse(conn, frameTooLargeNACK, utf16be)
			return
		}
		buf.WriteString(line)

		if err != nil {
			s.handleConnReadErr(ctx, conn, lr, &buf, utf16be, err)
			return
		}
		if !isCompleteHelperFrame(buf.Bytes()) {
			continue
		}
		if err := s.flushFrame(ctx, conn, &buf, utf16be); err != nil {
			return
		}
		// Account for any bytes already prefetched by bufio.Reader for the next frame.
		lr.N = max(frameLimit+1-int64(reader.Buffered()), 1)
	}
}

// detectUTF16BE auto-detects UTF-16 Big-Endian framing on the first 2 bytes of a
// connection: LegacyBridge sends XML using .NET Encoding.BigEndianUnicode (starts
// with 0x00 followed by '<' or XML whitespace, or a UTF-16BE BOM 0xFE 0xFF).
func detectUTF16BE(reader *bufio.Reader) bool {
	peek, err := reader.Peek(utf16BytesPerUnit)
	if err != nil {
		return false
	}
	if peek[0] == utf16BOMHi && peek[1] == utf16BOMLo {
		_, _ = reader.Discard(utf16BytesPerUnit)
		return true
	}
	if peek[0] != utf16ASCIIHiByte {
		return false
	}
	switch peek[1] {
	case '<', ' ', '\t', '\r', '\n':
		return true
	default:
		return false
	}
}

func (s *Server) handleConnReadErr(
	ctx context.Context,
	conn net.Conn,
	lr *io.LimitedReader,
	buf *bytes.Buffer,
	utf16be bool,
	err error,
) {
	if !errors.Is(err, io.EOF) {
		return
	}
	if lr.N == 0 && buf.Len() >= maxFrameBytes {
		s.logger.WarnContext(ctx, "helperxml single-line frame exceeded limit; closing connection",
			"remote", conn.RemoteAddr().String(), "limit", maxFrameBytes)
		_ = s.writeResponse(conn, frameTooLargeNACK, utf16be)
		return
	}
	_ = s.flushFrame(ctx, conn, buf, utf16be)
}

func (s *Server) flushFrame(ctx context.Context, conn net.Conn, buf *bytes.Buffer, utf16be bool) error {
	// Copy out of buf before Reset so the string never aliases buf's backing array.
	raw := string(bytes.TrimSpace(buf.Bytes()))
	buf.Reset()
	if raw == "" {
		return nil
	}
	hasAudit := s.auditHook.Load() != nil
	var (
		peer     string
		cmdName  string
		fileName string
	)
	if hasAudit {
		peer = conn.RemoteAddr().String()
		cmdName = extractXMLAttr(raw, "Command")
		if cmdName == "" {
			cmdName = unknownCommand
		}
		fileName = extractXMLAttr(raw, "File")
		s.emitAudit("rx", peer, cmdName, "RECV", 0, fileName, raw, nil)
	}
	started := time.Now()
	resp := s.handler.HandleXML(ctx, raw)
	writeErr := s.writeResponse(conn, resp, utf16be)
	if hasAudit {
		status := statusACK
		if writeErr != nil {
			status = "ERR"
		} else if strings.Contains(resp, `Status="NACK"`) {
			status = statusNACK
		}
		s.emitAudit("tx", peer, cmdName, status, time.Since(started), fileName, resp, writeErr)
	}
	return writeErr
}

func extractXMLAttr(xmlStr, attr string) string {
	_, rest, ok := strings.Cut(xmlStr, attr+`="`)
	if !ok {
		return ""
	}
	val, _, ok := strings.Cut(rest, `"`)
	if !ok {
		return ""
	}
	return strings.TrimSpace(val)
}

func readHelperLine(reader *bufio.Reader, utf16be bool, maxBytes int, rawBuf *[]byte) (string, error) {
	if !utf16be {
		line, err := reader.ReadString('\n')
		if err != nil {
			return line, fmt.Errorf("read helper line: %w", err)
		}
		return line, nil
	}
	raw := (*rawBuf)[:0]
	var pair [utf16BytesPerUnit]byte
	maxWireBytes := maxBytes * utf16BytesPerUnit
	for len(raw) < maxWireBytes {
		n, err := io.ReadFull(reader, pair[:])
		if n > 0 {
			raw = append(raw, pair[:n]...)
		}
		if err != nil {
			if errors.Is(err, io.ErrUnexpectedEOF) {
				err = io.EOF
			}
			*rawBuf = raw
			return charset.DecodeUTF16BE(raw), fmt.Errorf("read utf-16be helper line: %w", err)
		}
		if pair[0] == utf16ASCIIHiByte && pair[1] == '\n' {
			*rawBuf = raw
			return charset.DecodeUTF16BE(raw), nil
		}
	}
	*rawBuf = raw
	return "", errFrameTooLarge
}

// isCompleteHelperFrame reports whether cur contains a complete <HelperCommand>
// XML document — either terminated by </HelperCommand> or a self-closing
// <HelperCommand .../> start tag. Nested child elements such as <Order .../> do
// not prematurely terminate the frame, prefix collisions such as
// <HelperCommandExtra/> inside preceding comments are skipped, and literal '>'
// characters inside quoted XML 1.0 attribute values are scanned accurately.
func isCompleteHelperFrame(cur []byte) bool {
	if bytes.Contains(cur, []byte(helperCmdCloseTag)) {
		return true
	}
	openTag := []byte(helperCmdOpenTag)
	for offset := 0; offset < len(cur); {
		rel := bytes.Index(cur[offset:], openTag)
		if rel < 0 {
			return false
		}
		afterTag := offset + rel + len(openTag)
		if afterTag >= len(cur) {
			return false
		}
		switch cur[afterTag] {
		case ' ', '\t', '\r', '\n', '/', '>':
			return isSelfClosingTag(cur, afterTag)
		default:
			offset = afterTag
		}
	}
	return false
}

func isSelfClosingTag(cur []byte, start int) bool {
	var inQuote byte
	for i := start; i < len(cur); i++ {
		ch := cur[i]
		if inQuote != 0 {
			if ch == inQuote {
				inQuote = 0
			}
			continue
		}
		if ch == '"' || ch == '\'' {
			inQuote = ch
			continue
		}
		if ch == '>' {
			return cur[i-1] == '/'
		}
	}
	return false
}

func (s *Server) writeResponse(conn net.Conn, resp string, utf16be bool) error {
	_ = conn.SetWriteDeadline(time.Now().Add(connWriteTimeout))
	bp, ok := s.respPool.Get().(*[]byte)
	if !ok {
		b := make([]byte, 0, initialRespBufCap)
		bp = &b
	}
	buf := (*bp)[:0]
	defer func() {
		if cap(buf) <= maxPooledRespBufCap {
			*bp = buf[:0]
			s.respPool.Put(bp)
		}
	}()
	if utf16be {
		buf = charset.AppendUTF16BE(buf, resp)
		buf = charset.AppendUTF16BE(buf, "\r\n")
		_, err := conn.Write(buf)
		return err
	}
	buf = append(buf, resp...)
	buf = append(buf, '\r', '\n')
	_, err := conn.Write(buf)
	return err
}
