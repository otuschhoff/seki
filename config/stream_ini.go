package config

import (
	"bufio"
	"cmp"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/otuschhoff/seki/charset"
)

func isSecretKey(key string) bool {
	lk := strings.ToLower(key)
	for _, tok := range []string{"password", "passwd", "pwd", "secret", "token"} {
		if strings.Contains(lk, tok) {
			return true
		}
	}
	return false
}

func decodeINIBytes(raw []byte) string {
	const (
		utf16BOMLen = 2
		utf8BOMLen  = 3
	)
	switch {
	case len(raw) >= utf16BOMLen && raw[0] == 0xFE && raw[1] == 0xFF:
		return charset.DecodeUTF16BE(raw[utf16BOMLen:])
	case len(raw) >= utf16BOMLen && raw[0] == 0xFF && raw[1] == 0xFE:
		return charset.DecodeUTF16LE(raw[utf16BOMLen:])
	case len(raw) >= utf8BOMLen && raw[0] == 0xEF && raw[1] == 0xBB && raw[2] == 0xBF:
		return string(raw[utf8BOMLen:])
	default:
		return string(raw)
	}
}

func parseINISections(text string) (map[string]map[string]string, error) {
	sections := make(map[string]map[string]string)
	curSec := ""
	sc := bufio.NewScanner(strings.NewReader(text))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			curSec = strings.TrimSpace(line[1 : len(line)-1])
			if sections[curSec] == nil {
				sections[curSec] = make(map[string]string)
			}
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok || curSec == "" {
			continue
		}
		key := strings.TrimSpace(k)
		if isSecretKey(key) {
			continue // never import plaintext passwords/secrets/tokens
		}
		secMap := sections[curSec]
		if secMap == nil {
			secMap = make(map[string]string)
			sections[curSec] = secMap
		}
		secMap[key] = strings.TrimSpace(v)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("scan ini: %w", err)
	}
	return sections, nil
}

func parseINITerminal(sec string, kv map[string]string, sections map[string]map[string]string, defaultPort int) (TerminalConfig, bool, error) {
	if kv["GID"] == "" || kv["BaseTerminal"] != "" {
		// Skip non-terminal sections and RS-485 sub-terminals (which share their master's IP/range).
		return TerminalConfig{}, false, nil
	}
	var adapterKV map[string]string
	ip := kv["IPAddress"]
	if ip == "" && kv["NetworkAdapter"] != "" {
		adapterKV = sections[kv["NetworkAdapter"]]
		if adapterKV != nil {
			ip = adapterKV["AdapterIPAddress"]
		}
	}
	if ip == "" {
		return TerminalConfig{}, false, nil
	}

	gid, err := strconv.Atoi(kv["GID"])
	if err != nil {
		return TerminalConfig{}, false, fmt.Errorf("section [%s] invalid GID %q: %w", sec, kv["GID"], err)
	}
	did, err := parseOptionalINIInt(sec, "DID", kv["DID"], 0)
	if err != nil {
		return TerminalConfig{}, false, err
	}
	port, err := parseOptionalINIInt(sec, "Port", kv["Port"], defaultPort)
	if err != nil {
		return TerminalConfig{}, false, err
	}

	subEnabled, rangeEnd := parseINISubRange(kv, adapterKV, did)
	bps := 0
	if adapterKV != nil && adapterKV["BPS"] != "" {
		if v, parseErr := strconv.Atoi(adapterKV["BPS"]); parseErr == nil && v > 0 {
			bps = v
		}
	}
	flags := 0
	if subEnabled {
		flags |= FlagSubtermSupport
	}
	enc := parseINICharset(kv["CharacterSet"])
	name := kv["Name"]
	if name == "" {
		name = sec
	}
	disabled := strings.EqualFold(kv["TemporarilyDisabled"], "Y") ||
		(adapterKV != nil && strings.EqualFold(adapterKV["TemporarilyDisabled"], "Y"))

	return TerminalConfig{
		Name:             name,
		IP:               ip,
		Port:             port,
		GID:              gid,
		DID:              did,
		DeviceRangeStart: did,
		DeviceRangeEnd:   rangeEnd,
		Model:            kv["Type"],
		ProgramNumber:    kv["ProgramNumber"],
		BPS:              bps,
		Mode:             parseINISerialMode(adapterKV),
		Type:             parseINIInterfaceType(adapterKV),
		Flags:            flags,
		Encoding:         enc,
		Disabled:         disabled,
	}, true, nil
}

func parseOptionalINIInt(sec, field, raw string, fallback int) (int, error) {
	if raw == "" {
		return fallback, nil
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("section [%s] invalid %s %q: %w", sec, field, raw, err)
	}
	return v, nil
}

func parseINISubRange(kv, adapterKV map[string]string, did int) (bool, int) {
	src := kv
	if adapterKV != nil {
		// When a NETWORKADAPTER section is present, its SubterminalSupportEnabled/Range
		// is authoritative (the TERMINAL section may advertise hardware capability even when disabled).
		src = adapterKV
	}
	subEnabled := strings.EqualFold(src["SubterminalSupportEnabled"], "Y")
	rangeEnd := did
	if subEnabled && src["SubterminalsRange"] != "" {
		if r, err := strconv.Atoi(src["SubterminalsRange"]); err == nil && r > rangeEnd {
			rangeEnd = r
		}
	}
	return subEnabled, rangeEnd
}

func parseINICharset(raw string) charset.Encoding {
	if strings.Contains(raw, "SpecialEncoding") || strings.Contains(raw, string(charset.DIN66003)) {
		return charset.DIN66003
	}
	return charset.ISO88591
}

// ImportStreamINI parses a stream*.ini stream configuration file (supporting UTF-16BE,
// UTF-16LE, and UTF-8/ASCII encodings, and stripping any plaintext *Password* fields)
// and produces a clean Config struct.
func ImportStreamINI(path, clientName, streamName string) (Config, error) {
	//nolint:gosec // G304: path is an operator-supplied stream.ini import path
	raw, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read ini %q: %w", path, err)
	}
	sections, err := parseINISections(decodeINIBytes(raw))
	if err != nil {
		return Config{}, fmt.Errorf("parse ini %q: %w", path, err)
	}

	cfg := DefaultConfig()
	cfg.ClientName = clientName
	cfg.StreamName = streamName
	cfg.AppPush.ClientName = clientName
	cfg.AppPush.StreamName = streamName
	cfg.Terminals = nil

	secNames := make([]string, 0, len(sections))
	for sec := range sections {
		secNames = append(secNames, sec)
	}
	slices.Sort(secNames)

	defaultPort := applyHostSection(&cfg, sections)

	for _, sec := range secNames {
		kv := sections[sec]
		if hip := kv["HostIPAddress"]; hip != "" {
			cfg.HostIP = hip
		}
		if bl := kv["Blacklist"]; bl != "" {
			cfg.AppPush.Blacklist = splitINIList(bl)
		}
		tc, ok, parseErr := parseINITerminal(sec, kv, sections, defaultPort)
		if parseErr != nil {
			return Config{}, parseErr
		}
		if ok {
			cfg.Terminals = append(cfg.Terminals, tc)
		}
	}
	sortTerminals(cfg.Terminals)
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		return Config{}, fmt.Errorf("validate imported ini %q: %w", path, err)
	}
	return cfg, nil
}

func applyHostSection(cfg *Config, sections map[string]map[string]string) int {
	if hostSec := sections["HOST"]; hostSec != nil {
		if p, err := strconv.Atoi(hostSec["UDPPort"]); err == nil && p > 0 {
			cfg.UDPListen = fmt.Sprintf(":%d", p)
			return p
		}
	}
	return DefaultUDPPort
}

func sortTerminals(terminals []TerminalConfig) {
	slices.SortFunc(terminals, func(a, b TerminalConfig) int {
		if c := cmp.Compare(a.GID, b.GID); c != 0 {
			return c
		}
		if c := cmp.Compare(a.DID, b.DID); c != 0 {
			return c
		}
		return cmp.Compare(a.Name, b.Name)
	})
}

func splitINIList(s string) []string {
	var list []string
	for tok := range strings.SplitSeq(s, ";") {
		if tok = strings.TrimSpace(tok); tok != "" {
			list = append(list, tok)
		}
	}
	return list
}

// parseINISerialMode maps INI Databits/Parity/Stopbits keys into a ConfigData Mode bitmask.
// Returns 0 (so ApplyDefaults fills Mode7E1) if no serial mode keys are present.
func parseINISerialMode(adapterKV map[string]string) int {
	if adapterKV == nil {
		return 0
	}
	dbStr := strings.TrimSpace(adapterKV["Databits"])
	parStr := strings.ToLower(strings.TrimSpace(adapterKV["Parity"]))
	sbStr := strings.TrimSpace(adapterKV["Stopbits"])
	if dbStr == "" && parStr == "" && sbStr == "" {
		return 0
	}
	return ModeBase | parseINIDataBits(dbStr) | parseINIParity(parStr) | parseINIStopBits(sbStr)
}

func parseINIDataBits(s string) int {
	if s == "8" {
		return ModeDataBits8
	}
	return ModeDataBits7
}

func parseINIParity(s string) int {
	switch s {
	case "0", "none", "n":
		return ModeParityNone
	case "1", "odd", "o":
		return ModeParityOdd
	default:
		return ModeParityEven
	}
}

func parseINIStopBits(s string) int {
	if s == "2" {
		return ModeStopBits2
	}
	return ModeStopBits1
}

// parseINIInterfaceType maps INI SerialInterfaceType values (RS232/RS485) into ConfigData Type codes.
func parseINIInterfaceType(adapterKV map[string]string) int {
	if adapterKV == nil {
		return 0
	}
	raw := strings.ToLower(strings.TrimSpace(adapterKV["SerialInterfaceType"]))
	if raw == "" {
		raw = strings.ToLower(strings.TrimSpace(adapterKV["InterfaceType"]))
	}
	switch raw {
	case "1", "rs485_4", "rs485-4", "rs485 4-wire":
		return TypeRS485FourWire
	case "3", "rs485_2", "rs485-2", "rs485 2-wire":
		return TypeRS485TwoWire
	default:
		return TypeRS232
	}
}
