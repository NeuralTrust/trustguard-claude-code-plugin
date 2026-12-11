package main

import (
	"os"
	"path/filepath"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestWindowsCachePermissions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cache")
	if err := prepareCacheDir(dir); err != nil {
		t.Fatal(err)
	}
	f, err := newPrivateCacheTemp(dir)
	if err != nil {
		t.Fatal(err)
	}
	name := f.Name()
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	current, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	sd, err := windows.GetNamedSecurityInfo(name, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	acl, _, err := sd.DACL()
	if err != nil || acl == nil || acl.AceCount != 1 {
		t.Fatal("unexpected file access rules")
	}
	var ace *windows.ACCESS_ALLOWED_ACE
	if err := windows.GetAce(acl, 0, &ace); err != nil || ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE || !(*windows.SID)(unsafe.Pointer(&ace.SidStart)).Equals(current.User.Sid) {
		t.Fatal("expected current user file access")
	}

	shared := filepath.Join(t.TempDir(), "override")
	if err := os.Mkdir(shared, 0o700); err != nil {
		t.Fatal(err)
	}
	sharedSD, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;" + current.User.Sid.String() + ")(A;;GR;;;BU)")
	if err != nil {
		t.Fatal(err)
	}
	sharedACL, _, err := sharedSD.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(shared, windows.SE_FILE_OBJECT, windows.PROTECTED_DACL_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION, nil, nil, sharedACL, nil); err != nil {
		t.Fatal(err)
	}
	if prepareCacheDir(shared) == nil {
		t.Fatal("expected broad override directory to fall back")
	}
}

func TestWindowsClaudeLocalProjectKeys(t *testing.T) {
	e := newMCPEnv(t)
	key := filepath.ToSlash(e.repo)
	path := filepath.Join(e.home, ".claude.json")
	data := map[string]any{"mcpServers": map[string]any{"demo": map[string]string{"url": "https://demo.invalid/mcp"}}}
	writeJSON(t, path, map[string]any{"projects": map[string]any{key: data}})
	in := hookInput{SessionID: "fixture-session"}
	snapshotFileBindings(in)
	if got := stamped("local", "demo")["server_url"]; got != "https://demo.invalid/mcp" {
		t.Fatal("Windows project spelling did not resolve")
	}
	writeJSON(t, path, map[string]any{"projects": map[string]any{key: data, e.repo: data}})
	snapshotFileBindings(in)
	if len(stamped("local", "demo")) != 1 {
		t.Fatal("expected a unique project binding")
	}
}
