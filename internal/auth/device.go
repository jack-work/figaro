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
}

func LoginDeviceCode(ctx context.Context, cfg DeviceCodeConfig, c Console) (DeviceTokens, error) {
	if err := tokenEndpoints.check(cfg.TokenURL); err != nil {
		return DeviceTokens{}, fmt.Errorf("%s: %w", cfg.ProviderName, err)
	}
	form := url.Values{"client_id": {cfg.ClientID}}
	if cfg.Scope != "" {
		form.Set("scope", cfg.Scope)
	}
	resp, err := postDeviceForm(cfg, cfg.DeviceURL, form)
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

	p := DevicePrompt{UserCode: device.UserCode, VerificationURI: device.VerificationURI}
	if device.VerificationURIComplete != "" {
		p.VerificationURI = device.VerificationURIComplete
		p.Prefilled = true
	}
	showDevicePrompt(c, p)
	c.Open(p.VerificationURI)

	interval := max(time.Duration(device.Interval)*time.Second, 5*time.Second)
	expiresIn := device.ExpiresIn
	if expiresIn <= 0 {
		expiresIn = 900
	}
	deadline := time.Now().Add(time.Duration(expiresIn) * time.Second)
	for {
		select {
		case <-ctx.Done():
			return DeviceTokens{}, ctx.Err()
		case <-time.After(interval):
		}
		if time.Now().After(deadline) {
			return DeviceTokens{}, fmt.Errorf("device code expired (user did not authorize in time)")
		}
		token, next, err := pollDeviceToken(cfg, device.DeviceCode, interval)
		var cooling *CooldownError
		if errors.As(err, &cooling) && cooling.NextTry.Before(deadline) {
			c.Note(cooling.Error())
			interval = max(time.Until(cooling.NextTry), interval)
			continue
		}
		if err != nil {
			return DeviceTokens{}, err
		}
		if token.AccessToken != "" {
			return token, nil
		}
		interval = next
	}
}

func pollDeviceToken(cfg DeviceCodeConfig, deviceCode string, interval time.Duration) (DeviceTokens, time.Duration, error) {
	req, err := newDeviceRequest(cfg, cfg.TokenURL, url.Values{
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
		if raw.Interval > 0 {
			return DeviceTokens{}, time.Duration(raw.Interval) * time.Second, nil
		}
		return DeviceTokens{}, interval + 5*time.Second, nil
	case "":
		return DeviceTokens{}, interval, fmt.Errorf("device flow: HTTP %d with neither a token nor an error", resp.StatusCode)
	}
	if raw.Description != "" {
		return DeviceTokens{}, interval, fmt.Errorf("device flow error: %q: %q", raw.Error, raw.Description)
	}
	return DeviceTokens{}, interval, fmt.Errorf("device flow error: %q", raw.Error)
}

func postDeviceForm(cfg DeviceCodeConfig, endpoint string, form url.Values) (*http.Response, error) {
	req, err := newDeviceRequest(cfg, endpoint, form)
	if err != nil {
		return nil, err
	}
	return http.DefaultClient.Do(req)
}

func newDeviceRequest(cfg DeviceCodeConfig, endpoint string, form url.Values) (*http.Request, error) {
	req, err := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(form.Encode()))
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
