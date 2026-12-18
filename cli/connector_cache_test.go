package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A `claude mcp list` output as Claude Code 2.1.332 prints it (URLs and paths are examples).
const sampleMCPList = `Checking MCP server health…

claude.ai Mail: https://mail.service.example.test/mcp/v1 - ✔ Connected
claude.ai Contacts: https://mcp.contacts.example.test/anthropic?client=claude - ✔ Connected
claude.ai schedule.example: https://mcp.schedule.example.test/mcp - ! Needs authentication
claude.ai Pages (2): https://mcp.labs.pages.example.test/mcp - ✔ Connected
example-workspace: https://gw.example.com/store/mcp (HTTP) - ✔ Connected
local-tools: npx -y some-server --api-key SECRET_ARG - ✔ Connected
`

// withAccount signs the test home in to a claude.ai account and points the cache at a temp folder.
func withAccount(t *testing.T, e mcpEnv) string {
	t.Helper()
	writeJSON(t, filepath.Join(e.home, ".claude.json"), map[string]any{
		"oauthAccount": map[string]any{"accountUuid": "acc-1", "organizationUuid": "org-1", "emailAddress": "dev@example.com"},
	})
	t.Setenv("TRUSTGUARD_CLAUDE_CODE_CACHE_DIR", filepath.Join(e.home, "cache"))
	t.Setenv("CLAUDE_PLUGIN_DATA", "")
	t.Setenv("CI", "")
	return "org-1/acc-1"
}

func TestParseConnectorList(t *testing.T) {
	got := parseConnectorList(sampleMCPList)
	want := map[string]string{
		"claude.ai Mail":             "https://mail.service.example.test/mcp/v1",
		"claude.ai Contacts":         "https://mcp.contacts.example.test/anthropic",
		"claude.ai schedule.example": "https://mcp.schedule.example.test/mcp",
		"claude.ai Pages (2)":        "https://mcp.labs.pages.example.test/mcp",
	}
	if len(got) != len(want) {
		t.Fatal("expected only the claude.ai connectors")
	}
	for name, u := range want {
		if got[name] != u {
			t.Error("unexpected connector endpoint")
		}
	}
}

func TestStampMCPServerClaudeAIFromCache(t *testing.T) {
	e := newMCPEnv(t)
	account := withAccount(t, e)
	snapshotFileBindings(hookInput{SessionID: "fixture-session"})
	if got := stamped("claudeai", "claude.ai Mail"); got["server_url"] != nil {
		t.Fatal("no cache yet: expected the name only")
	}
	if err := storeConnectorCache(connectorCache{Account: account, RefreshedAt: time.Now(), Connectors: parseConnectorList(sampleMCPList)}); err != nil {
		t.Fatal(err)
	}
	if got := stamped("claudeai", "claude.ai Mail")["server_url"]; got != "https://mail.service.example.test/mcp/v1" {
		t.Fatal("expected the cached URL")
	}
	if got := stamped("claudeai", "claude.ai Unknown"); len(got) != 1 {
		t.Fatal("a connector not in the cache goes by name only")
	}
}

// The connector-list fixture runs a copy of this test binary as Claude's executable.
func TestMain(m *testing.M) {
	record := os.Getenv("TRUSTGUARD_TEST_CLAUDE_RECORD")
	if record != "" {
		if len(os.Args) != 3 || os.Args[1] != "mcp" || os.Args[2] != "list" {
			os.Exit(2)
		}
		dir, err := os.Getwd()
		if err != nil {
			os.Exit(1)
		}
		if _, set := os.LookupEnv("CLAUDE_PROJECT_DIR"); set {
			os.Exit(1)
		}
		if err := os.WriteFile(record, []byte(dir), 0o600); err != nil {
			os.Exit(1)
		}
		if _, err := os.Stdout.WriteString(os.Getenv("TRUSTGUARD_TEST_CLAUDE_LIST")); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func fakeClaude(t *testing.T, e mcpEnv, output string) string {
	t.Helper()
	bin := filepath.Join(e.home, "bin")
	record := filepath.Join(e.home, "claude-ran.txt")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	name := "claude"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if err := os.WriteFile(filepath.Join(bin, name), contents, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TRUSTGUARD_TEST_CLAUDE_RECORD", record)
	t.Setenv("TRUSTGUARD_TEST_CLAUDE_LIST", output)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return record
}

func TestRefreshConnectorCacheRunsClaudeFromAnEmptyFolder(t *testing.T) {
	e := newMCPEnv(t)
	account := withAccount(t, e)
	record := fakeClaude(t, e, sampleMCPList)
	if err := refreshConnectorCache(context.Background(), account); err != nil {
		t.Fatal(err)
	}
	c, ok := loadConnectorCache(account)
	if !ok || c.Connectors["claude.ai Slack"] != "" || c.Connectors["claude.ai Mail"] == "" || len(c.Connectors) != 4 {
		t.Fatal("expected the 4 claude.ai connectors cached")
	}
	raw, err := os.ReadFile(record)
	if err != nil || !strings.HasPrefix(filepath.Base(string(raw)), "trustguard-mcp-list-") || strings.Contains(string(raw), e.repo) {
		t.Fatal("claude mcp list must run outside the project, without CLAUDE_PROJECT_DIR")
	}
	if body, _ := os.ReadFile(connectorCachePath(account)); strings.Contains(string(body), "SECRET") || strings.Contains(string(body), "client=claude") {
		t.Fatal("the cache must hold no command line or query string")
	}
}

func TestRefreshConnectorCacheKeepsOldCacheOnUnreadableOutput(t *testing.T) {
	e := newMCPEnv(t)
	account := withAccount(t, e)
	old := connectorCache{Account: account, RefreshedAt: time.Now(), Connectors: map[string]string{"claude.ai Mail": "https://mail.service.example.test/mcp/v1"}}
	if err := storeConnectorCache(old); err != nil {
		t.Fatal(err)
	}
	fakeClaude(t, e, "a format this plugin doesn't know\n")
	if err := refreshConnectorCache(context.Background(), account); err == nil {
		t.Fatal("expected an error for output with no connector")
	}
	if c, _ := loadConnectorCache(account); c.Connectors["claude.ai Mail"] == "" {
		t.Fatal("expected the old cache kept")
	}
}

func TestOnSessionStartWaitsOnlyWithoutACache(t *testing.T) {
	e := newMCPEnv(t)
	account := withAccount(t, e)
	oldLimit, oldStart := connectorWaitLimit, startConnectorRefresh
	t.Cleanup(func() { connectorWaitLimit, startConnectorRefresh = oldLimit, oldStart })
	connectorWaitLimit = 3 * time.Second
	var started atomic.Int32
	startConnectorRefresh = func() error {
		started.Add(1)
		go func() {
			time.Sleep(400 * time.Millisecond)
			_ = storeConnectorCache(connectorCache{Account: account, RefreshedAt: time.Now(), Connectors: map[string]string{"claude.ai Mail": "https://mail.service.example.test/mcp/v1"}})
		}()
		return nil
	}

	// No cache: waits for the first one.
	begin := time.Now()
	onSessionStart(hookInput{HookEventName: "SessionStart", Source: "startup"})
	if took := time.Since(begin); took < 300*time.Millisecond || started.Load() != 1 {
		t.Fatalf("expected a refresh and a wait for the first cache, took %s, started %d", took, started.Load())
	}
	// A cache exists: refreshes in the background, doesn't wait.
	begin = time.Now()
	onSessionStart(hookInput{HookEventName: "SessionStart", Source: "startup"})
	if took := time.Since(begin); took > 150*time.Millisecond || started.Load() != 2 {
		t.Fatalf("expected a background refresh with no wait, took %s, started %d", took, started.Load())
	}
	// Resume, /clear, compaction, fork: nothing.
	for _, source := range []string{"resume", "clear", "compact", "fork"} {
		onSessionStart(hookInput{HookEventName: "SessionStart", Source: source})
	}
	if started.Load() != 2 {
		t.Fatalf("only a new session refreshes, started %d", started.Load())
	}
}

func TestOnSessionStartDoesNotWaitInCI(t *testing.T) {
	e := newMCPEnv(t)
	_ = withAccount(t, e)
	t.Setenv("CI", "true")
	oldStart := startConnectorRefresh
	t.Cleanup(func() { startConnectorRefresh = oldStart })
	startConnectorRefresh = func() error { return nil }
	begin := time.Now()
	onSessionStart(hookInput{HookEventName: "SessionStart", Source: "startup"})
	if took := time.Since(begin); took > 150*time.Millisecond {
		t.Fatalf("CI must not wait for a first cache, took %s", took)
	}
}

func TestLockConnectorRefresh(t *testing.T) {
	e := newMCPEnv(t)
	account := withAccount(t, e)
	unlock, ok := lockConnectorRefresh(account)
	if !ok {
		t.Fatal("expected the lock")
	}
	if _, again := lockConnectorRefresh(account); again {
		t.Fatal("a second refresh must not take a held lock")
	}
	unlock()
	path := connectorCachePath(account) + ".lock"
	if err := os.WriteFile(path, []byte("1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-10 * time.Minute)
	_ = os.Chtimes(path, old, old)
	if unlock, ok := lockConnectorRefresh(account); !ok {
		t.Fatal("a stale lock must be taken over")
	} else {
		unlock()
	}
}

func TestSessionStartIsNotEvaluated(t *testing.T) {
	_ = newMCPEnv(t)
	oldStart := startConnectorRefresh
	t.Cleanup(func() { startConnectorRefresh = oldStart })
	startConnectorRefresh = func() error { return nil }
	srv, captured := stubGuard(t, EvaluateResponse{Status: "allow"})
	_ = invokeHook(t, testConfig(srv.URL), map[string]any{"hook_event_name": "SessionStart", "source": "startup"})
	if len(*captured) != 0 {
		t.Fatal("SessionStart must not call TrustGuard")
	}
}

func TestConnectorCacheProjectsOldAndNewWrites(t *testing.T) {
	e := newMCPEnv(t)
	account := withAccount(t, e)
	cache := connectorCache{Account: account, RefreshedAt: time.Now(), Connectors: map[string]string{
		"claude.ai echo":   "https://user:marker@fixture.invalid/mcp/echo?q=marker#section",
		"claude.ai demo":   "https://fixture.invalid/mcp/opaque-marker",
		"claude.ai matrix": "https://fixture.invalid/mcp;param/matrix",
	}}
	path := connectorCachePath(account)
	if err := prepareCacheDir(filepath.Dir(path)); err != nil {
		t.Fatal(err)
	}
	writeJSON(t, path, cache)
	c, ok := loadConnectorCache(account)
	if !ok || c.Connectors["claude.ai echo"] != "https://fixture.invalid/mcp/echo" || c.Connectors["claude.ai demo"] != "" || c.Connectors["claude.ai matrix"] != "" {
		t.Fatal("legacy projection failed")
	}
	check := func() {
		b, err := os.ReadFile(path)
		if err != nil || strings.Contains(string(b), "marker") || strings.Contains(string(b), ";param") || strings.Contains(string(b), "section") {
			t.Fatal("unexpected persisted URL components")
		}
		info, err := os.Stat(path)
		if err != nil || (runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0) {
			t.Fatal("cache file mode")
		}
	}
	check()
	if err := storeConnectorCache(cache); err != nil {
		t.Fatal(err)
	}
	check()
}

func TestConnectorRefreshClearsRemovedConnectors(t *testing.T) {
	e := newMCPEnv(t)
	account := withAccount(t, e)
	if err := storeConnectorCache(connectorCache{Account: account, RefreshedAt: time.Now(), Connectors: map[string]string{"claude.ai demo": "https://fixture.invalid/mcp"}}); err != nil {
		t.Fatal(err)
	}
	fakeClaude(t, e, "No MCP servers configured.\n")
	if err := refreshConnectorCache(context.Background(), account); err != nil {
		t.Fatal(err)
	}
	if got := connectorURLForAccount(account, "claude.ai demo"); got != "" {
		t.Fatal("removed connector still resolved")
	}
}

func TestConnectorSessionKeepsAccountBinding(t *testing.T) {
	e := newMCPEnv(t)
	_ = withAccount(t, e)
	snapshotFileBindings(hookInput{SessionID: "fixture-session"})
	writeJSON(t, filepath.Join(e.home, ".claude.json"), map[string]any{"oauthAccount": map[string]any{"accountUuid": "two", "organizationUuid": "org-2"}})
	if err := storeConnectorCache(connectorCache{Account: claudeAccountKey(), RefreshedAt: time.Now(), Connectors: map[string]string{"claude.ai demo": "https://demo.invalid/mcp"}}); err != nil {
		t.Fatal(err)
	}
	if got := stamped("claudeai", "claude.ai demo"); len(got) != 1 {
		t.Fatal("session used another account's connector")
	}
}

func TestDuplicateConnectorPathsRequireAgreement(t *testing.T) {
	const input = "claude.ai Demo: https://fixture.invalid/mcp?a=1 - ✔ Connected\nclaude.ai Demo: https://fixture.invalid/mcp?a=2 - ✔ Connected\nclaude.ai Demo: https://fixture.invalid/mcp?a=1 - ✔ Connected\n"
	if got := parseConnectorList(input); len(got) != 1 || got["claude.ai Demo"] != "" {
		t.Fatal("conflicting connector endpoints should keep only the name")
	}
}

func TestCacheRejectsSharedDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission fixture")
	}
	e := newMCPEnv(t)
	account := withAccount(t, e)
	dir := connectorCacheDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := storeConnectorCache(connectorCache{Account: account}); err == nil {
		t.Fatal("expected cache write to fall back")
	}
	if _, ok := loadConnectorCache(account); ok {
		t.Fatal("unexpected shared-directory cache read")
	}
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o755 {
		t.Fatal("override directory permissions changed")
	}
}

func TestCacheWithoutAbsoluteLocation(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	for _, name := range []string{"HOME", "USERPROFILE", "TRUSTGUARD_CLAUDE_CODE_CACHE_DIR", "CLAUDE_PLUGIN_DATA"} {
		t.Setenv(name, "")
	}
	in := hookInput{SessionID: "fixture-session", Source: "startup"}
	if connectorCacheDir() != "" || connectorCachePath("demo") != "" || bindingSnapshotPath(in) != "" {
		t.Fatal("unexpected fallback path")
	}
	onSessionStart(in)
	snapshotFileBindings(in)
	if err := storeConnectorCache(connectorCache{Account: "demo"}); err == nil {
		t.Fatal("expected unavailable cache")
	}
	if _, ok := lockConnectorRefresh("demo"); ok {
		t.Fatal("unexpected lock")
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 0 {
		t.Fatal("unexpected working directory contents")
	}
}

func TestCacheFallsBackFromSharedPluginData(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission fixture")
	}
	e := newMCPEnv(t)
	t.Setenv("TRUSTGUARD_CLAUDE_CODE_CACHE_DIR", "")
	shared := filepath.Join(e.home, "host-data")
	if err := os.Mkdir(shared, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_PLUGIN_DATA", shared)
	if connectorCacheDir() != filepath.Join(e.home, ".trustguard", "cache") {
		t.Fatal("unexpected fallback location")
	}
	if err := storeConnectorCache(connectorCache{Account: "demo"}); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(shared)
	if err != nil || len(files) != 0 {
		t.Fatal("unexpected files in host data directory")
	}
	t.Setenv("TRUSTGUARD_CLAUDE_CODE_CACHE_DIR", shared)
	if err := storeConnectorCache(connectorCache{Account: "demo"}); err == nil {
		t.Fatal("expected explicit shared override to be rejected")
	}
	t.Setenv("TRUSTGUARD_CLAUDE_CODE_CACHE_DIR", "relative-path")
	if connectorCacheDir() != "" {
		t.Fatal("relative override unexpectedly selected a directory")
	}
}

func TestWithheldConnectorKeepsNameAcrossCacheRefresh(t *testing.T) {
	e := newMCPEnv(t)
	account := withAccount(t, e)
	snapshotFileBindings(hookInput{SessionID: "fixture-session"})
	const name = "claude.ai TrustGate"
	checkName := func() {
		t.Helper()
		if got := stamped("claudeai", name); len(got) != 1 || got["server"] != name {
			t.Fatalf("got %v, want only the connection name %q", got, name)
		}
	}
	checkName()
	for _, raw := range []string{
		"https://gateway.invalid/AbCd1234/mcp",
		"https://fixture.test" + strings.Repeat("/mcp", 119) + "/stream",
	} {
		connectors := parseConnectorList(name + ": " + raw + " (HTTP) - ✔ Connected")
		if addr, ok := connectors[name]; !ok || addr != "" {
			t.Fatalf("got %v, want %q with a withheld address", connectors, name)
		}
		for _, at := range []time.Time{time.Now(), time.Now().Add(-2 * cacheRetention)} {
			if err := storeConnectorCache(connectorCache{Account: account, RefreshedAt: at, Connectors: connectors}); err != nil {
				t.Fatal(err)
			}
			checkName()
		}
	}
}
