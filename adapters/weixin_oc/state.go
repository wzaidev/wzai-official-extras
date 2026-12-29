package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
)

const maxStateFileBytes = 1 << 20

type persistedState struct {
	SyncBuf       string            `json:"sync_buf"`
	ContextTokens map[string]string `json:"context_tokens,omitempty"`
}

func loadPersistedState(path string) (persistedState, error) {
	var st persistedState
	if path == "" {
		return st, os.ErrNotExist
	}
	info, err := os.Stat(path)
	if err != nil {
		return st, err
	}
	if info.IsDir() {
		return st, errors.New("state_file is a directory")
	}
	if info.Size() > maxStateFileBytes {
		return st, errors.New("state_file exceeds 1 MiB")
	}
	file, err := os.Open(path)
	if err != nil {
		return st, err
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, maxStateFileBytes+1))
	if err != nil {
		return st, err
	}
	if len(raw) > maxStateFileBytes {
		return st, errors.New("state_file exceeds 1 MiB")
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return st, nil
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return persistedState{}, err
	}
	return st, nil
}

// savePersistedStateAtomic writes JSON to a temp file in the same directory
// (0700 dir, 0600 file), fsyncs and renames it into place.
func savePersistedStateAtomic(path string, st persistedState) error {
	if path == "" {
		return errors.New("empty state path")
	}
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmp)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func (r *weixinRuntime) persistState() {
	path := r.cfg.StateFile.String()
	if path == "" {
		return
	}
	r.syncMu.Lock()
	sb := r.syncBuf
	r.syncMu.Unlock()
	r.ctxMu.Lock()
	ctxs := make(map[string]string, len(r.contexts))
	for k, v := range r.contexts {
		ctxs[k] = v
	}
	r.ctxMu.Unlock()
	if err := savePersistedStateAtomic(path, persistedState{SyncBuf: sb, ContextTokens: ctxs}); err != nil {
		r.logf("warn", "persist state failed: %v", err)
	}
}
