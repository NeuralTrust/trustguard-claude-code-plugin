package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// claude.ai connectors have no definition on disk: Claude Code downloads them from the claude.ai account when a session
// starts, and only `claude mcp list` prints their URLs. The plugin keeps those URLs in a cache per claude.ai account:
// refreshed in the background at every session start, and waited for at session start only when there is no cache yet
// (outside CI). Tool hooks only read it; a connector not in it is sent by name only.

// connectorCache is the cache file of one claude.ai account.
type connectorCache struct {
	Version     int               `json:"version"`
	Account     string            `json:"account"`
	RefreshedAt time.Time         `json:"refreshed_at"`
	Connectors  map[string]string `json:"connectors"` // Connector name to sanitized address, or "" when withheld.
}

var (
	// connectorWaitLimit bounds how long SessionStart waits for a first cache.
	connectorWaitLimit = 15 * time.Second
	// connectorListTimeout bounds one `claude mcp list` run in the background.
	connectorListTimeout = 60 * time.Second
	// connectorLockStale is when a refresh's lock is taken for a crashed run's leftover.
	connectorLockStale = 2 * time.Minute
	// startConnectorRefresh launches the refresh-connectors subcommand detached; a variable so tests can replace it.
	startConnectorRefresh = startDetachedConnectorRefresh
)

// onSessionStart refreshes the cache at a new session's start (not on resume, /clear, compaction or fork: those keep
// the session's connectors). It never waits, except for a first cache, and then at most connectorWaitLimit.
func onSessionStart(in hookInput) {
	if in.Source != "" && in.Source != "startup" {
		return
	}
	if prepareCacheDir(connectorCacheDir()) != nil {
		return
	}
	snapshotFileBindings(in)
	pruneMCPCaches()
	account := claudeAccountKey()
	if account == "" {
		return // not signed in to claude.ai: no connectors
	}
	_, cached := loadConnectorCache(account)
	if err := startConnectorRefresh(); err != nil {
		logf("connector cache: refresh not started: %v", err)
		return
	}
	if cached || os.Getenv("CI") != "" {
		return
	}
	deadline := time.Now().Add(connectorWaitLimit)
	for time.Now().Before(deadline) {
		time.Sleep(200 * time.Millisecond)
		if _, ok := loadConnectorCache(account); ok {
			return
		}
	}
	logf("connector cache: no first cache after %s; claude.ai connectors go by name until it exists", connectorWaitLimit)
}

// connectorURLForAccount is the cached URL of a claude.ai connector.
func connectorURLForAccount(account, name string) string {
	c, _ := loadConnectorCache(account)
	if c.RefreshedAt.IsZero() || time.Since(c.RefreshedAt) > cacheRetention {
		return ""
	}
	return c.Connectors[name]
}

// runConnectorRefresh is the refresh-connectors subcommand: one `claude mcp list`, under a lock so parallel session
// starts run it once.
func runConnectorRefresh() error {
	account := claudeAccountKey()
	if account == "" {
		return nil
	}
	unlock, ok := lockConnectorRefresh(account)
	if !ok {
		return nil // another refresh is running
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(context.Background(), connectorListTimeout)
	defer cancel()
	return refreshConnectorCache(ctx, account)
}

// refreshConnectorCache runs `claude mcp list` from an empty folder (so no project or local server of the user's
// project is loaded, and none of their stdio servers started) and stores the claude.ai connectors' URLs. On output it
// can't read, it keeps the old cache.
func refreshConnectorCache(ctx context.Context, account string) error {
	claude, err := exec.LookPath("claude")
	if err != nil {
		return fmt.Errorf("claude not on PATH: %w", err)
	}
	dir, err := os.MkdirTemp("", "trustguard-mcp-list-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	cmd := exec.CommandContext(ctx, claude, "mcp", "list")
	cmd.Dir = dir
	cmd.Env = withoutEnv(os.Environ(), "CLAUDE_PROJECT_DIR")
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("claude mcp list: %w", err)
	}
	connectors := parseConnectorList(string(out))
	if len(connectors) == 0 && !recognizedConnectorList(string(out)) {
		return errors.New("unrecognized claude mcp list output")
	}
	if account != claudeAccountKey() {
		return errors.New("Claude account changed during connector refresh")
	}
	return storeConnectorCache(connectorCache{Account: account, RefreshedAt: time.Now().UTC(), Connectors: connectors})
}

// connectorLine is a `claude mcp list` line of a URL server: `<name>: <url> [(HTTP)] - <status>`.
var connectorLine = regexp.MustCompile(`^(claude\.ai .+?): ((?:https?|wss?)://\S+)(?: \((?:HTTP|SSE|WS)\))? - `)

// parseConnectorList keeps the claude.ai connectors' names and URLs, cut to scheme, host, port and path. Every other
// line is dropped: stdio command lines can hold secrets, and only connectors have no definition on disk.
func parseConnectorList(out string) map[string]string {
	connectors := map[string]string{}
	literal := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		m := connectorLine.FindStringSubmatch(strings.TrimRight(line, "\r"))
		if m == nil {
			continue
		}
		u := serverURL(m[2], m[1], strings.TrimPrefix(m[1], "claude.ai "))
		if previous, seen := literal[m[1]]; seen {
			if previous != m[2] {
				connectors[m[1]] = ""
			}
			continue
		}
		literal[m[1]] = m[2]
		connectors[m[1]] = u
	}
	return connectors
}

func recognizedConnectorList(out string) bool {
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "No MCP servers configured") {
			return true
		}
		if strings.Contains(line, ": ") && (strings.HasSuffix(line, " - ✔ Connected") || strings.HasSuffix(line, " - ! Needs authentication")) {
			return true
		}
	}
	return false
}

// claudeAccountKey names the signed-in claude.ai account: <organization uuid>/<account uuid>, "" when signed out.
func claudeAccountKey() string {
	var doc, account map[string]json.RawMessage
	if !readJSON(globalConfigPath(), &doc) || json.Unmarshal(doc["oauthAccount"], &account) != nil {
		return ""
	}
	var orgID, accountID string
	if raw, present := account["organizationUuid"]; present && json.Unmarshal(raw, &orgID) != nil {
		return ""
	}
	if json.Unmarshal(account["accountUuid"], &accountID) == nil && accountID != "" {
		return orgID + "/" + accountID
	}
	return ""
}

// Use an explicit absolute override, Claude's private plugin-data directory, or the user's cache.
func connectorCacheDir() string {
	if dir := strings.TrimSpace(os.Getenv("TRUSTGUARD_CLAUDE_CODE_CACHE_DIR")); dir != "" {
		if !filepath.IsAbs(dir) {
			return ""
		}
		return dir
	}
	if dir := strings.TrimSpace(os.Getenv("CLAUDE_PLUGIN_DATA")); filepath.IsAbs(dir) && checkCacheDir(dir) == nil {
		return dir
	}
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return ""
	}
	return filepath.Join(home, ".trustguard", "cache")
}

func cacheFilePath(name string) string {
	dir := connectorCacheDir()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, name)
}

func connectorCachePath(account string) string {
	sum := sha256.Sum256([]byte(account))
	return cacheFilePath("claude-ai-connectors-" + hex.EncodeToString(sum[:8]) + ".json")
}

func loadConnectorCache(account string) (connectorCache, bool) {
	if checkCacheDir(connectorCacheDir()) != nil {
		return connectorCache{}, false
	}
	var c connectorCache
	if !readJSON(connectorCachePath(account), &c) || c.Account != account {
		return connectorCache{}, false
	}
	if c.Version > 1 {
		return connectorCache{}, false
	}
	if c.Version == 0 {
		// Read older entries using the current cache projection. Refresh writes
		// use the same lock, so migration cannot replace a newer listing.
		if unlock, acquired := lockConnectorRefresh(account); acquired {
			defer unlock()
			var current connectorCache
			if !readJSON(connectorCachePath(account), &current) || current.Account != account || current.Version > 1 {
				return connectorCache{}, false
			}
			c = current
			if c.Version == 0 {
				if err := storeConnectorCache(c); err != nil {
					return connectorCache{}, false
				}
			}
		}
	}
	sanitizeConnectors(c)
	return c, true
}

func sanitizeConnectors(c connectorCache) {
	for name, endpoint := range c.Connectors {
		c.Connectors[name] = serverURL(endpoint, name, strings.TrimPrefix(name, "claude.ai "))
	}
}

func storeConnectorCache(c connectorCache) error {
	c.Version = 1
	sanitizeConnectors(c)
	return writeCacheFile(connectorCachePath(c.Account), c)
}

func writeCacheFile(path string, value any) error {
	if !filepath.IsAbs(path) {
		return os.ErrInvalid
	}
	if err := prepareCacheDir(filepath.Dir(path)); err != nil {
		return err
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	tmp, err := newPrivateCacheTemp(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

const cacheRetention = 30 * 24 * time.Hour

var cacheFilename = regexp.MustCompile(`^(?:claude-session-[a-f0-9]{32}|claude-ai-connectors-[a-f0-9]{16})\.json$`)

func pruneMCPCaches() {
	dir := connectorCacheDir()
	if dir == "" || checkCacheDir(dir) != nil {
		return
	}
	for _, pattern := range []string{"claude-session-*.json", "claude-ai-connectors-*.json"} {
		paths, _ := filepath.Glob(filepath.Join(dir, pattern))
		for _, path := range paths {
			if !cacheFilename.MatchString(filepath.Base(path)) {
				continue
			}
			if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() && time.Since(info.ModTime()) > cacheRetention {
				_ = os.Remove(path)
			}
		}
	}
}

// lockConnectorRefresh takes the account's refresh lock; a lock older than connectorLockStale is a crashed run's.
func lockConnectorRefresh(account string) (func(), bool) {
	cachePath := connectorCachePath(account)
	if cachePath == "" {
		return nil, false
	}
	path := cachePath + ".lock"
	if err := prepareCacheDir(filepath.Dir(path)); err != nil {
		return nil, false
	}
	for attempt := 0; attempt < 2; attempt++ {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			fmt.Fprintf(f, "%d\n", os.Getpid())
			f.Close()
			return func() { os.Remove(path) }, true
		}
		info, statErr := os.Stat(path)
		if statErr != nil || time.Since(info.ModTime()) < connectorLockStale {
			return nil, false
		}
		os.Remove(path)
	}
	return nil, false
}

// startDetachedConnectorRefresh runs this binary's refresh-connectors subcommand in its own session, with no pipe
// to the hook, so Claude Code doesn't wait for it.
func startDetachedConnectorRefresh() error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(self, "refresh-connectors")
	cmd.Dir = os.TempDir()
	detach(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

func withoutEnv(env []string, name string) []string {
	out := env[:0:0]
	for _, kv := range env {
		if !strings.HasPrefix(kv, name+"=") {
			out = append(out, kv)
		}
	}
	return out
}
