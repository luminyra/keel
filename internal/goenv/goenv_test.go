package goenv

import (
	"os"
	"path/filepath"
	"testing"
)

func TestGet(t *testing.T) {
	file := filepath.Join(t.TempDir(), "env")
	if err := os.WriteFile(file, []byte("GOPROXY=off\nGOFLAGS=-tags=file\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		env  []string
		want string
	}{
		{[]string{"GOENV=off"}, "GOFLAGS=-x"},
		{[]string{"GOENV=" + file}, "GOFLAGS=-tags=file -x"},
		{[]string{"GOENV=" + file, "GOFLAGS="}, "GOFLAGS=-tags=file -x"},
		{[]string{"GOENV=" + file, "GOFLAGS=-tags=a", "GOFLAGS=-tags=b"}, "GOFLAGS=-tags=b -x"},
		{[]string{"GOENV=" + file + ".none"}, "GOFLAGS=-x"},
	} {
		if got := AddFlags(tt.env, "-x"); got != tt.want {
			t.Errorf("AddFlags(%q) = %q, want %q", tt.env, got, tt.want)
		}
	}
	if got := Get([]string{"GOENV=" + file}, "GOPROXY"); got != "off" {
		t.Errorf("GOPROXY = %q", got)
	}
	// Without GOENV, the file is in the user's configuration directory.
	home := t.TempDir()
	for _, v := range []string{"HOME", "XDG_CONFIG_HOME", "AppData"} {
		t.Setenv(v, home)
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "go"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "go", "env"), []byte("GOFLAGS=-tags=home\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := Get(nil, "GOFLAGS"); got != "-tags=home" {
		t.Errorf("Get = %q", got)
	}
	for _, v := range []string{"HOME", "XDG_CONFIG_HOME", "AppData"} {
		t.Setenv(v, "")
	}
	if got := Get(nil, "GOFLAGS"); got != "" {
		t.Errorf("Get without a configuration directory = %q", got)
	}
}
