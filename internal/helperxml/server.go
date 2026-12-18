// Package helperxml implements the Helper TCP (:3001) XML protocol used
// by TimeAccess LegacyBridge, delegating directly to orders.ControlPlane in-process
// via an in-process Go interface.
package helperxml

import (
	"bufio"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/otuschhoff/seki/internal/orders"
)

// HelperCommand models the XML request sent by LegacyBridge over TCP :3001.
type HelperCommand struct {
	XMLName xml.Name `xml:"HelperCommand"`
	Command string   `xml:"Command,attr"`
	Client  string   `xml:"Client,attr"`
	Stream  string   `xml:"Stream,attr"`
	OrderID string   `xml:"OrderID,attr"`
	Type    string   `xml:"Type,attr"`
	File    string   `xml:"File,attr"`
	GID     string   `xml:"GID,attr"`
	DID     string   `xml:"DID,attr"`
	Record  string   `xml:"Record,attr"`
	Body    string   `xml:",innerxml"`
}

// HelperAnswer models the XML response returned to LegacyBridge.
type HelperAnswer struct {
	XMLName xml.Name `xml:"HelperAnswer"`
	Command string   `xml:"Command,attr"`
	Client  string   `xml:"Client,attr,omitempty"`
	Stream  string   `xml:"Stream,attr,omitempty"`
	Status  string   `xml:"Status,attr"`
	OrderID string   `xml:"OrderID,attr,omitempty"`
	Message string   `xml:",chardata"`
}

// Server listens on TCP :3001 and serves Helper XML commands.
type Server struct {
	listenAddr string
	cp         orders.ControlPlane
	logger     *slog.Logger

	ln     net.Listener
	wg     sync.WaitGroup
	cancel context.CancelFunc
}

// NewServer creates a Helper XML TCP server wired to cp.
func NewServer(listenAddr string, cp orders.ControlPlane, logger *slog.Logger) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	return &Server{
		listenAddr: listenAddr,
		cp:         cp,
		logger:     logger.With("component", "helperxml"),
	}
}

// Start binds the TCP listener and begins accepting LegacyBridge connections.
func (s *Server) Start(ctx context.Context) error {
	ln, err := net.Listen("tcp", s.listenAddr)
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
func (s *Server) Stop() error {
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
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			s.logger.Error("accept failed", "err", err)
			continue
		}
		c := conn
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.handleConn(ctx, c)
		}()
	}
}

func (s *Server) handleConn(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	reader := bufio.NewReader(conn)
	var buf strings.Builder

	for {
		if ctx.Err() != nil {
			return
		}
		_ = conn.SetReadDeadline(time.Now().Add(30 * time.Second))
		line, err := reader.ReadString('\n')
		if len(line) > 0 {
			buf.WriteString(line)
		}
		if err != nil {
			if errors.Is(err, io.EOF) && buf.Len() > 0 {
				s.processBuffer(ctx, conn, &buf)
			}
			return
		}
		// Helper frames end with </HelperCommand> or self-closing <HelperCommand .../>.
		cur := buf.String()
		if strings.Contains(cur, "</HelperCommand>") || (strings.Contains(cur, "<HelperCommand") && strings.Contains(cur, "/>")) {
			s.processBuffer(ctx, conn, &buf)
		}
	}
}

func (s *Server) processBuffer(ctx context.Context, conn net.Conn, buf *strings.Builder) {
	raw := strings.TrimSpace(buf.String())
	buf.Reset()
	if raw == "" {
		return
	}
	resp := s.HandleXML(ctx, raw)
	_, _ = conn.Write([]byte(resp + "\r\n"))
}

// HandleXML parses one <HelperCommand> XML document and returns the <HelperAnswer> XML string.
func (s *Server) HandleXML(ctx context.Context, raw string) string {
	var cmd HelperCommand
	if err := xml.Unmarshal([]byte(raw), &cmd); err != nil {
		s.logger.Warn("malformed HelperCommand XML", "err", err)
		return marshalAnswer(HelperAnswer{
			Command: "Unknown",
			Status:  "NACK",
			Message: fmt.Sprintf("XML parse error: %v", err),
		})
	}

	ans := s.dispatch(ctx, cmd)
	return marshalAnswer(ans)
}

func (s *Server) dispatch(ctx context.Context, cmd HelperCommand) HelperAnswer {
	base := HelperAnswer{
		Command: cmd.Command,
		Client:  cmd.Client,
		Stream:  cmd.Stream,
	}

	switch cmd.Command {
	case "ReadClients":
		base.Status = "ACK"
		base.Message = strings.Join(s.cp.Clients(), ";")
		return base

	case "ReadStreams":
		streams := s.cp.Streams(cmd.Client)
		if len(streams) == 0 {
			base.Status = "NACK"
			base.Message = "No streams found"
			return base
		}
		base.Status = "ACK"
		base.Message = strings.Join(streams, ";")
		return base

	case "StartStream":
		if err := s.cp.StartStream(ctx, cmd.Client, cmd.Stream); err != nil {
			base.Status = "NACK"
			base.Message = err.Error()
			return base
		}
		base.Status = "ACK"
		return base

	case "WriteOrderDirect", "WriteOrder", "WriteOrderOverwriteDirect", "WriteOrderOverwrite":
		req := parseOrderRequest(cmd)
		ord, err := s.cp.SubmitOrder(ctx, req)
		if err != nil {
			base.Status = "NACK"
			base.Message = err.Error()
			return base
		}
		base.Status = "ACK"
		base.OrderID = ord.ID
		base.Message = ord.ID
		return base

	case "ReadOrderStatus", "ReadRecentOrderStatus":
		ord, ok := s.cp.ReadOrderStatus(cmd.Client, cmd.Stream, cmd.OrderID)
		if !ok {
			base.Status = "NACK"
			base.Message = "Order not found"
			return base
		}
		base.Status = "ACK"
		base.OrderID = ord.ID
		if ord.State == orders.StateFinishedOK {
			base.Message = "Auftrag Beendet: FinishedOK"
		} else if ord.State == orders.StateFinishedError {
			base.Message = fmt.Sprintf("Auftrag Beendet: %s (%s)", ord.State, ord.ErrorMessage)
		} else {
			base.Message = string(ord.State)
		}
		return base

	case "ReadOrders", "ReadOrdersComplete", "ReadOrdersExecuted":
		list := s.cp.ListOrders(cmd.Client, cmd.Stream)
		parts := make([]string, 0, len(list))
		for _, o := range list {
			parts = append(parts, fmt.Sprintf("%s=%s", o.ID, o.State))
		}
		base.Status = "ACK"
		base.Message = strings.Join(parts, ";")
		return base

	case "DeleteOrderFile":
		if err := s.cp.DeleteOrderFile(cmd.Client, cmd.Stream); err != nil {
			base.Status = "NACK"
			base.Message = err.Error()
			return base
		}
		base.Status = "ACK"
		return base

	case "SendDataRecord":
		gid, _ := strconv.Atoi(cmd.GID)
		did, _ := strconv.Atoi(cmd.DID)
		rec := cmd.Record
		if rec == "" {
			rec = strings.TrimSpace(cmd.Body)
		}
		if err := s.cp.SendDataRecord(ctx, cmd.Client, cmd.Stream, gid, did, rec); err != nil {
			base.Status = "NACK"
			base.Message = err.Error()
			return base
		}
		base.Status = "ACK"
		return base

	default:
		base.Status = "NACK"
		base.Message = fmt.Sprintf("Unsupported command %q", cmd.Command)
		return base
	}
}

// parseOrderRequest extracts File, OrderType, GID, DID from either XML attributes
// or INI-style lines inside <HelperCommand>...</HelperCommand>.
func parseOrderRequest(cmd HelperCommand) orders.OrderRequest {
	req := orders.OrderRequest{
		Client:    cmd.Client,
		Stream:    cmd.Stream,
		OrderType: cmd.Type,
		File:      cmd.File,
		GID:       -1,
		DID:       -1,
	}
	if cmd.GID != "" {
		if v, err := strconv.Atoi(cmd.GID); err == nil {
			req.GID = v
		}
	}
	if cmd.DID != "" {
		if v, err := strconv.Atoi(cmd.DID); err == nil {
			req.DID = v
		}
	}
	for _, line := range strings.Split(cmd.Body, "\n") {
		line = strings.TrimSpace(line)
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "file":
			if req.File == "" {
				req.File = strings.TrimSpace(v)
			}
		case "type", "ordertype", "order":
			if req.OrderType == "" {
				req.OrderType = strings.TrimSpace(v)
			}
		case "gid":
			if iv, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
				req.GID = iv
			}
		case "did":
			if iv, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
				req.DID = iv
			}
		}
	}
	return req
}

func marshalAnswer(ans HelperAnswer) string {
	b, err := xml.Marshal(ans)
	if err != nil {
		return `<HelperAnswer Status="NACK">marshal error</HelperAnswer>`
	}
	return string(b)
}
