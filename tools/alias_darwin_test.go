package tools_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// macOS knows files by more paths than those with symbolic links.
func TestDenyAliases(t *testing.T) {
	dir, err := filepath.EvalSymlinks(denyTree(t))
	if err != nil {
		t.Fatal(err)
	}
	id := func(p string) string {
		info, err := os.Stat(filepath.Join(dir, p))
		if err != nil {
			t.Fatal(err)
		}
		st := info.Sys().(*syscall.Stat_t)
		return fmt.Sprintf("/.vol/%d/%d", st.Dev, st.Ino)
	}
	if err := os.Symlink("/System/Volumes/Data"+dir+"/.env", filepath.Join(dir, "alias")); err != nil {
		t.Fatal(err)
	}
	data := "/System/Volumes/Data" + dir
	for _, rules := range [][]string{
		{"Read(.env)", "Read(secrets)"},
		{"Read(/" + dir + "/**/.env)", "Read(/" + dir + "/secrets/**)"},
		{"Read(/" + data + "/**/.env)", "Read(/" + data + "/secrets/**)"},
	} {
		for _, p := range []string{
			".env", "alias", "secrets/key.txt", data + "/.env", data + "/secrets/key.txt", "/.nofollow" + dir + "/.env", "/.resolve/1" + dir + "/.env",
			id(".env"), id("secrets/key.txt"), id("secrets") + "/key.txt", id("secrets"), data + "/secrets", "/.nofollow" + dir + "/secrets",
		} {
			if _, err := os.Stat(filepath.Join("/", p)); err != nil && filepath.IsAbs(p) {
				t.Logf("no %s here", p)
				continue
			}
			for tool, a := range map[string]args{"Read": {"file_path": p}, "Grep": {"path": p, "pattern": denySecret, "output_mode": "content"}} {
				r := toolCall(t, dir, denyRules(t, rules...), tool, a)
				if text := resultText(r); !r.IsError || strings.Contains(text, denySecret) {
					t.Errorf("%s: %s %s: %s", rules, tool, p, text)
				}
			}
		}
		for _, root := range []string{data, "/.nofollow" + dir, id(".")} {
			r := toolCall(t, dir, denyRules(t, rules...), "Grep", args{"path": root, "pattern": denySecret, "output_mode": "content"})
			if text := resultText(r); strings.Contains(text, ".env") || strings.Contains(text, "key.txt") || !strings.Contains(text, "ok.txt") {
				t.Errorf("%s: Grep in %s: %s", rules, root, text)
			}
		}
	}
}
