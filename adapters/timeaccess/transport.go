package TimeAccess

import "context"

// AllTerminals is the sentinel GID/DID value meaning "*" (broadcast to all terminals).
const AllTerminals = -1

// OrderPayload describes one provisioning order sent from TimeAccess to Seki.
type OrderPayload struct {
	OrderType  string // MasterRecordDownload, TransparentDataDownload, ParameterDownload, DateTimeWrite, DaylightSavingTime
	Subcommand string // e.g. "SystemSeconds" for DateTimeWrite
	Extension  string // e.g. "IgnoreProgramNumber,RemoveHostSection" for ParameterDownload
	FileName   string // e.g. "SEND.REC", "PARA.rec", "ZUTRITT.0"
	Data       []byte // raw staging bytes (used directly in-memory or written to StagingDir in network mode)
	GID        int    // -1 for "*" (all terminals)
	DID        int    // -1 for "*" (all terminals)
}

// BookingHandler is invoked for every live TermProto record received from Seki.
type BookingHandler func(ctx context.Context, record string) error

// Transport abstracts the link between the TimeAccess adapter and Seki.
// Both InMemoryTransport (in-process seki.Daemon) and NetworkTransport
// (staged files + UTF-16BE TCP :3001 / :3005) implement this interface.
type Transport interface {
	Start(ctx context.Context, onBooking BookingHandler) error
	Stop(ctx context.Context) error
	ExecuteOrder(ctx context.Context, p OrderPayload) (string, error)
}
