// Package helperxml implements the Helper TCP (:3001) XML protocol used
// by TimeAccess LegacyBridge, delegating directly to small in-process interfaces
// via an in-process Go interface.
package helperxml

import (
	"context"
	"encoding/xml"
	"fmt"
	"log/slog"
	"strconv"
	"strings"

	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/orders"
)

const (
	xmlHeader  = `<?xml version="1.0" encoding="iso-8859-1"?>`
	statusACK  = "ACK"
	statusNACK = "NACK"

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
	Body    string        `xml:",innerxml"`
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
// WriteOrderDirect, ReadOrderStatus, and ReadOrders responses (matching Helper).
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
func (h *Handler) HandleXML(ctx context.Context, raw string) string {
	var cmd Command
	var ans Answer
	dec := xml.NewDecoder(strings.NewReader(raw))
	dec.Entity = map[string]string{} // explicitly disable internal entity expansion
	if err := dec.Decode(&cmd); err != nil {
		h.logger.Warn("malformed HelperCommand XML", "err", err)
		ans = Answer{
			Command: "Unknown",
			Status:  statusNACK,
			Message: fmt.Sprintf("XML parse error: %v", err),
		}
	} else {
		ans = h.dispatch(ctx, cmd)
	}
	b, err := xml.Marshal(ans)
	if err != nil {
		return xmlHeader + `<HelperAnswer Status="NACK">marshal error</HelperAnswer>`
	}
	return xmlHeader + string(b)
}

func (h *Handler) dispatch(ctx context.Context, cmd Command) Answer {
	base := Answer{
		Command: cmd.Command,
		Client:  cmd.Client,
		Stream:  cmd.Stream,
	}

	switch cmd.Command {
	case cmdReadClients:
		base.Status = statusACK
		for _, c := range h.streams.Clients() {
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

	case cmdWriteOrderDirect, cmdWriteOrder, cmdWriteOrderOverwriteDirect, cmdWriteOrderOverwrite:
		req := parseOrderRequest(cmd)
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
		section := cmd.Section
		if section == "" {
			section = cmd.OrderID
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
		base.Status = statusACK
		base.Orders = make([]OrderAnswer, 0, len(list))
		for _, o := range list {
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

	case cmdSendDataRecord:
		gid, err := strconv.Atoi(cmd.GID)
		if err != nil || gid < 0 || gid > config.MaxTermProtoID {
			base.Status = statusNACK
			base.Message = fmt.Sprintf("invalid GID %q", cmd.GID)
			return base
		}
		did, err := strconv.Atoi(cmd.DID)
		if err != nil || did < 0 || did > config.MaxTermProtoID {
			base.Status = statusNACK
			base.Message = fmt.Sprintf("invalid DID %q", cmd.DID)
			return base
		}
		rec := cmd.Record
		if rec == "" {
			rec = strings.TrimSpace(cmd.Body)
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

// parseOrderRequest extracts File, OrderType, GID, DID from a nested <Order .../>
// element (the native TimeAccess LegacyBridge format), XML attributes on <HelperCommand>,
// or legacy INI-style key=value lines inside <HelperCommand>...</HelperCommand>.
func parseOrderRequest(cmd Command) orders.OrderRequest {
	req := orders.OrderRequest{
		Client:    cmd.Client,
		Stream:    cmd.Stream,
		OrderType: cmd.Type,
		File:      cmd.File,
		GID:       -1,
		DID:       -1,
	}
	if cmd.Order != nil {
		if cmd.Order.Command != "" {
			req.OrderType = cmd.Order.Command
		}
		if cmd.Order.Subcommand != "" {
			req.Subcommand = cmd.Order.Subcommand
		}
		if cmd.Order.File != "" {
			req.File = cmd.Order.File
		}
		if v, err := strconv.Atoi(strings.TrimSpace(cmd.Order.GID)); err == nil {
			req.GID = v
		}
		if v, err := strconv.Atoi(strings.TrimSpace(cmd.Order.DID)); err == nil {
			req.DID = v
		}
	}
	if cmd.GID != "" {
		if v, err := strconv.Atoi(strings.TrimSpace(cmd.GID)); err == nil {
			req.GID = v
		}
	}
	if cmd.DID != "" {
		if v, err := strconv.Atoi(strings.TrimSpace(cmd.DID)); err == nil {
			req.DID = v
		}
	}
	for line := range strings.SplitSeq(cmd.Body, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "<") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "file":
			if req.File == "" {
				req.File = strings.TrimSpace(v)
			}
		case "type", "ordertype", "order", "command":
			if req.OrderType == "" {
				req.OrderType = strings.TrimSpace(v)
			}
		case "subcommand":
			if req.Subcommand == "" {
				req.Subcommand = strings.TrimSpace(v)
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
