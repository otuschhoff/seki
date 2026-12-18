package config

import (
	"bufio"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/otuschhoff/seki/internal/charset"
)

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
			if strings.Contains(strings.ToLower(key), "password") {
				continue // never import plaintext FTP passwords
			}
			sections[curSec][key] = strings.TrimSpace(v)
		}
	}
	if err := sc.Err(); err != nil {
		return Config{}, fmt.Errorf("scan ini %q: %w", path, err)
	}

	for sec, kv := range sections {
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
			cfg.Terminals = append(cfg.Terminals, TerminalConfig{
				Name:             sec,
				IP:               ip,
				Port:             port,
				GID:              gid,
				DID:              did,
				DeviceRangeStart: did,
				DeviceRangeEnd:   did,
				Model:            kv["Type"],
				Encoding:         charset.ISO88591,
				Disabled:         strings.EqualFold(kv["TemporarilyDisabled"], "Y"),
			})
		}
	}
	cfg.applyDefaults()
	return cfg, nil
}
