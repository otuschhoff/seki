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

	"github.com/otuschhoff/seki/internal/config"
	"github.com/otuschhoff/seki/internal/orders"
)

const (
	statusACK          = "ACK"
	statusNACK         = "NACK"
	orderFinishedOKMsg = "Auftrag Beendet: FinishedOK"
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

// Command models the <HelperCommand> XML request sent by LegacyBridge over TCP :3001.
type Command struct {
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

// Answer models the <HelperAnswer> XML response returned to LegacyBridge.
type Answer struct {
	XMLName xml.Name `xml:"HelperAnswer"`
	Command string   `xml:"Command,attr"`
	Client  string   `xml:"Client,attr,omitempty"`
	Stream  string   `xml:"Stream,attr,omitempty"`
	Status  string   `xml:"Status,attr"`
	OrderID string   `xml:"OrderID,attr,omitempty"`
	Message string   `xml:",chardata"`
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
	if err := xml.Unmarshal([]byte(raw), &cmd); err != nil {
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
		return `<HelperAnswer Status="NACK">marshal error</HelperAnswer>`
	}
	return string(b)
}

func (h *Handler) dispatch(ctx context.Context, cmd Command) Answer {
	base := Answer{
		Command: cmd.Command,
		Client:  cmd.Client,
		Stream:  cmd.Stream,
	}

	switch cmd.Command {
	case "ReadClients":
		base.Status = statusACK
		base.Message = strings.Join(h.streams.Clients(), ";")
		return base

	case "ReadStreams":
		streams := h.streams.Streams(cmd.Client)
		if len(streams) == 0 {
			base.Status = statusNACK
			base.Message = "No streams found"
			return base
		}
		base.Status = statusACK
		base.Message = strings.Join(streams, ";")
		return base

	case "StartStream":
		if err := h.streams.StartStream(ctx, cmd.Client, cmd.Stream); err != nil {
			base.Status = statusNACK
			base.Message = err.Error()
			return base
		}
		base.Status = statusACK
		return base

	case "WriteOrderDirect", "WriteOrder", "WriteOrderOverwriteDirect", "WriteOrderOverwrite":
		req := parseOrderRequest(cmd)
		ord, err := h.orders.SubmitOrder(ctx, req)
		if err != nil {
			base.Status = statusNACK
			base.Message = err.Error()
			return base
		}
		base.Status = statusACK
		base.OrderID = ord.ID
		base.Message = ord.ID
		return base

	case "ReadOrderStatus", "ReadRecentOrderStatus":
		ord, ok := h.orders.ReadOrderStatus(cmd.Client, cmd.Stream, cmd.OrderID)
		if !ok {
			base.Status = statusNACK
			base.Message = "Order not found"
			return base
		}
		base.Status = statusACK
		base.OrderID = ord.ID
		switch ord.State {
		case orders.StateFinishedOK:
			base.Message = orderFinishedOKMsg
		case orders.StateFinishedError:
			base.Message = fmt.Sprintf("Auftrag Beendet: %s (%s)", ord.State, ord.ErrorMessage)
		default:
			base.Message = string(ord.State)
		}
		return base

	case "ReadOrders", "ReadOrdersComplete", "ReadOrdersExecuted":
		list := h.orders.ListOrders(cmd.Client, cmd.Stream)
		parts := make([]string, 0, len(list))
		for _, o := range list {
			parts = append(parts, fmt.Sprintf("%s=%s", o.ID, o.State))
		}
		base.Status = statusACK
		base.Message = strings.Join(parts, ";")
		return base

	case "DeleteOrderFile":
		if err := h.orders.DeleteOrderFile(cmd.Client, cmd.Stream); err != nil {
			base.Status = statusNACK
			base.Message = err.Error()
			return base
		}
		base.Status = statusACK
		return base

	case "SendDataRecord":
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

// parseOrderRequest extracts File, OrderType, GID, DID from either XML attributes
// or INI-style lines inside <HelperCommand>...</HelperCommand>.
func parseOrderRequest(cmd Command) orders.OrderRequest {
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
