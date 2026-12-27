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
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/otuschhoff/seki/charset"
)

const (
	maxFrameBytes      = 64 * 1024
	maxConcurrentConns = 16
	connReadTimeout    = 30 * time.Second
	connReadBufSize    = 4096
	rejectLogInterval  = 100
)

var (
	helperCmdOpenTag  = []byte("<HelperCommand")
	helperCmdCloseTag = []byte("</HelperCommand>")
)

// Server listens on TCP :3001 and serves Helper XML commands.
type Server struct {
	listenAddr string
	handler    *Handler
	logger     *slog.Logger

	ln            net.Listener
	sem           chan struct{}
	wg            sync.WaitGroup
	cancel        context.CancelFunc
	stopped       atomic.Bool
	rejectedConns atomic.Uint64
}

// NewServer creates a Helper XML TCP server wired to streams and ord.
func NewServer(listenAddr string, streams StreamController, ord OrderController, logger *slog.Logger) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	return &Server{
		listenAddr: listenAddr,
		handler:    NewHandler(streams, ord, logger),
		logger:     logger.With("component", "helperxml"),
		sem:        make(chan struct{}, maxConcurrentConns),
	}
}

// Start binds the TCP listener and begins accepting LegacyBridge connections.
func (s *Server) Start(ctx context.Context) error {
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", s.listenAddr)
	if err != nil {
		return fmt.Errorf("listen helperxml %q: %w", s.listenAddr, err)
	}
	s.ln = ln
	runCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.acceptLoop(runCtx)
	}()
	if tcpAddr, ok := ln.Addr().(*net.TCPAddr); ok && !tcpAddr.IP.IsLoopback() {
		s.logger.Warn("helper XML server bound to non-loopback address without authentication", "addr", ln.Addr().String())
	}
	s.logger.Info("helper XML server listening", "addr", ln.Addr().String())
	return nil
}

// Addr returns the bound TCP address.
func (s *Server) Addr() net.Addr {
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
	if s.cancel != nil {
		s.cancel()
	}
	var err error
	if s.ln != nil {
		err = s.ln.Close()
	}
	s.wg.Wait()
	return err
}

func (s *Server) acceptLoop(ctx context.Context) {
	defer func() {
		if r := recover(); r != nil {
			s.logger.Error("panic recovered in helperxml acceptLoop", "panic", r, "stack", string(debug.Stack()))
		}
	}()
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			s.logger.Error("accept failed", "err", err)
			continue
		}
		select {
		case s.sem <- struct{}{}:
		default:
			n := s.rejectedConns.Add(1)
			if n == 1 || n%rejectLogInterval == 0 {
				s.logger.Warn("max concurrent helperxml connections reached; rejecting", "remote", conn.RemoteAddr().String(), "rejected_total", n)
			}
			_ = conn.Close()
			continue
		}
		c := conn
		s.wg.Add(1)
		go func() {
			defer func() {
				<-s.sem
				s.wg.Done()
			}()
			s.handleConn(ctx, c)
		}()
	}
}

func (s *Server) handleConn(ctx context.Context, conn net.Conn) {
	defer func() { _ = conn.Close() }()
	defer func() {
		if r := recover(); r != nil {
			s.logger.Error("panic recovered in helperxml handleConn", "remote", conn.RemoteAddr().String(), "panic", r, "stack", string(debug.Stack()))
		}
	}()
	stopCancel := context.AfterFunc(ctx, func() {
		_ = conn.SetReadDeadline(time.Now())
	})
	defer stopCancel()
	// Wrap conn in a LimitedReader reset per frame so even a single line without '\n'
	// can never allocate more than maxFrameBytes+1 bytes in memory (2× for UTF-16BE).
	lr := &io.LimitedReader{R: conn, N: maxFrameBytes*2 + 2}
	reader := bufio.NewReaderSize(lr, connReadBufSize)

	// Auto-detect UTF-16BE per connection: LegacyBridge sends XML using .NET
	// Encoding.BigEndianUnicode (starts with 0x00 '<' or UTF-16BE BOM 0xFE 0xFF).
	_ = conn.SetReadDeadline(time.Now().Add(connReadTimeout))
	utf16be := false
	if peek, err := reader.Peek(2); err == nil {
		if (peek[0] == 0x00 && peek[1] == '<') || (peek[0] == 0xFE && peek[1] == 0xFF) {
			utf16be = true
			if peek[0] == 0xFE && peek[1] == 0xFF {
				_, _ = reader.Discard(2)
			}
		}
	}
	frameLimit := int64(maxFrameBytes)
	if utf16be {
		frameLimit = maxFrameBytes * 2
	}
	rem := frameLimit + 1 - int64(reader.Buffered())
	if rem < 0 {
		rem = 0
	}
	lr.N = rem

	var buf bytes.Buffer
	var lineRaw []byte
	if utf16be {
		lineRaw = make([]byte, 0, 256)
	}

	for {
		if ctx.Err() != nil {
			return
		}
		_ = conn.SetReadDeadline(time.Now().Add(connReadTimeout))
		line, err := readHelperLine(reader, utf16be, maxFrameBytes, &lineRaw)
		if len(line) > 0 {
			if buf.Len()+len(line) > maxFrameBytes {
				s.logger.Warn("helperxml frame exceeded limit; closing connection", "remote", conn.RemoteAddr().String(), "limit", maxFrameBytes)
				_ = s.writeResponse(conn, `<HelperAnswer Status="NACK">frame too large</HelperAnswer>`, utf16be)
				return
			}
			buf.WriteString(line)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				if lr.N == 0 && buf.Len() >= maxFrameBytes {
					s.logger.Warn("helperxml single-line frame exceeded limit; closing connection", "remote", conn.RemoteAddr().String(), "limit", maxFrameBytes)
					_ = s.writeResponse(conn, `<HelperAnswer Status="NACK">frame too large</HelperAnswer>`, utf16be)
					return
				}
				if raw := bytes.TrimSpace(buf.Bytes()); len(raw) > 0 {
					_ = s.writeResponse(conn, s.handler.HandleXML(ctx, string(raw)), utf16be)
				}
			}
			return
		}
		// Helper frames end with </HelperCommand> or a self-closing <HelperCommand .../>.
		// Nested child elements such as <Order .../> must NOT terminate the frame early.
		if isCompleteHelperFrame(buf.Bytes()) {
			raw := bytes.TrimSpace(buf.Bytes())
			buf.Reset()
			if len(raw) > 0 {
				if err := s.writeResponse(conn, s.handler.HandleXML(ctx, string(raw)), utf16be); err != nil {
					return
				}
			}
			// Account for any bytes already prefetched by bufio.Reader for the next frame.
			rem := frameLimit + 1 - int64(reader.Buffered())
			if rem < 1 {
				rem = 1
			}
			lr.N = rem
		}
	}
}

func readHelperLine(reader *bufio.Reader, utf16be bool, maxBytes int, rawBuf *[]byte) (string, error) {
	if !utf16be {
		return reader.ReadString('\n')
	}
	raw := (*rawBuf)[:0]
	var pair [2]byte
	for len(raw) < maxBytes*2 {
		n, err := io.ReadFull(reader, pair[:])
		if n > 0 {
			raw = append(raw, pair[:n]...)
		}
		if err != nil {
			if errors.Is(err, io.ErrUnexpectedEOF) {
				err = io.EOF
			}
			*rawBuf = raw
			return charset.DecodeUTF16BE(raw), err
		}
		if pair[0] == 0x00 && pair[1] == '\n' {
			*rawBuf = raw
			return charset.DecodeUTF16BE(raw), nil
		}
	}
	*rawBuf = raw
	return charset.DecodeUTF16BE(raw), nil
}

func isCompleteHelperFrame(cur []byte) bool {
	if bytes.Contains(cur, helperCmdCloseTag) {
		return true
	}
	idx := bytes.Index(cur, helperCmdOpenTag)
	if idx < 0 {
		return false
	}
	end := bytes.IndexByte(cur[idx:], '>')
	if end < 0 {
		return false
	}
	return end > 0 && cur[idx+end-1] == '/'
}

var respBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, 0, 512)
		return &b
	},
}

const maxPooledRespBufCap = 64 << 10

func (s *Server) writeResponse(conn net.Conn, resp string, utf16be bool) error {
	_ = conn.SetWriteDeadline(time.Now().Add(connReadTimeout))
	bp, ok := respBufPool.Get().(*[]byte)
	if !ok {
		b := make([]byte, 0, 512)
		bp = &b
	}
	buf := (*bp)[:0]
	defer func() {
		if cap(buf) <= maxPooledRespBufCap {
			*bp = buf[:0]
			respBufPool.Put(bp)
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
