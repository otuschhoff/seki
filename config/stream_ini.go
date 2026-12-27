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

// ImportStreamINI parses a stream*.ini stream configuration file (supporting UTF-16BE,
// UTF-16LE, and UTF-8/ASCII encodings, and stripping any plaintext *Password* fields)
// and produces a clean Config struct.
func ImportStreamINI(path, clientName, streamName string) (Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read ini %q: %w", path, err)
	}
	var text string
	switch {
	case len(raw) >= 2 && raw[0] == 0xFE && raw[1] == 0xFF:
		text = charset.DecodeUTF16BE(raw[2:])
	case len(raw) >= 2 && raw[0] == 0xFF && raw[1] == 0xFE:
		text = charset.DecodeUTF16LE(raw[2:])
	case len(raw) >= 3 && raw[0] == 0xEF && raw[1] == 0xBB && raw[2] == 0xBF:
		text = string(raw[3:])
	default:
		text = string(raw)
	}

	cfg := DefaultConfig()
	cfg.ClientName = clientName
	cfg.StreamName = streamName
	cfg.AppPush.ClientName = clientName
	cfg.AppPush.StreamName = streamName
	cfg.Terminals = nil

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
		if k, v, ok := strings.Cut(line, "="); ok && curSec != "" {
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
	}
	if err := sc.Err(); err != nil {
		return Config{}, fmt.Errorf("scan ini %q: %w", path, err)
	}

	secNames := make([]string, 0, len(sections))
	for sec := range sections {
		secNames = append(secNames, sec)
	}
	slices.Sort(secNames)

	defaultPort := DefaultUDPPort
	if hostSec := sections["HOST"]; hostSec != nil {
		if p, err := strconv.Atoi(hostSec["UDPPort"]); err == nil && p > 0 {
			defaultPort = p
			cfg.UDPListen = fmt.Sprintf(":%d", p)
		}
	}

	for _, sec := range secNames {
		kv := sections[sec]
		if hip := kv["HostIPAddress"]; hip != "" {
			cfg.HostIP = hip
		}
		if bl := kv["Blacklist"]; bl != "" {
			var list []string
			for tok := range strings.SplitSeq(bl, ";") {
				if tok = strings.TrimSpace(tok); tok != "" {
					list = append(list, tok)
				}
			}
			cfg.AppPush.Blacklist = list
		}
		if kv["GID"] == "" {
			continue
		}
		if kv["BaseTerminal"] != "" {
			continue // RS-485 sub-terminals share their master controller's IP and DeviceRangeEnd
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
			continue
		}
		gid, err := strconv.Atoi(kv["GID"])
		if err != nil {
			return Config{}, fmt.Errorf("section [%s] invalid GID %q: %w", sec, kv["GID"], err)
		}
		did := 0
		if kv["DID"] != "" {
			did, err = strconv.Atoi(kv["DID"])
			if err != nil {
				return Config{}, fmt.Errorf("section [%s] invalid DID %q: %w", sec, kv["DID"], err)
			}
		}
		port := defaultPort
		if kv["Port"] != "" {
			port, err = strconv.Atoi(kv["Port"])
			if err != nil {
				return Config{}, fmt.Errorf("section [%s] invalid Port %q: %w", sec, kv["Port"], err)
			}
		}
		rangeStart := did
		rangeEnd := did
		var subEnabled bool
		var subRangeStr string
		if adapterKV != nil {
			// When a NETWORKADAPTER section is present, its SubterminalSupportEnabled/Range
			// is authoritative (the TERMINAL section may advertise hardware capability even when disabled).
			subEnabled = strings.EqualFold(adapterKV["SubterminalSupportEnabled"], "Y")
			subRangeStr = adapterKV["SubterminalsRange"]
		} else {
			subEnabled = strings.EqualFold(kv["SubterminalSupportEnabled"], "Y")
			subRangeStr = kv["SubterminalsRange"]
		}
		if subEnabled && subRangeStr != "" {
			if r, err := strconv.Atoi(subRangeStr); err == nil && r > rangeEnd {
				rangeEnd = r
			}
		}
		bps := 0
		if adapterKV != nil && adapterKV["BPS"] != "" {
			if v, err := strconv.Atoi(adapterKV["BPS"]); err == nil && v > 0 {
				bps = v
			}
		}
		mode := parseINISerialMode(adapterKV)
		ifType := parseINIInterfaceType(adapterKV)
		flags := 0
		if subEnabled {
			flags |= FlagSubtermSupport
		}
		enc := charset.ISO88591
		if strings.Contains(kv["CharacterSet"], string(charset.DIN66003)) {
			enc = charset.DIN66003
		}
		name := kv["Name"]
		if name == "" {
			name = sec
		}
		disabled := strings.EqualFold(kv["TemporarilyDisabled"], "Y") ||
			(adapterKV != nil && strings.EqualFold(adapterKV["TemporarilyDisabled"], "Y"))
		cfg.Terminals = append(cfg.Terminals, TerminalConfig{
			Name:             name,
			IP:               ip,
			Port:             port,
			GID:              gid,
			DID:              did,
			DeviceRangeStart: rangeStart,
			DeviceRangeEnd:   rangeEnd,
			Model:            kv["Type"],
			ProgramNumber:    kv["ProgramNumber"],
			BPS:              bps,
			Mode:             mode,
			Type:             ifType,
			Flags:            flags,
			Encoding:         enc,
			Disabled:         disabled,
		})
	}
	slices.SortFunc(cfg.Terminals, func(a, b TerminalConfig) int {
		if c := cmp.Compare(a.GID, b.GID); c != 0 {
			return c
		}
		if c := cmp.Compare(a.DID, b.DID); c != 0 {
			return c
		}
		return cmp.Compare(a.Name, b.Name)
	})
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		return Config{}, fmt.Errorf("validate imported ini %q: %w", path, err)
	}
	return cfg, nil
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
