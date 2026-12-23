package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

var UserAgent = "figaro"

type DeviceCodeConfig struct {
	ProviderName string
	ClientID     string
	Scope        string
	DeviceURL    string
	TokenURL     string
	Headers      map[string]string
}

type DeviceTokens struct {
	IDToken      string
	AccessToken  string
	RefreshToken string
	ExpiresIn    int
}

type DevicePrompt struct {
	UserCode        string
	VerificationURI string
	Prefilled       bool
	Stops           time.Time
}

const (
	deviceSignInLimit = 10 * time.Minute
	devicePollTimeout = 15 * time.Second
	deviceSlowDown    = 5 * time.Second
)

var devicePollSteps = []time.Duration{10 * time.Second, 10 * time.Second, 20 * time.Second, 30 * time.Second}

var errDeviceSignInStopped = errors.New("the sign-in was not approved in time and has stopped; start it again to get a new code")

func deviceSignInLife(expiresIn int) time.Duration {
	if expiresIn <= 0 || expiresIn > int(deviceSignInLimit/time.Second) {
		return deviceSignInLimit
	}
	return time.Duration(expiresIn) * time.Second
}

func minutesLeft(stops time.Time) int {
	return int((time.Until(stops) + time.Minute - 1) / time.Minute)
}

func LoginDeviceCode(ctx context.Context, cfg DeviceCodeConfig, c Console) (DeviceTokens, error) {
	if err := tokenEndpoints.check(cfg.TokenURL); err != nil {
		return DeviceTokens{}, fmt.Errorf("%s: %w", cfg.ProviderName, err)
	}
	form := url.Values{"client_id": {cfg.ClientID}}
	if cfg.Scope != "" {
		form.Set("scope", cfg.Scope)
	}
	resp, err := postDeviceForm(ctx, cfg, cfg.DeviceURL, form)
	if err != nil {
		return DeviceTokens{}, fmt.Errorf("device code request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return DeviceTokens{}, fmt.Errorf("device code request failed (%d): %q", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var device struct {
		DeviceCode              string `json:"device_code"`
		UserCode                string `json:"user_code"`
		VerificationURI         string `json:"verification_uri"`
		VerificationURIComplete string `json:"verification_uri_complete"`
		Interval                int    `json:"interval"`
		ExpiresIn               int    `json:"expires_in"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&device); err != nil {
		return DeviceTokens{}, fmt.Errorf("parse device code: %w", err)
	}
	if device.DeviceCode == "" || device.UserCode == "" {
		return DeviceTokens{}, fmt.Errorf("device code response is missing device_code or user_code")
	}

	p := DevicePrompt{
		UserCode:        device.UserCode,
		VerificationURI: device.VerificationURI,
		Stops:           time.Now().Add(deviceSignInLife(device.ExpiresIn)),
	}
	if device.VerificationURIComplete != "" {
		p.VerificationURI = device.VerificationURIComplete
		p.Prefilled = true
	}
	showDevicePrompt(c, p)
	c.Open(p.VerificationURI)

	return awaitDeviceApproval(ctx, cfg, c, device.DeviceCode, time.Duration(device.Interval)*time.Second, p.Stops)
}

func awaitDeviceApproval(ctx context.Context, cfg DeviceCodeConfig, c Console, deviceCode string, interval time.Duration, stops time.Time) (DeviceTokens, error) {
	polling, cancel := context.WithDeadline(ctx, stops)
	defer cancel()
	ended := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return errDeviceSignInStopped
	}
	var cooling *CooldownError
	shown := minutesLeft(stops)
	for asked := 0; ; asked++ {
		interval = max(interval, devicePollSteps[min(asked, len(devicePollSteps)-1)])
		wait := interval
		if cooling != nil {
			wait = max(wait, time.Until(cooling.NextTry))
		}
		if !time.Now().Add(wait).Before(stops) {
			return DeviceTokens{}, errDeviceSignInStopped
		}
		select {
		case <-polling.Done():
			return DeviceTokens{}, ended()
		case <-time.After(wait):
		}
		asking, answered := context.WithTimeout(polling, devicePollTimeout)
		token, next, err := pollDeviceToken(asking, cfg, deviceCode, interval)
		answered()
		cooling = nil
		switch {
		case token.AccessToken != "":
			return token, nil
		case errors.As(err, &cooling) && cooling.NextTry.Before(stops):
			c.Note(cooling.Error())
		case polling.Err() != nil:
			return DeviceTokens{}, ended()
		case errors.Is(err, context.DeadlineExceeded):
			interval += deviceSlowDown
		case err != nil:
			return DeviceTokens{}, err
		default:
			interval = next
		}
		if left := minutesLeft(stops); left < shown {
			c.Note(fmt.Sprintf("Still waiting for approval: %d min left", left))
			shown = left
		}
	}
}

func pollDeviceToken(ctx context.Context, cfg DeviceCodeConfig, deviceCode string, interval time.Duration) (DeviceTokens, time.Duration, error) {
	req, err := newDeviceRequest(ctx, cfg, cfg.TokenURL, url.Values{
		"client_id":   {cfg.ClientID},
		"device_code": {deviceCode},
		"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
	})
	if err != nil {
		return DeviceTokens{}, interval, err
	}
	resp, err := tokenEndpoints.do(http.DefaultClient, req)
	if err != nil {
		return DeviceTokens{}, interval, fmt.Errorf("poll token: %w", err)
	}
	defer resp.Body.Close()

	var raw struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int    `json:"expires_in"`
		Error        string `json:"error"`
		Description  string `json:"error_description"`
		Interval     int    `json:"interval"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return DeviceTokens{}, interval, fmt.Errorf("parse poll response (HTTP %d): %w", resp.StatusCode, err)
	}
	if raw.AccessToken != "" {
		return DeviceTokens{AccessToken: raw.AccessToken, RefreshToken: raw.RefreshToken, ExpiresIn: raw.ExpiresIn}, interval, nil
	}
	switch raw.Error {
	case "authorization_pending":
		return DeviceTokens{}, interval, nil
	case "slow_down":
		return DeviceTokens{}, max(time.Duration(raw.Interval)*time.Second, interval+deviceSlowDown), nil
	case "expired_token":
		return DeviceTokens{}, interval, errDeviceSignInStopped
	case "":
		return DeviceTokens{}, interval, fmt.Errorf("device flow: HTTP %d with neither a token nor an error", resp.StatusCode)
	}
	if raw.Description != "" {
		return DeviceTokens{}, interval, fmt.Errorf("device flow error: %q: %q", raw.Error, raw.Description)
	}
	return DeviceTokens{}, interval, fmt.Errorf("device flow error: %q", raw.Error)
}

func postDeviceForm(ctx context.Context, cfg DeviceCodeConfig, endpoint string, form url.Values) (*http.Response, error) {
	req, err := newDeviceRequest(ctx, cfg, endpoint, form)
	if err != nil {
		return nil, err
	}
	return http.DefaultClient.Do(req)
}

func newDeviceRequest(ctx context.Context, cfg DeviceCodeConfig, endpoint string, form url.Values) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", UserAgent)
	for k, v := range cfg.Headers {
		req.Header.Set(k, v)
	}
	return req, nil
}
