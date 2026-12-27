package sub2

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestResolveMappedModelDeterministicLongestPrefix(t *testing.T) {
	mapping := map[string]string{
		"gpt-6.3-astra": "gpt-5.4",
		"codex-*":       "gpt-5.3-*",
		"codex-pro-*":   "gpt-5.4-pro-*",
		"*":             "gpt-fallback",
	}
	assert.Equal(t, "gpt-5.4", ResolveMappedModel("gpt-6.3-astra", mapping, "default-m"))
	// Longest prefix "codex-pro-*" MUST deterministically win over "codex-*" (P1-19)
	assert.Equal(t, "gpt-5.4-pro-v2", ResolveMappedModel("codex-pro-v2", mapping, "default-m"))
	assert.Equal(t, "gpt-5.3-mini", ResolveMappedModel("codex-mini", mapping, "default-m"))
	assert.Equal(t, "gpt-fallback", ResolveMappedModel("unknown-model", mapping, "default-m"))
	assert.Equal(t, "default-m", ResolveMappedModel("any", nil, "default-m"))
	assert.Equal(t, "passthrough", ResolveMappedModel("passthrough", nil, ""))
}

func TestIsDirectAPIKeyTypeAndSanitizeDisplay(t *testing.T) {
	assert.True(t, IsDirectAPIKeyType("apikey"))
	assert.True(t, IsDirectAPIKeyType("api_key"))
	assert.False(t, IsDirectAPIKeyType("upstream"))
	assert.False(t, IsDirectAPIKeyType("oauth"))

	assert.Equal(t, "https://api.openai.com", SanitizeBaseURLDisplay("https://api.openai.com/v1?secret=123", "apikey"))
	assert.Equal(t, "invalid://masked", SanitizeBaseURLDisplay("://bad-url?token=sk-123", "apikey"))
}
