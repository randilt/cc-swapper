package main

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"regexp"
	"strings"
)

const securityBin = "/usr/bin/security"

// `security -i` reads stdin into a ~4 KB line buffer and silently splits longer lines.
const stdinLineMax = 4000

var errNotFound = errors.New("keychain item not found")

var safeName = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)

// keychainUser mirrors how Claude Code names the account on its keychain item.
func keychainUser() string {
	n := os.Getenv("USER")
	if n == "" {
		if u, err := user.Current(); err == nil {
			n = u.Username
		}
	}
	if !safeName.MatchString(n) {
		return "claude-code-user"
	}
	return n
}

func kcRead(svc, acct string) ([]byte, error) {
	out, err := exec.Command(securityBin, "find-generic-password", "-a", acct, "-s", svc, "-w").Output()
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() == 44 {
		return nil, errNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("reading keychain item %q: %w", svc, err)
	}
	return decodeSecret(out), nil
}

// decodeSecret undoes `security -w`, which prints hex when the secret isn't plain ASCII.
// Every secret we handle is a JSON object, so a leading '{' means plain text.
func decodeSecret(out []byte) []byte {
	out = bytes.TrimSuffix(out, []byte("\n"))
	if len(out) > 0 && out[0] != '{' {
		if b, err := hex.DecodeString(string(out)); err == nil {
			return b
		}
	}
	return out
}

func addLine(svc, acct, hexData string) string {
	return fmt.Sprintf("add-generic-password -U -a \"%s\" -s \"%s\" -X %s\n", acct, svc, hexData)
}

// kcWrite creates or updates an item the same way Claude Code does: through stdin when it
// fits, otherwise as an argument (briefly visible in `ps`, as Claude Code's own writes are).
func kcWrite(svc, acct string, data []byte) error {
	if !safeName.MatchString(acct) || strings.ContainsAny(svc, "\"\\\n") {
		return fmt.Errorf("unsafe keychain name %q / %q", svc, acct)
	}
	h := hex.EncodeToString(data)
	var cmd *exec.Cmd
	if line := addLine(svc, acct, h); len(line) <= stdinLineMax {
		cmd = exec.Command(securityBin, "-i")
		cmd.Stdin = strings.NewReader(line)
	} else {
		cmd = exec.Command(securityBin, "add-generic-password", "-U", "-a", acct, "-s", svc, "-X", h)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("writing keychain item %q: %v: %s", svc, err, bytes.TrimSpace(out))
	}
	// A corrupted token is unrecoverable, so prove the write landed intact.
	got, err := kcRead(svc, acct)
	if err != nil {
		return err
	}
	if !bytes.Equal(got, data) {
		return fmt.Errorf("keychain item %q did not read back intact", svc)
	}
	return nil
}

func kcDelete(svc, acct string) error {
	err := exec.Command(securityBin, "delete-generic-password", "-a", acct, "-s", svc).Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() == 44 {
		return nil
	}
	return err
}
