// cc-swapper switches Claude Code between saved subscription accounts on macOS.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	liveSvc   = "Claude Code-credentials" // Claude Code's own keychain item
	storeSvc  = "cc-swapper"
	storeAcct = "accounts"
)

const help = `cc-swapper: switch Claude Code between saved accounts (macOS)

  cc-swapper add                 save the account Claude Code is logged in to now
  cc-swapper login               log in to another account and save it (current login untouched)
  cc-swapper list [-u]           list saved accounts (* = active); -u adds usage
  cc-swapper use <n|email>       switch to an account
  cc-swapper next                switch to the account with the most usage left
  cc-swapper rm <n|email>        forget a saved account
  cc-swapper watch [-t 90] [-i 5m]
                                 switch automatically when the active account reaches -t percent
`

func main() {
	if runtime.GOOS != "darwin" {
		fmt.Fprintln(os.Stderr, "cc-swapper only supports macOS")
		os.Exit(1)
	}
	if len(os.Args) < 2 {
		fmt.Print(help)
		os.Exit(2)
	}
	cmd, args := os.Args[1], os.Args[2:]
	need := func(n int) {
		if len(args) != n {
			fmt.Print(help)
			os.Exit(2)
		}
	}
	var err error
	switch cmd {
	case "add":
		err = cmdAdd()
	case "login":
		err = cmdLogin()
	case "list", "ls":
		err = cmdList(args)
	case "use":
		need(1)
		err = cmdUse(args[0])
	case "next":
		err = cmdNext()
	case "rm":
		need(1)
		err = cmdRm(args[0])
	case "watch":
		err = cmdWatch(args)
	case "help", "-h", "--help":
		fmt.Print(help)
	default:
		fmt.Print(help)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "cc-swapper:", err)
		os.Exit(1)
	}
}

func home() string {
	h, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, "cc-swapper: no home directory:", err)
		os.Exit(1)
	}
	return h
}

func claudeJSONPath() string { return filepath.Join(home(), ".claude.json") }

// --- store: every saved account, in one keychain item ---

// shortcut: keyed by email, so one email in two organisations keeps only the last one saved.
// Key by email+organizationUuid if that ever matters.
type entry struct {
	OAuth   json.RawMessage `json:"oauth"`   // Claude Code's claudeAiOauth blob
	Account json.RawMessage `json:"account"` // ~/.claude.json oauthAccount
}

type store map[string]entry

func loadStore() (store, error) {
	b, err := kcRead(storeSvc, storeAcct)
	if errors.Is(err, errNotFound) {
		return store{}, nil
	}
	if err != nil {
		return nil, err
	}
	st := store{}
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, fmt.Errorf("parsing saved accounts: %w", err)
	}
	return st, nil
}

func saveStore(st store) error {
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return kcWrite(storeSvc, storeAcct, b)
}

func (st store) keys() []string {
	ks := make([]string, 0, len(st))
	for k := range st {
		ks = append(ks, k)
	}
	slices.Sort(ks)
	return ks
}

// resolve accepts a 1-based index from `list` or an email.
func (st store) resolve(arg string) (string, error) {
	if _, ok := st[arg]; ok {
		return arg, nil
	}
	ks := st.keys()
	if n, err := strconv.Atoi(arg); err == nil && n >= 1 && n <= len(ks) {
		return ks[n-1], nil
	}
	return "", fmt.Errorf("no saved account %q (see `cc-swapper list`)", arg)
}

type oauthTok struct {
	AccessToken  string `json:"accessToken"`
	RefreshToken string `json:"refreshToken"`
	ExpiresAt    int64  `json:"expiresAt"`
	// When the refresh token dies; renewals never push it later, only a new login does.
	RefreshExpiresAt int64  `json:"refreshTokenExpiresAt"`
	AccountUUID      string `json:"accountUuid"`
	Plan             string `json:"subscriptionType"`
}

// loginExpiry describes when an account's login runs out ("" when unknown).
func loginExpiry(ms int64, now time.Time) string {
	if ms <= 0 {
		return ""
	}
	t := time.UnixMilli(ms)
	left := t.Sub(now)
	switch {
	case left <= 0:
		return "login EXPIRED: run cc-swapper login"
	case left < 7*24*time.Hour:
		return "login expires in " + humanDur(left) + ": run cc-swapper login"
	default:
		return "login ok until " + t.Local().Format("Jan 2")
	}
}

func humanDur(d time.Duration) string {
	if d >= 24*time.Hour {
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
	return fmt.Sprintf("%dh", int(d.Hours()))
}

func tokenOf(raw json.RawMessage) (t oauthTok) {
	json.Unmarshal(raw, &t)
	return t
}

type acctInfo struct {
	Email       string `json:"emailAddress"`
	AccountUUID string `json:"accountUuid"`
}

func infoOf(raw json.RawMessage) (a acctInfo) {
	json.Unmarshal(raw, &a)
	return a
}

// readLive returns Claude Code's keychain item, parsed and raw (nil raw when absent).
func readLive() (map[string]json.RawMessage, []byte, error) {
	live := map[string]json.RawMessage{}
	raw, err := kcRead(liveSvc, keychainUser())
	if errors.Is(err, errNotFound) {
		return live, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	if err := json.Unmarshal(raw, &live); err != nil {
		return nil, nil, fmt.Errorf("parsing Claude Code's keychain item: %w", err)
	}
	return live, raw, nil
}

func activeEmail() string {
	a, _ := readOAuthAccount(claudeJSONPath())
	return infoOf(a).Email
}

// captureLive copies the live login into st and returns its email ("" when logged out).
func captureLive(st store, live map[string]json.RawMessage) (string, error) {
	acct, err := readOAuthAccount(claudeJSONPath())
	if err != nil {
		return "", err
	}
	info, oauth := infoOf(acct), live["claudeAiOauth"]
	if info.Email == "" || len(oauth) == 0 || string(oauth) == "null" {
		return "", nil
	}
	if t := tokenOf(oauth); t.AccountUUID != "" && info.AccountUUID != "" && t.AccountUUID != info.AccountUUID {
		return "", errors.New("Claude Code's token and ~/.claude.json name different accounts; open claude, check /status, then retry")
	}
	st[info.Email] = entry{oauth, acct}
	return info.Email, nil
}

// switchTo makes a saved account the live one. The outgoing account is saved first,
// because Claude Code may have rotated its refresh token since we last stored it.
func switchTo(arg string) (target string, changed bool, err error) {
	err = withLocks(func() error {
		st, err := loadStore()
		if err != nil {
			return err
		}
		if target, err = st.resolve(arg); err != nil {
			return err
		}
		live, origLive, err := readLive()
		if err != nil {
			return err
		}
		cur, err := captureLive(st, live)
		if err != nil {
			return err
		}
		if cur != "" {
			if err := saveStore(st); err != nil {
				return err
			}
		}
		if target == cur {
			return nil
		}
		if err := setLive(live, origLive, st[target]); err != nil {
			return err
		}
		changed = true
		return nil
	})
	return target, changed, err
}

// setLive makes e Claude Code's login, keeping the item's other keys. Call under withLocks.
func setLive(live map[string]json.RawMessage, origLive []byte, e entry) error {
	live["claudeAiOauth"] = e.OAuth
	b, err := json.Marshal(live)
	if err != nil {
		return err
	}
	if err := kcWrite(liveSvc, keychainUser(), b); err != nil {
		return err
	}
	if err := setOAuthAccount(claudeJSONPath(), e.Account); err != nil {
		if origLive != nil {
			if rerr := kcWrite(liveSvc, keychainUser(), origLive); rerr != nil {
				return fmt.Errorf("%v; restoring the previous login also failed: %v", err, rerr)
			}
		}
		return err
	}
	return nil
}

// --- commands ---

func cmdAdd() error {
	return withLocks(func() error {
		st, err := loadStore()
		if err != nil {
			return err
		}
		live, _, err := readLive()
		if err != nil {
			return err
		}
		email, err := captureLive(st, live)
		if err != nil {
			return err
		}
		if email == "" {
			return errors.New("Claude Code isn't logged in; run `claude`, log in, then retry (or use `cc-swapper login`)")
		}
		if err := saveStore(st); err != nil {
			return err
		}
		fmt.Printf("saved %s (%d saved)\n", email, len(st))
		return nil
	})
}

func cmdLogin() error {
	claude, err := exec.LookPath("claude")
	if err != nil {
		return errors.New("claude not found on PATH")
	}
	dir, err := os.MkdirTemp("", "cc-swapper-login-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if dir, err = filepath.EvalSymlinks(dir); err != nil { // Claude Code hashes this exact string
		return err
	}
	sum := sha256.Sum256([]byte(dir))
	svc := liveSvc + "-" + hex.EncodeToString(sum[:])[:8]
	defer kcDelete(svc, keychainUser())

	fmt.Println("Starting Claude Code in a throwaway profile. Log in with the account to add, then type /exit.")
	cmd := exec.Command(claude)
	cmd.Env = append(withoutEnv(os.Environ(), "CLAUDE_CONFIG_DIR", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN"),
		"CLAUDE_CONFIG_DIR="+dir)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.Run() // its exit code doesn't matter; whether a login landed does

	raw, err := kcRead(svc, keychainUser())
	if errors.Is(err, errNotFound) {
		return errors.New("no login found in the throwaway profile; did /login finish before you exited?")
	}
	if err != nil {
		return err
	}
	var creds map[string]json.RawMessage
	if err := json.Unmarshal(raw, &creds); err != nil {
		return fmt.Errorf("parsing new login: %w", err)
	}
	acct, err := readOAuthAccount(filepath.Join(dir, ".claude.json"))
	if err != nil {
		return fmt.Errorf("reading new login's profile: %w", err)
	}
	email := infoOf(acct).Email
	if email == "" || len(creds["claudeAiOauth"]) == 0 {
		return errors.New("the throwaway profile has no complete login")
	}
	return withLocks(func() error {
		st, err := loadStore()
		if err != nil {
			return err
		}
		e := entry{creds["claudeAiOauth"], acct}
		st[email] = e
		if err := saveStore(st); err != nil {
			return err
		}
		if email == activeEmail() {
			// Re-login of the account in use: replace the live token too, or the next
			// swap would save the old live token over this fresh one.
			live, origLive, err := readLive()
			if err != nil {
				return err
			}
			if err := setLive(live, origLive, e); err != nil {
				return err
			}
			fmt.Printf("renewed %s, the active account. Restart open claude sessions to use the new login.\n", email)
			return nil
		}
		fmt.Printf("saved %s (%d saved). Switch with `cc-swapper use %s`.\n", email, len(st), email)
		return nil
	})
}

func withoutEnv(env []string, names ...string) []string {
	return slices.DeleteFunc(env, func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return slices.Contains(names, k)
	})
}

func cmdList(args []string) error {
	fs := flag.NewFlagSet("list", flag.ExitOnError)
	withUsage := fs.Bool("u", false, "show usage for each account")
	fs.Parse(args)
	st, err := loadStore()
	if err != nil {
		return err
	}
	active := activeEmail()
	var us map[string]*usage
	if *withUsage {
		us, _ = pollAll(st, active)
	}
	if len(st) == 0 {
		fmt.Println("no saved accounts yet; run `cc-swapper add`")
	}
	live, _, _ := readLive()
	now := time.Now()
	for i, k := range st.keys() {
		mark := " "
		tok := tokenOf(st[k].OAuth)
		if k == active {
			mark = "*"
			if lt := tokenOf(live["claudeAiOauth"]); lt.RefreshExpiresAt > 0 {
				tok.RefreshExpiresAt = lt.RefreshExpiresAt // the live copy is newest
			}
		}
		fmt.Printf("%s %d  %-34s %-5s", mark, i+1, k, tok.Plan)
		if *withUsage {
			fmt.Print("  ", describe(us[k], now))
		}
		fmt.Println("  " + loginExpiry(tok.RefreshExpiresAt, now))
	}
	if _, ok := st[active]; active != "" && !ok {
		fmt.Printf("\nactive account %s isn't saved yet; run `cc-swapper add`\n", active)
	}
	return nil
}

func cmdUse(arg string) error {
	target, changed, err := switchTo(arg)
	if err != nil {
		return err
	}
	if !changed {
		fmt.Println("already using", target)
		return nil
	}
	fmt.Printf("switched to %s. Open claude sessions pick it up within ~30s; restart them to be sure.\n", target)
	for _, v := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN"} {
		if os.Getenv(v) != "" {
			fmt.Fprintf(os.Stderr, "warning: %s is set and overrides the swapped login; unset it.\n", v)
		}
	}
	return nil
}

func cmdNext() error {
	st, err := loadStore()
	if err != nil {
		return err
	}
	active := activeEmail()
	us, _ := pollAll(st, active)
	best, ok := pickBest(st.keys(), scores(us), active, 100)
	if !ok { // fall back to any account whose usage we couldn't read
		for _, k := range st.keys() {
			if _, known := us[k]; k != active && !known {
				best, ok = k, true
				break
			}
		}
	}
	if !ok {
		return errors.New("no other account has usage left")
	}
	return cmdUse(best)
}

func cmdRm(arg string) error {
	return withStoreLock(func() error {
		st, err := loadStore()
		if err != nil {
			return err
		}
		k, err := st.resolve(arg)
		if err != nil {
			return err
		}
		if k == activeEmail() {
			return fmt.Errorf("%s is the active account; switch to another one first", k)
		}
		delete(st, k)
		if err := saveStore(st); err != nil {
			return err
		}
		fmt.Printf("removed %s. Its login is still valid; sign out at claude.ai to revoke it.\n", k)
		return nil
	})
}
