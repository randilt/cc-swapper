package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

func readOAuthAccount(path string) (json.RawMessage, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var m struct {
		OAuthAccount json.RawMessage `json:"oauthAccount"`
	}
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}
	if string(m.OAuthAccount) == "null" {
		return nil, nil
	}
	return m.OAuthAccount, nil
}

// setOAuthAccount rewrites only the oauthAccount value in ~/.claude.json, atomically.
func setOAuthAccount(path string, acct json.RawMessage) error {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real // keep a dotfiles symlink intact
	}
	orig, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, acct, "  ", "  "); err != nil {
		return err
	}
	out, err := replaceKey(orig, "oauthAccount", pretty.Bytes())
	if err != nil {
		return err
	}
	if err := os.WriteFile(path+".cc-swapper.bak", orig, 0o600); err != nil {
		return err
	}
	return writeAtomic(path, out)
}

// replaceKey swaps the value of a top-level key and leaves every other byte untouched.
func replaceKey(data []byte, key string, val []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, errors.New("not a JSON object")
	}
	members := 0
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, err
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, err
		}
		members++
		if t == key {
			end := int(dec.InputOffset())
			start := end - len(raw)
			return bytes.Join([][]byte{data[:start], val, data[end:]}, nil), nil
		}
	}
	// Key absent: insert it as the first member.
	k, _ := json.Marshal(key)
	ins := "\n  " + string(k) + ": " + string(val)
	if members > 0 {
		ins += ","
	}
	i := bytes.IndexByte(data, '{') + 1
	return bytes.Join([][]byte{data[:i], []byte(ins), data[i:]}, nil), nil
}

func writeAtomic(path string, data []byte) error {
	mode := os.FileMode(0o600)
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".cc-swapper-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), mode); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
