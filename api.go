package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Undocumented endpoints, taken from the Claude Code binary.
const (
	usageURL = "https://api.anthropic.com/api/oauth/usage"
	tokenURL = "https://platform.claude.com/v1/oauth/token"
	clientID = "9d1c250a-e61b-44d9-88ed-5944d1962f5e"
)

var httpc = &http.Client{Timeout: 20 * time.Second}

type statusErr int

func (e statusErr) Error() string { return fmt.Sprintf("HTTP %d", int(e)) }

type window struct {
	Utilization *float64 `json:"utilization"`
	ResetsAt    string   `json:"resets_at"`
}

type usage struct {
	FiveHour *window `json:"five_hour"`
	SevenDay *window `json:"seven_day"`
}

// score is the fuller of the two windows, in percent.
func (u *usage) score() float64 {
	s := 0.0
	for _, w := range []*window{u.FiveHour, u.SevenDay} {
		if w != nil && w.Utilization != nil && *w.Utilization > s {
			s = *w.Utilization
		}
	}
	return s
}

func do(req *http.Request, out any) error {
	req.Header.Set("User-Agent", "cc-swapper")
	resp, err := httpc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return statusErr(resp.StatusCode)
	}
	return json.Unmarshal(body, out)
}

func getUsage(accessToken string) (*usage, error) {
	req, err := http.NewRequest("GET", usageURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("anthropic-beta", "oauth-2025-04-20")
	var u usage
	return &u, do(req, &u)
}

type tokenResp struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int64  `json:"expires_in"`
	// Kept raw so an unexpected type can't fail the parse after the old token is already spent.
	RefreshExpiresIn json.RawMessage `json:"refresh_token_expires_in"`
}

// refreshLifetime is how long the server says the new refresh token lasts (0 if unknown).
func (tr *tokenResp) refreshLifetime() time.Duration {
	n, err := strconv.ParseFloat(strings.Trim(string(tr.RefreshExpiresIn), `"`), 64)
	if err != nil || n <= 0 {
		return 0
	}
	return time.Duration(n) * time.Second
}

// refresh spends a refresh token: the old one stops working, so save the result first.
func refresh(refreshToken string) (*tokenResp, error) {
	body, _ := json.Marshal(map[string]string{
		"grant_type":    "refresh_token",
		"refresh_token": refreshToken,
		"client_id":     clientID,
	})
	req, err := http.NewRequest("POST", tokenURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	var tr tokenResp
	if err := do(req, &tr); err != nil {
		return nil, fmt.Errorf("refreshing token: %w", err)
	}
	if tr.AccessToken == "" {
		return nil, fmt.Errorf("refreshing token: no access_token in response")
	}
	return &tr, nil
}

// applyRefresh writes new tokens into a stored claudeAiOauth blob, keeping its other fields.
func applyRefresh(oauth json.RawMessage, tr *tokenResp, now time.Time) (json.RawMessage, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(oauth, &m); err != nil {
		return nil, err
	}
	m["accessToken"], _ = json.Marshal(tr.AccessToken)
	if tr.RefreshToken != "" {
		m["refreshToken"], _ = json.Marshal(tr.RefreshToken)
	}
	if tr.ExpiresIn > 0 {
		m["expiresAt"], _ = json.Marshal(now.Add(time.Duration(tr.ExpiresIn) * time.Second).UnixMilli())
	}
	// Same rule as Claude Code: a renewal can bring the login deadline earlier, never later.
	var old int64
	if d := tr.refreshLifetime(); d > 0 && json.Unmarshal(m["refreshTokenExpiresAt"], &old) == nil && old > 0 {
		m["refreshTokenExpiresAt"], _ = json.Marshal(min(old, now.Add(d).UnixMilli()))
	}
	return json.Marshal(m)
}
