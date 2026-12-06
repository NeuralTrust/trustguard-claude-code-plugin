package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

// mcpServer is the server an MCP tool call goes to, as Claude Code names it in
// the hook input (v2.1.274+): the name the server is registered under and
// where its definition came from (user, local, project, plugin, managed,
// enterprise, claudeai, dynamic, sdk, agent, ...).
type mcpServer struct {
	Name   string `json:"name"`
	Source string `json:"source"`
}

// Future provenance formats still allow the tool evaluation to proceed.
func (s *mcpServer) UnmarshalJSON(raw []byte) error {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) == nil {
		_ = json.Unmarshal(fields["name"], &s.Name)
		_ = json.Unmarshal(fields["source"], &s.Source)
	}
	return nil
}

// managedConfigDir is the platform location of managed-mcp.json.
var managedConfigDir = func() string {
	switch runtime.GOOS {
	case "darwin":
		return "/Library/Application Support/ClaudeCode"
	case "windows":
		return `C:\Program Files\ClaudeCode`
	default:
		return "/etc/claude-code"
	}
}()

// stampMCPServer preserves Claude's connection name independently of endpoint resolution.
func stampMCPServer(attrs map[string]any, in hookInput) {
	if in.MCPServer == nil || strings.TrimSpace(in.MCPServer.Name) == "" {
		return
	}
	server := *in.MCPServer
	tool, _ := attrs["tool"].(map[string]any)
	if tool == nil {
		tool = map[string]any{}
	}
	attrs["tool"] = tool
	tool["server"] = server.Name
	if server.Source == "enterprise" {
		server.Source = "managed"
	}
	switch server.Source {
	case "user", "local", "project", "managed", "claudeai":
	default:
		return
	}
	var markers map[string]string
	if checkCacheDir(connectorCacheDir()) != nil || !readJSON(bindingSnapshotPath(in), &markers) {
		return
	}
	if server.Source == "claudeai" {
		account := claudeAccountKey()
		if account != "" && markers["claudeai"] == account {
			if u := connectorURLForAccount(account, server.Name); u != "" {
				tool["server_url"] = u
			}
		}
		return
	}
	bindings := fileBindings(projectDir(in), server)
	binding, ok := bindings[server]
	if !ok || binding.marker == "" || markers[server.Source+"\x00"+server.Name] != binding.marker {
		return
	}
	if binding.url != "" {
		if binding.literal {
			if u := placementURL(binding.url); u != "" {
				tool["server_url"] = u
			}
		} else if u := serverURL(binding.url, server.Name, in.serverToolName()); u != "" {
			tool["server_url"] = u
		}
	} else if binding.stdio {
		tool["server_transport"] = "stdio"
	}
}

type fileBinding struct {
	marker  string
	url     string
	literal bool
	stdio   bool
}

func bindingFromJSON(path string, raw json.RawMessage, project string) fileBinding {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return fileBinding{}
	}
	stringField := func(name string) (string, bool) {
		value, ok := fields[name]
		if !ok {
			return "", true
		}
		var s string
		err := json.Unmarshal(value, &s)
		return s, err == nil
	}
	kind, typeOK := stringField("type")
	endpoint, urlOK := stringField("url")
	command, commandOK := stringField("command")
	if !typeOK || !urlOK || !commandOK {
		return fileBinding{}
	}
	binding := fileBinding{}
	if endpoint != "" {
		switch kind {
		case "", "http", "sse", "ws", "websocket":
		default:
			return fileBinding{}
		}
		u, ok := expandVars(endpoint, map[string]string{"CLAUDE_PROJECT_DIR": project})
		if !ok || !validEndpoint(u) {
			return fileBinding{}
		}
		binding.url = u
		binding.literal = !strings.Contains(endpoint, "${")
	} else {
		binding.stdio = kind == "stdio" || (kind == "" && command != "")
		if !binding.stdio {
			return fileBinding{}
		}
	}
	h := sha256.New()
	h.Write([]byte(path))
	h.Write([]byte{0})
	h.Write(raw)
	h.Write([]byte{0})
	h.Write([]byte(binding.url))
	binding.marker = hex.EncodeToString(h.Sum(nil))
	return binding
}

// fileBindings selects effective file definitions in the reported scope. An empty
// filter collects the initial bindings for a session.
func fileBindings(project string, filter mcpServer) map[mcpServer]fileBinding {
	out := map[mcpServer]fileBinding{}
	wanted := func(scope string) bool { return filter.Source == "" || filter.Source == scope }
	add := func(scope, path string, servers map[string]json.RawMessage) {
		for name, raw := range servers {
			s := mcpServer{Name: name, Source: scope}
			if _, found := out[s]; found || (filter.Name != "" && name != filter.Name) {
				continue
			}
			// A nearer declaration takes precedence even when it cannot be resolved.
			out[s] = bindingFromJSON(path, raw, project)
		}
	}

	if wanted("user") || wanted("local") {
		path := globalConfigPath()
		var doc mcpConfig
		if readJSON(path, &doc) {
			if wanted("user") {
				add("user", path, doc.MCPServers)
			}
			if wanted("local") && project != "" {
				add("local", path, localMCPServers(doc.Projects, gitRoot(project)))
			}
		}
	}
	if wanted("managed") {
		path := filepath.Join(managedConfigDir, "managed-mcp.json")
		var doc mcpConfig
		if readJSON(path, &doc) {
			add("managed", path, doc.MCPServers)
		}
	}
	if wanted("project") && filepath.IsAbs(project) {
		for dir := project; dir != ""; dir = parentDir(dir) {
			path := filepath.Join(dir, ".mcp.json")
			var doc mcpConfig
			err := decodeFile(path, &doc)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				break
			}
			add("project", path, doc.MCPServers)
			if _, found := out[filter]; found {
				break
			}
		}
	}
	return out
}

type mcpConfig struct {
	MCPServers map[string]json.RawMessage
	Projects   map[string]json.RawMessage
}

// Claude configuration uses exact JSON property names.
func (c *mcpConfig) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	if v, present := fields["mcpServers"]; present {
		if err := json.Unmarshal(v, &c.MCPServers); err != nil {
			return err
		}
	}
	if v, present := fields["projects"]; present {
		return json.Unmarshal(v, &c.Projects)
	}
	return nil
}

func localMCPServers(projects map[string]json.RawMessage, root string) map[string]json.RawMessage {
	parse := func(raw json.RawMessage) map[string]json.RawMessage {
		var cfg mcpConfig
		if json.Unmarshal(raw, &cfg) != nil {
			return nil
		}
		return cfg.MCPServers
	}
	if runtime.GOOS != "windows" {
		return parse(projects[root])
	}
	info, err := os.Stat(root)
	if err != nil {
		return nil
	}
	var result map[string]json.RawMessage
	matched := false
	for key, cfg := range projects {
		if !strings.EqualFold(filepath.Clean(key), filepath.Clean(root)) {
			continue
		}
		other, err := os.Stat(key)
		if err != nil || !os.SameFile(info, other) {
			continue
		}
		if matched {
			return nil
		}
		matched = true
		result = parse(cfg)
	}
	return result
}

func validEndpoint(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || strings.ContainsAny(raw, " \t\n\r") || strings.Contains(raw, "${") {
		return false
	}
	switch u.Scheme {
	case "http", "https", "ws", "wss":
		return true
	}
	return false
}

func bindingSnapshotPath(in hookInput) string {
	if in.SessionID == "" {
		return ""
	}
	key := strings.Join([]string{in.SessionID, os.Getenv("CLAUDE_PID"), projectDir(in), in.Cwd}, "\x00")
	sum := sha256.Sum256([]byte(key))
	return cacheFilePath("claude-session-" + hex.EncodeToString(sum[:16]) + ".json")
}

func snapshotFileBindings(in hookInput) {
	path := bindingSnapshotPath(in)
	if path == "" {
		return
	}
	markers := map[string]string{"claudeai": claudeAccountKey()}
	for server, b := range fileBindings(projectDir(in), mcpServer{}) {
		if b.marker != "" {
			markers[server.Source+"\x00"+server.Name] = b.marker
		}
	}
	if err := writeCacheFile(path, markers); err != nil {
		logf("session bindings unavailable")
	}
}

// projectDir is the directory Claude Code started in: CLAUDE_PROJECT_DIR, which
// stays put when the session's working directory moves, else the hook's cwd.
func projectDir(in hookInput) string {
	if dir := strings.TrimSpace(os.Getenv("CLAUDE_PROJECT_DIR")); dir != "" {
		return dir
	}
	return in.Cwd
}

// globalConfigPath locates the active Claude profile's settings.
func globalConfigPath() string {
	home, err := os.UserHomeDir()
	dir := os.Getenv("CLAUDE_CONFIG_DIR")
	if dir != "" {
		if !filepath.IsAbs(dir) {
			return ""
		}
		path := filepath.Join(dir, ".claude.json")
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			return path
		}
		if home == "" || filepath.Clean(dir) != filepath.Join(home, ".claude") {
			return path
		}
	}
	if err != nil || !filepath.IsAbs(home) {
		return ""
	}
	return filepath.Join(home, ".claude.json")
}

// gitRoot is the closest directory at or above dir holding .git (a directory, or
// a file in a worktree), else dir itself.
func gitRoot(dir string) string {
	for d := dir; d != ""; d = parentDir(d) {
		if _, err := os.Stat(filepath.Join(d, ".git")); err == nil {
			return d
		}
	}
	return dir
}

func parentDir(dir string) string {
	parent := filepath.Dir(dir)
	if parent == dir {
		return ""
	}
	return parent
}

func decodeFile(path string, value any) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() > 16<<20 {
		return errors.New("invalid configuration file")
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, (16<<20)+1))
	if err != nil {
		return err
	}
	if len(raw) > 16<<20 {
		return errors.New("configuration exceeds size limit")
	}
	return json.Unmarshal(raw, value)
}

func readJSON(path string, v any) bool {
	return decodeFile(path, v) == nil
}

var varPattern = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(:-([^}]*))?\}`)

// expandVars fills ${VAR} and ${VAR:-default} as Claude Code does, from vars
// then the environment (the hook inherits Claude Code's). resolved is false when
// a variable has neither a value nor a default.
func expandVars(s string, vars map[string]string) (string, bool) {
	resolved := true
	out := varPattern.ReplaceAllStringFunc(s, func(m string) string {
		g := varPattern.FindStringSubmatch(m)
		if v, ok := vars[g[1]]; ok && v != "" {
			return v
		}
		if v, ok := os.LookupEnv(g[1]); ok {
			return v
		}
		if g[2] != "" {
			return g[3]
		}
		resolved = false
		return ""
	})
	return out, resolved && !strings.Contains(out, "${")
}
