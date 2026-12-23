package model

import (
	"strings"

	"github.com/luminyra/keel"
)

// known lists defaults for model families, matched by the longest name
// prefix. They are conservative published limits and may lag behind the
// providers; a configuration should set the values it relies on.
var known = []struct {
	prefix string
	info   keel.ModelInfo
}{
	{"claude-", keel.ModelInfo{Window: 200_000, MaxOutput: 32_000, Images: true}},
	{"claude-haiku-", keel.ModelInfo{Window: 200_000, MaxOutput: 16_000, Images: true}},
	{"gpt-5", keel.ModelInfo{Window: 400_000, MaxOutput: 128_000, Images: true}},
	{"gpt-4.1", keel.ModelInfo{Window: 1_047_576, MaxOutput: 32_768, Images: true}},
	{"gpt-4o", keel.ModelInfo{Window: 128_000, MaxOutput: 16_384, Images: true}},
	{"o3", keel.ModelInfo{Window: 200_000, MaxOutput: 100_000, Images: true}},
	{"o4", keel.ModelInfo{Window: 200_000, MaxOutput: 100_000, Images: true}},
	{"gemini-", keel.ModelInfo{Window: 1_048_576, MaxOutput: 65_536, Images: true}},
	{"deepseek-", keel.ModelInfo{Window: 128_000, MaxOutput: 8_192}},
	{"kimi-", keel.ModelInfo{Window: 256_000, MaxOutput: 16_384}},
	{"kimi-k3", keel.ModelInfo{Window: 1_048_576, MaxOutput: 131_072, Images: true}},
	{"moonshot-", keel.ModelInfo{Window: 128_000, MaxOutput: 16_384}},
	{"qwen", keel.ModelInfo{Window: 131_072, MaxOutput: 16_384}},
	{"glm-", keel.ModelInfo{Window: 200_000, MaxOutput: 16_384}},
}

// Lookup returns default limits for a model name such as
// "claude-sonnet-5-5" or "gpt-5.1": its context window, output limit and
// image support. The name is matched case-insensitively by the longest
// known prefix, after any "provider/" prefix. Dialect is not set. ok is
// false for unknown names.
func Lookup(name string) (info keel.ModelInfo, ok bool) {
	n := strings.ToLower(name)
	if _, last, ok := strings.CutLast(n, "/"); ok {
		n = last
	}
	best := -1
	for _, k := range known {
		if strings.HasPrefix(n, k.prefix) && len(k.prefix) > best {
			info, best = k.info, len(k.prefix)
		}
	}
	if best < 0 {
		return keel.ModelInfo{}, false
	}
	info.Name = name
	return info, true
}
