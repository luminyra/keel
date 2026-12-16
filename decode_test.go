package keel

import (
	"encoding/json/jsontext"
	"strings"
	"testing"
)

func TestCallDecodeErrors(t *testing.T) {
	type args struct {
		FilePath string `json:"file_path"`
		Limit    int    `json:"limit,omitzero"`
		Skip     string `json:"-"`
	}
	tests := []struct{ in, want string }{
		{`{"path":"a"}`, `unknown argument "path"; the arguments are: file_path, limit`},
		{`{"file_path":3}`, `argument "file_path" must be a string, not a number`},
		{`{"limit":"x"}`, `argument "limit" must be an integer, not a string`},
		{`[1]`, `the arguments must be a JSON object`},
		{`{"file_path":`, `not valid JSON`},
	}
	for _, tt := range tests {
		c := &Call{Args: jsontext.Value(tt.in)}
		var a args
		err := c.Decode(&a)
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("Decode(%s) = %v, want %q", tt.in, err, tt.want)
		}
		if err != nil && strings.Contains(err.Error(), "keel.") {
			t.Errorf("Decode(%s) leaks Go types: %v", tt.in, err)
		}
	}
}
