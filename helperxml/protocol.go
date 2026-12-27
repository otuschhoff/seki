// Package helperxml implements the Helper TCP (:3001) XML protocol used
// by TimeAccess LegacyBridge, dispatching parsed commands to small in-process
// [StreamController] and [OrderController] interfaces.
package helperxml

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"runtime/debug"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/otuschhoff/seki/charset"
	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/orders"
)

const (
	xmlHeader             = `<?xml version="1.0" encoding="iso-8859-1"?>`
	fallbackMarshalErrXML = xmlHeader + `<HelperAnswer Status="NACK">marshal error</HelperAnswer>`
	statusACK             = "ACK"
	statusNACK            = "NACK"
	unknownCommand        = "Unknown"
	wildcardAddr          = "*"
	wildcardID            = -1
	defaultAnswerBufCap   = 256

	cmdReadClients               = "ReadClients"
	cmdReadStreams               = "ReadStreams"
	cmdStartStream               = "StartStream"
	cmdWriteOrderDirect          = "WriteOrderDirect"
	cmdWriteOrder                = "WriteOrder"
	cmdWriteOrderOverwriteDirect = "WriteOrderOverwriteDirect"
	cmdWriteOrderOverwrite       = "WriteOrderOverwrite"
	cmdReadOrderStatus           = "ReadOrderStatus"
	cmdReadRecentOrderStatus     = "ReadRecentOrderStatus"
	cmdReadOrders                = "ReadOrders"
	cmdReadOrdersComplete        = "ReadOrdersComplete"
	cmdReadOrdersExecuted        = "ReadOrdersExecuted"
	cmdDeleteOrderFile           = "DeleteOrderFile"
	cmdSendDataRecord            = "SendDataRecord"
)

// StreamController handles client/stream discovery and direct terminal sends.
type StreamController interface {
	Clients() []string
	Streams(client string) []string
	StartStream(ctx context.Context, client, stream string) error
	SendDataRecord(ctx context.Context, client, stream string, gid, did int, record string) error
}

// OrderController manages queued Seki file-staging orders.
type OrderController interface {
	SubmitOrder(ctx context.Context, req orders.OrderRequest) (orders.Order, error)
	ReadOrderStatus(client, stream, orderID string) (orders.Order, bool)
	ListOrders(client, stream string) []orders.Order
	DeleteOrderFile(client, stream string) error
}

// OrderElement models the nested <Order .../> element sent inside WriteOrderDirect.
type OrderElement struct {
	Command       string `xml:"Command,attr"`
	Subcommand    string `xml:"Subcommand,attr"`
	Extension     string `xml:"Extension,attr"`
	Status        string `xml:"Status,attr"`
	AlternativeID string `xml:"AlternativeID,attr"`
	GID           string `xml:"GID,attr"`
	DID           string `xml:"DID,attr"`
	File          string `xml:"File,attr"`
	Data          string `xml:"Data,attr"`
}

// Command models the <HelperCommand> XML request sent by LegacyBridge over TCP :3001.
type Command struct {
	XMLName xml.Name      `xml:"HelperCommand"`
	Command string        `xml:"Command,attr"`
	Client  string        `xml:"Client,attr"`
	Stream  string        `xml:"Stream,attr"`
	Section string        `xml:"Section,attr"`
	OrderID string        `xml:"OrderID,attr"`
	Type    string        `xml:"Type,attr"`
	File    string        `xml:"File,attr"`
	GID     string        `xml:"GID,attr"`
	DID     string        `xml:"DID,attr"`
	Record  string        `xml:"Record,attr"`
	Order   *OrderElement `xml:"Order"`
	Body    string        `xml:",chardata"`
}

// ClientAnswer models <Client ClientName="..."/> inside ReadClients responses.
type ClientAnswer struct {
	ClientName string `xml:"ClientName,attr"`
}

// StreamAnswer models <Stream StreamName="..."/> inside ReadStreams responses.
type StreamAnswer struct {
	StreamName string `xml:"StreamName,attr"`
}

// OrderAnswer models <Order SectionName="..." Status="..." Error="..."/> inside
// WriteOrderDirect, ReadOrderStatus, and ReadOrders responses.
type OrderAnswer struct {
	SectionName string `xml:"SectionName,attr,omitempty"`
	Status      string `xml:"Status,attr,omitempty"`
	Error       string `xml:"Error,attr,omitempty"`
}

// Answer models the <HelperAnswer> XML response returned to LegacyBridge.
type Answer struct {
	XMLName xml.Name       `xml:"HelperAnswer"`
	Command string         `xml:"Command,attr"`
	Client  string         `xml:"Client,attr,omitempty"`
	Stream  string         `xml:"Stream,attr,omitempty"`
	Status  string         `xml:"Status,attr"`
	Clients []ClientAnswer `xml:"Client,omitempty"`
	Streams []StreamAnswer `xml:"Stream,omitempty"`
	Orders  []OrderAnswer  `xml:"Order,omitempty"`
	Message string         `xml:",chardata"`
}

// Handler parses and dispatches Helper XML commands.
type Handler struct {
	streams StreamController
	orders  OrderController
	logger  *slog.Logger
}

// NewHandler creates an XML command Handler backed by streams and ord.
// If logger is nil, [slog.Default] is used.
func NewHandler(streams StreamController, ord OrderController, logger *slog.Logger) *Handler {
	if logger == nil {
		logger = slog.Default()
	}
	return &Handler{
		streams: streams,
		orders:  ord,
		logger:  logger.With("component", "helperxml"),
	}
}

// HandleXML parses one <HelperCommand> XML document and returns the <HelperAnswer> XML string.
//
// Input may carry an XML declaration for UTF-8 (with optional UTF-8 BOM),
// ISO-8859-1/Windows-1252, or UTF-16 (already decoded to UTF-8 by [Server], or
// raw Latin-1 bytes normalized here). Custom XML entity expansion is explicitly
// disabled, trailing XML content after the root element is rejected, an already
// canceled [context.Context] short-circuits with NACK, and any panic raised by a
// controller implementation is recovered into a well-formed single-line NACK.
func (h *Handler) HandleXML(ctx context.Context, raw string) string {
	cmd, err := decodeXMLCommand(raw)
	if err != nil {
		h.log().WarnContext(ctx, "malformed HelperCommand XML", "err", err)
		return marshalAnswer(Answer{
			Command: unknownCommand,
			Status:  statusNACK,
			Message: fmt.Sprintf("XML parse error: %v", err),
		})
	}
	if ctx != nil && ctx.Err() != nil {
		return marshalAnswer(Answer{
			Command: cmd.Command,
			Client:  cmd.Client,
			Stream:  cmd.Stream,
			Status:  statusNACK,
			Message: fmt.Sprintf("request canceled: %v", ctx.Err()),
		})
	}
	return marshalAnswer(h.safeDispatch(ctx, cmd))
}

func (h *Handler) log() *slog.Logger {
	if h.logger != nil {
		return h.logger
	}
	return slog.Default()
}

func decodeXMLCommand(raw string) (Command, error) {
	// Single-byte ISO-8859-1 TCP peers may send non-UTF-8 Latin-1 bytes (e.g. umlauts
	// in Windows file paths or terminal payloads); normalize to UTF-8 once before decoding.
	if !utf8.ValidString(raw) {
		raw = charset.Decode([]byte(raw), charset.ISO88591)
	}
	// Strip an optional UTF-8 BOM emitted by Windows/.NET UTF-8 writers.
	raw = strings.TrimPrefix(raw, "\uFEFF")

	var cmd Command
	dec := xml.NewDecoder(strings.NewReader(raw))
	dec.Entity = map[string]string{} // disable custom entity expansion
	dec.CharsetReader = passthroughCharsetReader
	if err := dec.Decode(&cmd); err != nil {
		return Command{}, fmt.Errorf("decode HelperCommand: %w", err)
	}
	// Reject concatenated commands or non-whitespace trailing markup so a second
	// <HelperCommand> on the same frame is never silently dropped.
	for {
		tok, err := dec.Token()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return Command{}, fmt.Errorf("trailing XML error: %w", err)
		}
		switch t := tok.(type) {
		case xml.CharData:
			if strings.TrimSpace(string(t)) != "" {
				return Command{}, fmt.Errorf("unexpected trailing XML text %q", strings.TrimSpace(string(t)))
			}
		case xml.Comment:
			continue
		default:
			return Command{}, fmt.Errorf("unexpected trailing XML token %T", tok)
		}
	}
	cmd.Command = strings.TrimSpace(cmd.Command)
	return cmd, nil
}

// passthroughCharsetReader accepts XML encoding declarations used by LegacyBridge
// and legacy ISO-8859-1/UTF-16 Helper XML peers after decodeXMLCommand / [Server]
// have already normalized the character stream to UTF-8.
func passthroughCharsetReader(enc string, input io.Reader) (io.Reader, error) {
	switch strings.ToLower(strings.TrimSpace(enc)) {
	case "utf-8", "utf8",
		"iso-8859-1", "iso8859-1", "iso_8859-1", "latin1", "latin-1",
		"windows-1252", "cp1252", "us-ascii", "ascii",
		"utf-16", "utf-16be", "utf16", "utf16be":
		return input, nil
	default:
		return nil, fmt.Errorf("unsupported XML encoding %q", enc)
	}
}

func marshalAnswer(ans Answer) string {
	// Helper XML responses are line-delimited ("\r\n") on TCP :3001; encoding/xml
	// escapes CR/LF in attributes but writes literal '\n' inside chardata Message,
	// which would split the response frame and desynchronize persistent peers.
	if strings.ContainsAny(ans.Message, "\r\n") {
		ans.Message = strings.Map(func(r rune) rune {
			if r == '\r' || r == '\n' {
				return ' '
			}
			return r
		}, ans.Message)
	}
	var sb strings.Builder
	sb.Grow(defaultAnswerBufCap)
	sb.WriteString(xmlHeader)
	enc := xml.NewEncoder(&sb)
	if err := enc.Encode(ans); err != nil {
		return fallbackMarshalErrXML
	}
	if err := enc.Close(); err != nil {
		return fallbackMarshalErrXML
	}
	return sb.String()
}

func (h *Handler) safeDispatch(ctx context.Context, cmd Command) Answer {
	ans := Answer{
		Command: cmd.Command,
		Client:  cmd.Client,
		Stream:  cmd.Stream,
		Status:  statusNACK,
		Message: "internal error",
	}
	func() {
		defer func() {
			if r := recover(); r != nil {
				h.log().ErrorContext(ctx, "panic recovered in helperxml dispatch",
					"command", cmd.Command, "panic", r, "stack", string(debug.Stack()))
			}
		}()
		ans = h.dispatch(ctx, cmd)
	}()
	return ans
}

func (h *Handler) dispatch(ctx context.Context, cmd Command) Answer {
	base := Answer{
		Command: cmd.Command,
		Client:  cmd.Client,
		Stream:  cmd.Stream,
	}

	switch cmd.Command {
	case cmdReadClients, cmdReadStreams, cmdStartStream, cmdSendDataRecord:
		return h.dispatchStreamCommand(ctx, cmd, base)

	case cmdWriteOrderDirect, cmdWriteOrder, cmdWriteOrderOverwriteDirect, cmdWriteOrderOverwrite,
		cmdReadOrderStatus, cmdReadRecentOrderStatus,
		cmdReadOrders, cmdReadOrdersComplete, cmdReadOrdersExecuted,
		cmdDeleteOrderFile:
		return h.dispatchOrderCommand(ctx, cmd, base)

	default:
		base.Status = statusNACK
		base.Message = fmt.Sprintf("Unsupported command %q", cmd.Command)
		return base
	}
}

func (h *Handler) dispatchStreamCommand(ctx context.Context, cmd Command, base Answer) Answer {
	if h.streams == nil {
		base.Status = statusNACK
		base.Message = "stream controller not configured"
		return base
	}

	switch cmd.Command {
	case cmdReadClients:
		clients := h.streams.Clients()
		base.Status = statusACK
		base.Clients = make([]ClientAnswer, 0, len(clients))
		for _, c := range clients {
			base.Clients = append(base.Clients, ClientAnswer{ClientName: c})
		}
		return base

	case cmdReadStreams:
		streams := h.streams.Streams(cmd.Client)
		if len(streams) == 0 {
			base.Status = statusNACK
			base.Message = "No streams found"
			return base
		}
		base.Status = statusACK
		base.Streams = make([]StreamAnswer, 0, len(streams))
		for _, s := range streams {
			base.Streams = append(base.Streams, StreamAnswer{StreamName: s})
		}
		return base

	case cmdStartStream:
		if err := h.streams.StartStream(ctx, cmd.Client, cmd.Stream); err != nil {
			base.Status = statusNACK
			base.Message = err.Error()
			return base
		}
		base.Status = statusACK
		return base

	case cmdSendDataRecord:
		gid, err := parseTermProtoID("GID", cmd.GID, false)
		if err != nil {
			base.Status = statusNACK
			base.Message = err.Error()
			return base
		}
		did, err := parseTermProtoID("DID", cmd.DID, false)
		if err != nil {
			base.Status = statusNACK
			base.Message = err.Error()
			return base
		}
		rec := cmd.Record
		if strings.TrimSpace(rec) == "" {
			rec = strings.TrimSpace(cmd.Body)
		}
		if rec == "" {
			base.Status = statusNACK
			base.Message = "empty data record"
			return base
		}
		if err := h.streams.SendDataRecord(ctx, cmd.Client, cmd.Stream, gid, did, rec); err != nil {
			base.Status = statusNACK
			base.Message = err.Error()
			return base
		}
		base.Status = statusACK
		return base

	default:
		base.Status = statusNACK
		base.Message = fmt.Sprintf("Unsupported command %q", cmd.Command)
		return base
	}
}

func (h *Handler) dispatchOrderCommand(ctx context.Context, cmd Command, base Answer) Answer {
	if h.orders == nil {
		base.Status = statusNACK
		base.Message = "order controller not configured"
		return base
	}

	switch cmd.Command {
	case cmdWriteOrderDirect, cmdWriteOrder, cmdWriteOrderOverwriteDirect, cmdWriteOrderOverwrite:
		req, err := parseOrderRequest(cmd)
		if err != nil {
			base.Status = statusNACK
			base.Message = err.Error()
			return base
		}
		ord, err := h.orders.SubmitOrder(ctx, req)
		if err != nil {
			base.Status = statusNACK
			base.Message = err.Error()
			return base
		}
		base.Status = statusACK
		base.Orders = []OrderAnswer{{SectionName: ord.ID}}
		return base

	case cmdReadOrderStatus, cmdReadRecentOrderStatus:
		section := strings.TrimSpace(cmd.Section)
		if section == "" {
			section = strings.TrimSpace(cmd.OrderID)
		}
		ord, ok := h.orders.ReadOrderStatus(cmd.Client, cmd.Stream, section)
		if !ok {
			base.Status = statusNACK
			base.Message = "Order not found"
			return base
		}
		base.Status = statusACK
		base.Orders = []OrderAnswer{orderToAnswer(ord)}
		return base

	case cmdReadOrders, cmdReadOrdersComplete, cmdReadOrdersExecuted:
		list := h.orders.ListOrders(cmd.Client, cmd.Stream)
		executedOnly := cmd.Command == cmdReadOrdersExecuted
		base.Status = statusACK
		base.Orders = make([]OrderAnswer, 0, len(list))
		for _, o := range list {
			if executedOnly && o.State != orders.StateFinishedOK && o.State != orders.StateFinishedError {
				continue
			}
			base.Orders = append(base.Orders, orderToAnswer(o))
		}
		return base

	case cmdDeleteOrderFile:
		if err := h.orders.DeleteOrderFile(cmd.Client, cmd.Stream); err != nil {
			base.Status = statusNACK
			base.Message = err.Error()
			return base
		}
		base.Status = statusACK
		return base

	default:
		base.Status = statusNACK
		base.Message = fmt.Sprintf("Unsupported command %q", cmd.Command)
		return base
	}
}

func orderToAnswer(o orders.Order) OrderAnswer {
	oa := OrderAnswer{
		SectionName: o.ID,
		Status:      string(o.State),
	}
	if o.State == orders.StateFinishedError && o.ErrorMessage != "" {
		oa.Error = o.ErrorMessage
	}
	return oa
}

// parseTermProtoID parses a TermProto GID/DID attribute. When allowWildcard is true,
// empty strings and "*" resolve to wildcardID (-1, targeting all terminals).
// Any other value must parse as an integer in [0, config.MaxTermProtoID]; invalid
// values return an error rather than silently degrading into a broadcast wildcard.
func parseTermProtoID(name, raw string, allowWildcard bool) (int, error) {
	s := strings.TrimSpace(raw)
	if allowWildcard && (s == "" || s == wildcardAddr) {
		return wildcardID, nil
	}
	v, err := strconv.Atoi(s)
	if err != nil || v < 0 || v > config.MaxTermProtoID {
		return 0, fmt.Errorf("invalid %s %q", name, raw)
	}
	return v, nil
}

// parseOrderRequest extracts File, OrderType, Subcommand, Data, GID, and DID using
// strict precedence: nested <Order .../> element (native TimeAccess LegacyBridge format)
// > attributes on <HelperCommand> > legacy INI-style key=value lines in the body.
// Malformed or out-of-range GID/DID values return an error rather than silently
// degrading to a wildcard broadcast.
func parseOrderRequest(cmd Command) (orders.OrderRequest, error) {
	req := orders.OrderRequest{
		Client: cmd.Client,
		Stream: cmd.Stream,
		GID:    wildcardID,
		DID:    wildcardID,
	}
	var gidRaw, didRaw, dataRaw string

	if cmd.Order != nil {
		req.OrderType = strings.TrimSpace(cmd.Order.Command)
		req.Subcommand = strings.TrimSpace(cmd.Order.Subcommand)
		req.File = strings.TrimSpace(cmd.Order.File)
		gidRaw = strings.TrimSpace(cmd.Order.GID)
		didRaw = strings.TrimSpace(cmd.Order.DID)
		dataRaw = cmd.Order.Data
	}
	if req.OrderType == "" {
		req.OrderType = strings.TrimSpace(cmd.Type)
	}
	if req.File == "" {
		req.File = strings.TrimSpace(cmd.File)
	}
	if gidRaw == "" {
		gidRaw = strings.TrimSpace(cmd.GID)
	}
	if didRaw == "" {
		didRaw = strings.TrimSpace(cmd.DID)
	}

	applyOrderBodyFallback(&req, &gidRaw, &didRaw, &dataRaw, cmd.Body)

	gid, err := parseTermProtoID("GID", gidRaw, true)
	if err != nil {
		return orders.OrderRequest{}, err
	}
	did, err := parseTermProtoID("DID", didRaw, true)
	if err != nil {
		return orders.OrderRequest{}, err
	}
	req.GID = gid
	req.DID = did
	if dataRaw != "" {
		req.Data = []byte(dataRaw)
	}
	return req, nil
}

func applyOrderBodyFallback(req *orders.OrderRequest, gidRaw, didRaw, dataRaw *string, body string) {
	for line := range strings.SplitSeq(body, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "<") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		var dst *string
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "file":
			dst = &req.File
		case "type", "ordertype", "order", "command":
			dst = &req.OrderType
		case "subcommand":
			dst = &req.Subcommand
		case "gid":
			dst = gidRaw
		case "did":
			dst = didRaw
		case "data":
			dst = dataRaw
		}
		if dst != nil && *dst == "" {
			*dst = strings.TrimSpace(v)
		}
	}
}
