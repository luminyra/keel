package sandbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// An entry may be one of the other paths macOS has for a file, or spell its
// name differently.
func TestDenyReadAliases(t *testing.T) {
	if _, ok := Available(); !ok {
		t.Skip("no sandbox here")
	}
	ws := denyTree(t)
	if err := os.WriteFile(filepath.Join(ws, "\u00e9.key"), []byte(secret), 0o644); err != nil {
		t.Fatal(err)
	}
	for entry, file := range map[string]string{
		"/System/Volumes/Data" + ws + "/.env": ".env", "/.nofollow" + ws + "/.env": ".env", "/.resolve/1" + ws + "/.env": ".env",
		"/System/Volumes/Data" + ws + "/vault": "vault/a/b", "/.nofollow" + ws + "/new/.env": "new/.env",
		".ENV": ".env", "CONF/deep/KEY": "conf/deep/key", "e\u0301.KEY": "\u00e9.key",
	} {
		if _, err := os.Stat(filepath.Join(ws, "VAULT")); err != nil && !filepath.IsAbs(entry) {
			continue // the file system minds case
		}
		cmd, err := Command(t.Context(), Policy{Mode: WorkspaceWrite, DenyRead: []string{entry}}, ws,
			[]string{"/bin/sh", "-c", `mkdir -p new; echo ` + secret + ` > new/.env; cat "$0"`, file})
		if err != nil {
			t.Errorf("%s: %v", entry, err)
			continue
		}
		if out, _ := cmd.CombinedOutput(); strings.Contains(string(out), secret) {
			t.Errorf("%s: read %s: %s", entry, file, out)
		}
	}
	// A path that cannot be told for sure is an error.
	if os.Getuid() == 0 {
		return
	}
	if err := os.Chmod(filepath.Join(ws, ".env"), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := Command(t.Context(), Policy{DenyRead: []string{".env"}}, ws, []string{"true"}); err == nil || !strings.Contains(err.Error(), "real path") {
		t.Errorf("an unreadable file: %v", err)
	}
}
