package hostname

import (
	"strings"
	"testing"
)

func TestASCII(t *testing.T) {
	for in, want := range map[string]string{
		"Go.Dev": "go.dev", "a_b.test": "a_b.test", "::1": "::1",
		"\uff11\uff12\uff17.\uff10.\uff10.\uff11": "127.0.0.1", "127\u30020\u30020\u30021": "127.0.0.1", "\uff49nternal.test": "internal.test",
		"b\u00fccher.example": "xn--bcher-kva.example", "bu\u0308cher.example": "xn--bcher-kva.example", "\u00df.example": "xn--zca.example",
		"\u2100.example": "", "a\uff0fb": "", "\uff1a": "", "\uff05": "", "\u00ad": "", "a\xff": "",
	} {
		got, err := ASCII(in)
		if got != want || (err != nil) != (want == "") {
			t.Errorf("ASCII(%q) = %q, %v, want %q", in, got, err, want)
		}
	}
	if Same("\uff27o.dev.") != "go.dev" || Same("A\uff0fB") != "a\uff0fb" {
		t.Error("Same")
	}
}

func TestCheck(t *testing.T) {
	for _, ok := range []string{"localhost", "a.b-c.test", "my_host", "db1.", "10.example", "xn--bcher-kva.example"} {
		if err := Check(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"", ".", "a..b", ".a", "-a", "a-", "a,b", "a b", "127.1", "10.0.0", "[::1", strings.Repeat("a", 64)} {
		if Check(bad) == nil {
			t.Errorf("%q is accepted", bad)
		}
	}
}
