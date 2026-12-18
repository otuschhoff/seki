package config

import (
	"time"

	"github.com/otuschhoff/seki/charset"
)

// DefaultConfig returns a ready-to-use configuration matching the
// sample TermProto terminals.
func DefaultConfig() Config {
	return Config{
		ClientName:   "EXAMPLE",
		StreamName:   "STREAM01",
		HostIP:       "192.0.2.10",
		Timezone:     DefaultTimezone,
		UDPListen:    ":30464",
		HelperListen: "127.0.0.1:3001",
		MetricsAddr:  "127.0.0.1:9100",
		DataDir:      "./data",
		StagingDir:   `C:\Terminaldaten`,
		ReadOnly:     false,
		ShutdownMode: ShutdownModeOffline,
		BackupTime:   "04:00",
		AppPush: AppPushConfig{
			Enabled:         true,
			TargetAddr:      "192.0.2.10:3005",
			ClientName:      "EXAMPLE",
			StreamName:      "STREAM01",
			RequireACK:      true,
			WireEncoding:    WireEncodingUTF16BE,
			Blacklist:       []string{"X", "S", "s", "O", ">", "Y", "G", "i", "f"},
			LineSeparator:   "\r\n",
			SpoolFile:       "stream01.booking",
			ReconnectDelay:  Duration(5 * time.Second),
			ResponseTimeout: Duration(10 * time.Second),
		},
		Timings: TimingConfig{
			AckTimeout:        Duration(3 * time.Second),
			MaxRetries:        3,
			AliveTimeout:      Duration(60 * time.Second),
			ConfigPollTimeout: DefaultPollTimeoutMS,
		},
		Terminals: []TerminalConfig{
			{Name: "SiteA-AC-0000", IP: "192.0.2.101", Port: DefaultUDPPort, GID: 0, DID: 0, DeviceRangeStart: 0, DeviceRangeEnd: 8, Model: "AccessCtrl-9290", ProgramNumber: "660-00-X-001", BPS: DefaultBPS, Mode: Mode7E1, Type: TypeRS485TwoWire, Flags: FlagSubtermSupport, Encoding: charset.ISO88591},
			{Name: "SiteA-AC-0100", IP: "192.0.2.102", Port: DefaultUDPPort, GID: 1, DID: 0, DeviceRangeStart: 0, DeviceRangeEnd: 16, Model: "AccessCtrl-AC3", ProgramNumber: "666-00-X-001", BPS: DefaultBPS, Mode: Mode7E1, Type: TypeRS485TwoWire, Flags: FlagSubtermSupport, Encoding: charset.ISO88591},
			{Name: "SiteB-Term-0301", IP: "198.51.100.11", Port: DefaultUDPPort, GID: 3, DID: 1, DeviceRangeStart: 1, DeviceRangeEnd: 1, Model: "TermProto Terminal Type-B", ProgramNumber: "751-00-X-001", BPS: DefaultBPS, Mode: Mode7E1, Type: TypeRS232, Flags: 0, Encoding: charset.ISO88591},
			{Name: "SiteB-Term-0302", IP: "198.51.100.12", Port: DefaultUDPPort, GID: 3, DID: 2, DeviceRangeStart: 2, DeviceRangeEnd: 2, Model: "TermProto Terminal Type-B", ProgramNumber: "751-00-X-001", BPS: DefaultBPS, Mode: Mode7E1, Type: TypeRS232, Flags: 0, Encoding: charset.ISO88591},
			{Name: "SiteB-Term-0303", IP: "198.51.100.13", Port: DefaultUDPPort, GID: 3, DID: 3, DeviceRangeStart: 3, DeviceRangeEnd: 3, Model: "TermProto Terminal Type-B", ProgramNumber: "751-00-X-001", BPS: DefaultBPS, Mode: Mode7E1, Type: TypeRS232, Flags: 0, Encoding: charset.ISO88591},
		},
	}
}
