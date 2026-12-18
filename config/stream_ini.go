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

// ImportStreamINI parses a stream*.ini stream configuration file (stripping any
// plaintext *Password* fields) and produces a clean Config struct.
func ImportStreamINI(path, clientName, streamName string) (Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return Config{}, fmt.Errorf("open ini %q: %w", path, err)
	}
	defer f.Close()

	cfg := DefaultConfig()
	cfg.ClientName = clientName
	cfg.StreamName = streamName
	cfg.AppPush.ClientName = clientName
	cfg.AppPush.StreamName = streamName
	cfg.Terminals = nil

	sections := make(map[string]map[string]string)
	curSec := ""
	sc := bufio.NewScanner(f)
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
			sections[curSec][key] = strings.TrimSpace(v)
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

	for _, sec := range secNames {
		kv := sections[sec]
		if hip := kv["HostIPAddress"]; hip != "" {
			cfg.HostIP = hip
		}
		if bl := kv["Blacklist"]; bl != "" {
			var list []string
			for _, tok := range strings.Split(bl, ";") {
				if tok = strings.TrimSpace(tok); tok != "" {
					list = append(list, tok)
				}
			}
			cfg.AppPush.Blacklist = list
		}
		if ip := kv["IPAddress"]; ip != "" && kv["GID"] != "" {
			if kv["BaseTerminal"] != "" {
				continue // RS-485 sub-terminals share their master controller's IP and DeviceRangeEnd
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
			port := DefaultUDPPort
			if kv["Port"] != "" {
				port, err = strconv.Atoi(kv["Port"])
				if err != nil {
					return Config{}, fmt.Errorf("section [%s] invalid Port %q: %w", sec, kv["Port"], err)
				}
			}
			rangeEnd := did
			if strings.EqualFold(kv["SubterminalSupportEnabled"], "Y") && kv["SubterminalsRange"] != "" {
				if r, err := strconv.Atoi(kv["SubterminalsRange"]); err == nil && r > rangeEnd {
					rangeEnd = r
				}
			}
			enc := charset.ISO88591
			if strings.Contains(kv["CharacterSet"], string(charset.DIN66003)) {
				enc = charset.DIN66003
			}
			cfg.Terminals = append(cfg.Terminals, TerminalConfig{
				Name:             sec,
				IP:               ip,
				Port:             port,
				GID:              gid,
				DID:              did,
				DeviceRangeStart: did,
				DeviceRangeEnd:   rangeEnd,
				Model:            kv["Type"],
				ProgramNumber:    kv["ProgramNumber"],
				Encoding:         enc,
				Disabled:         strings.EqualFold(kv["TemporarilyDisabled"], "Y"),
			})
		}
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
	cfg.applyDefaults()
	if err := cfg.Validate(); err != nil {
		return Config{}, fmt.Errorf("validate imported ini %q: %w", path, err)
	}
	return cfg, nil
}
