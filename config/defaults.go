package config

import (
	"github.com/otuschhoff/seki/charset"
)

const (
	defaultTerminalModel         = "TermProto Terminal Type-B"
	defaultProgramNumber       = "751-00-X-001"
	defaultSubRangeLegacy   = 8
	defaultSubRangeExtended = 16
	defaultSiteBGID        = 3
	defaultSiteBSecondDID  = 2
	defaultSiteBThirdDID   = 3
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
			ReconnectDelay:  Duration(DefaultReconnectDelay),
			ResponseTimeout: Duration(DefaultResponseTimeout),
		},
		Timings: TimingConfig{
			AckTimeout:        Duration(DefaultAckTimeout),
			MaxRetries:        DefaultMaxRetries,
			AliveTimeout:      Duration(DefaultAliveTimeout),
			ConfigPollTimeout: DefaultPollTimeoutMS,
		},
		Terminals: []TerminalConfig{
			{Name: "SiteA-AC-0000", IP: "192.0.2.101", Port: DefaultUDPPort, GID: 0, DID: 0, DeviceRangeStart: 0, DeviceRangeEnd: defaultSubRangeLegacy, Model: "AccessCtrl-9290", ProgramNumber: "660-00-X-001", BPS: DefaultBPS, Mode: Mode7E1, Type: TypeRS485TwoWire, Flags: FlagSubtermSupport, Encoding: charset.ISO88591},
			{Name: "SiteA-AC-0100", IP: "192.0.2.102", Port: DefaultUDPPort, GID: 1, DID: 0, DeviceRangeStart: 0, DeviceRangeEnd: defaultSubRangeExtended, Model: "AccessCtrl-AC3", ProgramNumber: "666-00-X-001", BPS: DefaultBPS, Mode: Mode7E1, Type: TypeRS485TwoWire, Flags: FlagSubtermSupport, Encoding: charset.ISO88591},
			{Name: "SiteB-Term-0301", IP: "198.51.100.11", Port: DefaultUDPPort, GID: defaultSiteBGID, DID: 1, DeviceRangeStart: 1, DeviceRangeEnd: 1, Model: defaultTerminalModel, ProgramNumber: defaultProgramNumber, BPS: DefaultBPS, Mode: Mode7E1, Type: TypeRS232, Flags: 0, Encoding: charset.ISO88591},
			{Name: "SiteB-Term-0302", IP: "198.51.100.12", Port: DefaultUDPPort, GID: defaultSiteBGID, DID: defaultSiteBSecondDID, DeviceRangeStart: defaultSiteBSecondDID, DeviceRangeEnd: defaultSiteBSecondDID, Model: defaultTerminalModel, ProgramNumber: defaultProgramNumber, BPS: DefaultBPS, Mode: Mode7E1, Type: TypeRS232, Flags: 0, Encoding: charset.ISO88591},
			{Name: "SiteB-Term-0303", IP: "198.51.100.13", Port: DefaultUDPPort, GID: defaultSiteBGID, DID: defaultSiteBThirdDID, DeviceRangeStart: defaultSiteBThirdDID, DeviceRangeEnd: defaultSiteBThirdDID, Model: defaultTerminalModel, ProgramNumber: defaultProgramNumber, BPS: DefaultBPS, Mode: Mode7E1, Type: TypeRS232, Flags: 0, Encoding: charset.ISO88591},
		},
	}
}
