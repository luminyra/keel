package lines

import (
	"strings"
	"testing"
)

func TestPage(t *testing.T) {
	entries := []string{"a", "b", "c"}
	if got := Page(entries, 5, 0); got != "" {
		t.Fatalf("%q", got)
	}
	if got := Page(entries, 0, 0); got != "a\nb\nc\n" {
		t.Fatalf("%q", got)
	}
	long := []string{strings.Repeat("x", MaxBytes-1), "y"}
	if got := Page(long, 0, 0); !strings.Contains(got, "Showing results 1-1 of 2") {
		t.Fatalf("%q", got[len(got)-60:])
	}
	if Cut("héllo", 2) != "h… [line truncated]" {
		t.Fatal(Cut("héllo", 2))
	}
}
