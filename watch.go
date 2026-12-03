package main

import (
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os/exec"
	"time"
)

// pollAll fetches usage for every saved account, active first. Accounts whose usage
// couldn't be read are absent. The bool reports a rate limit (polling stops there).
func pollAll(st store, active string) (map[string]*usage, bool) {
	res := map[string]*usage{}
	keys := st.keys()
	if active != "" {
		keys = append([]string{active}, keys...)
	}
	for i, k := range keys {
		if i > 0 && k == active {
			continue
		}
		u, err := usageFor(st, k, active)
		var se statusErr
		if errors.As(err, &se) && se == http.StatusTooManyRequests {
			return res, true
		}
		if err != nil {
			log.Printf("%s: %v", k, err)
			continue
		}
		res[k] = u
	}
	return res, false
}

func usageFor(st store, k, active string) (*usage, error) {
	if k == active { // Claude Code owns the live token; only read it, never refresh it
		live, _, err := readLive()
		if err != nil {
			return nil, err
		}
		return getUsage(tokenOf(live["claudeAiOauth"]).AccessToken)
	}
	tok := tokenOf(st[k].OAuth)
	if tok.ExpiresAt > time.Now().Add(time.Minute).UnixMilli() {
		u, err := getUsage(tok.AccessToken)
		var se statusErr
		if !errors.As(err, &se) || se != http.StatusUnauthorized {
			return u, err
		}
	}
	access, err := refreshStored(k, tok.AccessToken)
	if err != nil {
		return nil, fmt.Errorf("%w (if this persists, re-add it with `cc-swapper login`)", err)
	}
	return getUsage(access)
}

// refreshStored renews a saved, inactive account's token and saves it before anything else.
func refreshStored(k, stale string) (string, error) {
	var access string
	err := withStoreLock(func() error {
		st, err := loadStore()
		if err != nil {
			return err
		}
		e, ok := st[k]
		if !ok {
			return errors.New("account was removed")
		}
		if k == activeEmail() {
			return errors.New("account became active; skipped refresh")
		}
		tok := tokenOf(e.OAuth)
		if tok.AccessToken != stale { // someone refreshed it meanwhile
			access = tok.AccessToken
			return nil
		}
		tr, err := refresh(tok.RefreshToken)
		if err != nil {
			return err
		}
		if e.OAuth, err = applyRefresh(e.OAuth, tr, time.Now()); err != nil {
			return err
		}
		st[k] = e
		access = tr.AccessToken
		if d := tr.refreshLifetime(); d > 0 {
			log.Printf("%s: renewed; server gives the new refresh token %s", k, humanDur(d))
		}
		return saveStore(st)
	})
	return access, err
}

func scores(us map[string]*usage) map[string]float64 {
	m := map[string]float64{}
	for k, u := range us {
		m[k] = u.score()
	}
	return m
}

// pickBest returns the non-active account with the lowest known usage below limit.
func pickBest(keys []string, scores map[string]float64, active string, limit float64) (string, bool) {
	best, ok := "", false
	for _, k := range keys {
		s, known := scores[k]
		if k == active || !known || s >= limit {
			continue
		}
		if !ok || s < scores[best] {
			best, ok = k, true
		}
	}
	return best, ok
}

// resetsAt is when the fuller window resets.
func (u *usage) resetsAt() (t time.Time) {
	for _, w := range []*window{u.FiveHour, u.SevenDay} {
		if w != nil && w.Utilization != nil && *w.Utilization == u.score() {
			t, _ = time.Parse(time.RFC3339, w.ResetsAt)
			break
		}
	}
	return t
}

// win renders one window as "5h 44% (18:10)": usage and when it resets.
func win(label string, w *window, now time.Time) string {
	if w == nil || w.Utilization == nil {
		return label + " -"
	}
	s := fmt.Sprintf("%s %.0f%%", label, *w.Utilization)
	if t, err := time.Parse(time.RFC3339, w.ResetsAt); err == nil {
		s += " (" + when(t, now) + ")"
	}
	return s
}

// when shows a time of day for today, and the weekday too otherwise.
func when(t, now time.Time) string {
	t, now = t.Local(), now.Local()
	if t.YearDay() == now.YearDay() && t.Year() == now.Year() {
		return t.Format("15:04")
	}
	return t.Format("Mon 15:04")
}

func describe(u *usage, now time.Time) string {
	if u == nil {
		return fmt.Sprintf("%-42s", "usage unknown")
	}
	return fmt.Sprintf("%-20s  %-20s", win("5h", u.FiveHour, now), win("7d", u.SevenDay, now))
}

func earliestReset(us map[string]*usage) string {
	var first time.Time
	for _, u := range us {
		if t := u.resetsAt(); !t.IsZero() && (first.IsZero() || t.Before(first)) {
			first = t
		}
	}
	if first.IsZero() {
		return "unknown"
	}
	return first.Local().Format("Mon 15:04")
}

func notify(msg string) {
	log.Print(msg)
	exec.Command("/usr/bin/osascript", "-e", "on run argv",
		"-e", `display notification (item 1 of argv) with title "cc-swapper"`,
		"-e", "end run", msg).Run()
}

// shortcut: fixed interval with doubling on 429; make it adaptive if rate limits become common.
func cmdWatch(args []string) error {
	fs := flag.NewFlagSet("watch", flag.ExitOnError)
	limit := fs.Float64("t", 90, "switch when the active account reaches this usage percent")
	every := fs.Duration("i", 5*time.Minute, "how often to check usage (min 1m)")
	fs.Parse(args)
	if *every < time.Minute {
		return errors.New("-i must be at least 1m")
	}
	log.Printf("checking usage every %s; switching at %.0f%%. Ctrl-C to stop.", *every, *limit)
	wait, warned := *every, false
	expiryWarned := map[string]bool{}
	for {
		st, err := loadStore()
		if err != nil {
			return err
		}
		active := activeEmail()
		for _, k := range st.keys() {
			exp := tokenOf(st[k].OAuth).RefreshExpiresAt
			if exp > 0 && time.Until(time.UnixMilli(exp)) < 7*24*time.Hour && !expiryWarned[k] {
				notify(k + ": " + loginExpiry(exp, time.Now()))
				expiryWarned[k] = true
			}
		}
		us, limited := pollAll(st, active)
		if limited {
			wait = min(wait*2, 30*time.Minute)
			log.Printf("usage endpoint rate-limited us; next check in %s", wait)
		} else {
			wait = *every
		}
		if u := us[active]; u != nil {
			log.Printf("%s: %s", active, describe(u, time.Now()))
			if u.score() < *limit {
				warned = false
			} else if best, ok := pickBest(st.keys(), scores(us), active, *limit); ok {
				if _, _, err := switchTo(best); err != nil {
					log.Printf("switch to %s failed: %v", best, err)
				} else {
					notify(fmt.Sprintf("%s reached %.0f%%. Switched to %s (%.0f%%).", active, u.score(), best, us[best].score()))
					warned = false
				}
			} else if !warned {
				notify(fmt.Sprintf("Every account is above %.0f%%. Next reset: %s.", *limit, earliestReset(us)))
				warned = true
			}
		}
		time.Sleep(wait)
	}
}
