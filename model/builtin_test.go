package model

import "testing"

func TestBuiltinProviders(t *testing.T) {
	for _, b := range builtins {
		got, ok := LookupBuiltin(b.Name)
		if !ok || got != b.Builtin || Dialects[got.Dialect] == nil {
			t.Fatalf("invalid built-in provider %q", b.Name)
		}
		for _, prefix := range b.prefixes {
			if GuessBuiltin(prefix+"-test") != got {
				t.Errorf("unexpected provider for %q", prefix)
			}
		}
		if got.APIKeyEnv != "" {
			name := DefaultModel(func(key string) string {
				if key == got.APIKeyEnv {
					return "set"
				}
				return ""
			})
			if GuessBuiltin(name) != got {
				t.Errorf("wrong default for %q: %s", got.Name, name)
			}
		}
	}
	if _, ok := LookupBuiltin("openai-other"); ok || GuessBuiltin("unknown") != (Builtin{}) {
		t.Fatal("unknown provider matched")
	}
}
