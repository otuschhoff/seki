package termproto

import (
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/otuschhoff/seki/internal/fsutil"
)

const seqStateFileName = "terminal_seq.json"

type terminalSeqSnapshot struct {
	LastRecvSeq map[string]uint16 `json:"last_recv_seq"`
}

func seqStatePath(dataDir string) string {
	if dataDir == "" {
		return ""
	}
	return filepath.Join(dataDir, seqStateFileName)
}

func loadTerminalSeqState(dataDir string, logger *slog.Logger) map[string]uint16 {
	path := seqStatePath(dataDir)
	if path == "" {
		return nil
	}
	//nolint:gosec // G304: path is strictly filepath.Join(cfg.DataDir, "terminal_seq.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) && logger != nil {
			logger.Warn("failed reading terminal sequence state; starting fresh", "path", path, "err", err)
		}
		return nil
	}
	var snap terminalSeqSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		if logger != nil {
			logger.Warn("corrupt terminal sequence state; starting fresh", "path", path, "err", err)
		}
		return nil
	}
	return snap.LastRecvSeq
}

func saveTerminalSeqState(dataDir string, seqByTID map[string]uint16, logger *slog.Logger) {
	path := seqStatePath(dataDir)
	if path == "" || len(seqByTID) == 0 {
		return
	}
	if err := os.MkdirAll(dataDir, fsutil.DirPerm); err != nil {
		if logger != nil {
			logger.Warn("failed creating data dir for terminal sequence state", "dir", dataDir, "err", err)
		}
		return
	}
	raw, err := json.Marshal(terminalSeqSnapshot{LastRecvSeq: seqByTID})
	if err != nil {
		if logger != nil {
			logger.Warn("failed encoding terminal sequence state", "err", err)
		}
		return
	}
	if err := fsutil.AtomicWriteFile(path, raw, fsutil.FilePerm); err != nil && logger != nil {
		logger.Warn("failed saving terminal sequence state", "path", path, "err", err)
	}
}
