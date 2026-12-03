package main

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReplaceKeyKeepsOtherBytes(t *testing.T) {
	in := "{\n  \"big\": 12345678901234567890,\n  \"oauthAccount\": {\n    \"emailAddress\": \"old@x\"\n  },\n  \"z\": [1, 2.50, {\"n\": null}]\n}\n"
	out, err := replaceKey([]byte(in), "oauthAccount", []byte(`{"emailAddress":"new@x"}`))
	if err != nil {
		t.Fatal(err)
	}
	want := "{\n  \"big\": 12345678901234567890,\n  \"oauthAccount\": {\"emailAddress\":\"new@x\"},\n  \"z\": [1, 2.50, {\"n\": null}]\n}\n"
	if string(out) != want {
		t.Fatalf("got\n%s\nwant\n%s", out, want)
	}
}

func TestReplaceKeyLastAndNumberValue(t *testing.T) {
	out, err := replaceKey([]byte(`{"a":1,"oauthAccount":42}`), "oauthAccount", []byte(`{"e":1}`))
	if err != nil || string(out) != `{"a":1,"oauthAccount":{"e":1}}` {
		t.Fatalf("got %s, %v", out, err)
	}
}

func TestReplaceKeyMissing(t *testing.T) {
	for _, in := range []string{`{"a":1}`, `{}`} {
		out, err := replaceKey([]byte(in), "oauthAccount", []byte(`{"e":"x"}`))
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(out, &m); err != nil {
			t.Fatalf("%s -> invalid JSON %s", in, out)
		}
		if m["oauthAccount"] == nil || (in != `{}` && m["a"] == nil) {
			t.Fatalf("%s -> %s", in, out)
		}
	}
}

func TestSetOAuthAccountFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), ".claude.json")
	orig := "{\n  \"projects\": {\"x\": 1},\n  \"oauthAccount\": {\n    \"emailAddress\": \"a@x\"\n  }\n}"
	os.WriteFile(p, []byte(orig), 0o600)
	if err := setOAuthAccount(p, json.RawMessage(`{"emailAddress":"b@x"}`)); err != nil {
		t.Fatal(err)
	}
	if a, _ := readOAuthAccount(p); infoOf(a).Email != "b@x" {
		t.Fatalf("email not swapped: %s", a)
	}
	if bak, _ := os.ReadFile(p + ".cc-swapper.bak"); string(bak) != orig {
		t.Fatal("backup missing or wrong")
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode changed to %v", fi.Mode())
	}
}

func TestAddLine(t *testing.T) {
	data := []byte(`{"u":"Rändïl ✓"}`)
	line := addLine("Claude Code-credentials", "bob", hex.EncodeToString(data))
	want := `add-generic-password -U -a "bob" -s "Claude Code-credentials" -X ` + hex.EncodeToString(data) + "\n"
	if line != want {
		t.Fatalf("got %q", line)
	}
}

func TestDecodeSecret(t *testing.T) {
	plain := []byte(`{"a":1}`)
	if got := decodeSecret(append(plain, '\n')); string(got) != string(plain) {
		t.Fatalf("plain: %s", got)
	}
	nonASCII := []byte(`{"u":"Rä"}`)
	if got := decodeSecret([]byte(hex.EncodeToString(nonASCII) + "\n")); string(got) != string(nonASCII) {
		t.Fatalf("hex: %s", got)
	}
}

func TestPickBest(t *testing.T) {
	keys := []string{"a", "b", "c", "d"}
	cases := []struct {
		scores map[string]float64
		want   string
		ok     bool
	}{
		{map[string]float64{"a": 95, "b": 40, "c": 10, "d": 10}, "c", true}, // lowest, tie -> first
		{map[string]float64{"a": 95, "b": 91, "c": 99}, "", false},          // all above limit, d unknown
		{map[string]float64{"a": 95}, "", false},                            // nothing known
		{map[string]float64{"a": 0, "b": 50}, "b", true},                    // active never picked
	}
	for _, c := range cases {
		got, ok := pickBest(keys, c.scores, "a", 90)
		if got != c.want || ok != c.ok {
			t.Errorf("%v: got %q %v", c.scores, got, ok)
		}
	}
}

func TestUsageScore(t *testing.T) {
	var u usage
	if err := json.Unmarshal([]byte(`{"five_hour":{"utilization":42.5,"resets_at":"2026-12-03T15:00:00Z"},"seven_day":{"utilization":null}}`), &u); err != nil {
		t.Fatal(err)
	}
	if u.score() != 42.5 || u.resetsAt().IsZero() {
		t.Fatalf("score %v reset %v", u.score(), u.resetsAt())
	}
}

func TestApplyRefresh(t *testing.T) {
	now := time.UnixMilli(1_000_000)
	in := json.RawMessage(`{"accessToken":"old","refreshToken":"rt1","expiresAt":1,"scopes":["a"],"subscriptionType":"max"}`)
	out, err := applyRefresh(in, &tokenResp{AccessToken: "new", ExpiresIn: 3600}, now)
	if err != nil {
		t.Fatal(err)
	}
	tok := tokenOf(out)
	if tok.AccessToken != "new" || tok.RefreshToken != "rt1" || tok.ExpiresAt != now.UnixMilli()+3_600_000 || tok.Plan != "max" {
		t.Fatalf("got %s", out)
	}
	out, _ = applyRefresh(in, &tokenResp{AccessToken: "n2", RefreshToken: "rt2"}, now)
	if tokenOf(out).RefreshToken != "rt2" {
		t.Fatalf("rotated refresh token not saved: %s", out)
	}
}

func TestResolve(t *testing.T) {
	st := store{"b@x": {}, "a@x": {}}
	for arg, want := range map[string]string{"1": "a@x", "2": "b@x", "b@x": "b@x"} {
		if got, err := st.resolve(arg); got != want || err != nil {
			t.Errorf("%s: got %q %v", arg, got, err)
		}
	}
	if _, err := st.resolve("3"); err == nil {
		t.Error("index out of range accepted")
	}
}

func TestLock(t *testing.T) {
	lockWait = 300 * time.Millisecond
	p := filepath.Join(t.TempDir(), "x.lock")
	if err := lock(p, time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := lock(p, time.Minute); err == nil || !strings.Contains(err.Error(), "held") {
		t.Fatalf("fresh lock not respected: %v", err)
	}
	old := time.Now().Add(-2 * time.Minute)
	os.Chtimes(p, old, old)
	if err := lock(p, time.Minute); err != nil {
		t.Fatalf("stale lock not taken over: %v", err)
	}
}

func TestWithoutEnv(t *testing.T) {
	got := withoutEnv([]string{"A=1", "CLAUDE_CONFIG_DIR=/x", "B=2"}, "CLAUDE_CONFIG_DIR")
	if strings.Join(got, ",") != "A=1,B=2" {
		t.Fatalf("got %v", got)
	}
}

// Writes and deletes a throwaway keychain item. Run with CC_SWAPPER_KEYCHAIN_TEST=1.
func TestKeychainRoundTrip(t *testing.T) {
	if os.Getenv("CC_SWAPPER_KEYCHAIN_TEST") == "" {
		t.Skip("set CC_SWAPPER_KEYCHAIN_TEST=1 to touch the real keychain")
	}
	const svc = "cc-swapper-selftest"
	defer kcDelete(svc, keychainUser())
	for _, n := range []int{100, 30000} { // stdin path, then the argv path
		data := []byte(`{"u":"Rändïl ✓","pad":"` + strings.Repeat("x", n) + `"}`)
		if err := kcWrite(svc, keychainUser(), data); err != nil {
			t.Fatalf("%d: %v", n, err)
		}
		if got, err := kcRead(svc, keychainUser()); err != nil || string(got) != string(data) {
			t.Fatalf("%d: read back %d bytes, %v", n, len(got), err)
		}
	}
	kcDelete(svc, keychainUser())
	if _, err := kcRead(svc, keychainUser()); err != errNotFound {
		t.Fatalf("after delete: %v", err)
	}
}

func TestLoginExpiry(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.Local)
	ms := func(d time.Duration) int64 { return now.Add(d).UnixMilli() }
	cases := map[int64]string{
		0:                       "",
		ms(-time.Hour):          "login EXPIRED: run cc-swapper login",
		ms(3 * 24 * time.Hour):  "login expires in 3d: run cc-swapper login",
		ms(5 * time.Hour):       "login expires in 5h: run cc-swapper login",
		ms(28 * 24 * time.Hour): "login ok until Dec 31",
	}
	for in, want := range cases {
		if got := loginExpiry(in, now); got != want {
			t.Errorf("%d: got %q want %q", in, got, want)
		}
	}
}

func TestApplyRefreshKeepsEarlierLoginDeadline(t *testing.T) {
	now := time.UnixMilli(1_000_000_000)
	in := json.RawMessage(`{"accessToken":"a","refreshToken":"r","refreshTokenExpiresAt":1000500000}`)
	for lifetime, want := range map[string]int64{
		`86400`:   1_000_500_000, // server offers later: keep the old deadline
		`"100"`:   1_000_100_000, // server says earlier (and as a string): take it
		`null`:    1_000_500_000, // unknown: unchanged
		`"weird"`: 1_000_500_000,
	} {
		out, err := applyRefresh(in, &tokenResp{AccessToken: "b", RefreshExpiresIn: json.RawMessage(lifetime)}, now)
		if err != nil {
			t.Fatal(err)
		}
		if got := tokenOf(out).RefreshExpiresAt; got != want {
			t.Errorf("lifetime %s: got %d want %d", lifetime, got, want)
		}
	}
}

func TestDescribeShowsBothResets(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.Local) // a Thursday
	var u usage
	json.Unmarshal([]byte(`{"five_hour":{"utilization":44,"resets_at":"`+now.Add(6*time.Hour).Format(time.RFC3339)+
		`"},"seven_day":{"utilization":12,"resets_at":"`+now.Add(72*time.Hour).Format(time.RFC3339)+`"}}`), &u)
	got := describe(&u, now)
	for _, want := range []string{"5h 44% (18:00)", "7d 12% (Sun 12:00)"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q missing %q", got, want)
		}
	}
}
