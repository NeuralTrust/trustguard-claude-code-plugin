package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

func personalToken(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", errors.New("consent requires an absolute token path")
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || (runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0) {
		return "", errors.New("consent token requires a private regular file")
	}
	raw, err := io.ReadAll(io.LimitReader(file, 16385))
	if err != nil {
		return "", err
	}
	value := strings.TrimSpace(string(raw))
	if len(value) == 0 || len(value) > 16384 {
		return "", errors.New("invalid consent token")
	}
	return value, nil
}

func (c ConsentConfig) matchesTool(in hookInput, serverURL string) bool {
	if c.MCPURL != "" && serverURL == c.MCPURL {
		return true
	}
	if c.MCPServer == "" {
		return in.MCPServer != nil || strings.HasPrefix(in.ToolName, "mcp__")
	}
	return (in.MCPServer != nil && in.MCPServer.Name == c.MCPServer) ||
		strings.HasPrefix(in.ToolName, "mcp__"+c.MCPServer+"__")
}

func (c ConsentConfig) hasBoundEndpoint(in hookInput, serverURL string) bool {
	if c.MCPServer == "" || in.MCPServer == nil || in.MCPServer.Name != c.MCPServer {
		return false
	}
	name, ok := strings.CutPrefix(in.ToolName, "mcp__"+c.MCPServer+"__")
	return ok && name != "" && serverURL == c.MCPURL && secureConsentEndpoint(serverURL)
}

func trustedConsentURL(base, id, raw string) bool {
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(id)
	if err != nil || len(decoded) != 32 || raw != strings.TrimRight(base, "/")+"/v2/tool-consent/"+id {
		return false
	}
	return secureConsentEndpoint(raw)
}

func secureConsentEndpoint(address string) bool {
	u, err := url.Parse(address)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" || u.RawQuery != "" {
		return false
	}
	return u.Scheme == "https" || (u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1"))
}

func openConsentPage(ctx context.Context, address string) error {
	switch runtime.GOOS {
	case "darwin":
		return exec.CommandContext(ctx, "/usr/bin/open", address).Run()
	case "linux":
		return exec.CommandContext(ctx, "xdg-open", address).Run()
	case "windows":
		return exec.CommandContext(ctx, "rundll32.exe", "url.dll,FileProtocolHandler", address).Run()
	default:
		return errors.New("browser launch unavailable")
	}
}

func awaitConsent(ctx context.Context, base, token string, res *EvaluateResponse, open func(context.Context, string) error) error {
	if !trustedConsentURL(base, res.ConsentID, res.ConsentURL) {
		return errors.New("untrusted consent URL")
	}
	if err := open(ctx, res.ConsentURL); err != nil {
		return fmt.Errorf("open tool consent: %w", err)
	}
	client := &http.Client{Timeout: 4 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	ticker := time.NewTicker(400 * time.Millisecond)
	defer ticker.Stop()
	for {
		status, err := consentStatus(ctx, client, res.ConsentURL+"/status", token)
		if err != nil {
			return err
		}
		switch status {
		case "approved":
			return nil
		case "pending":
		default:
			return errors.New("tool consent unavailable or denied")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func consentStatus(ctx context.Context, client *http.Client, address, token string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", errors.New("tool consent request expired")
	}
	var body struct{ Status string }
	if err := json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&body); err != nil {
		return "", err
	}
	return body.Status, nil
}
