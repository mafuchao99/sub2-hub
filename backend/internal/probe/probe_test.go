package probe

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGenerateAndGradeCandyProblem(t *testing.T) {
	prob := GenerateCandyProblem()
	require.NotEmpty(t, prob.Seed)
	require.NotEmpty(t, prob.Prompt)
	require.Len(t, prob.ExpectedJSON, 4)

	expectedBytes, err := json.Marshal(prob.ExpectedJSON)
	require.NoError(t, err)

	// Case 1: Full-strength model passes with high reasoning_tokens
	passRes := GradeCandyResponse(prob, &OpenAIResponse{
		HTTPStatus:      200,
		ResponseModel:   "gpt-5.4-2026-11-12",
		OutputText:      "```json\n" + string(expectedBytes) + "\n```",
		ReasoningTokens: 420,
	}, "gpt-5.4", "high", 80)
	assert.Equal(t, "pass", passRes.Verdict)
	assert.True(t, passRes.Matched)
	assert.Equal(t, 100.0, passRes.TotalScore)
	assert.Empty(t, passRes.RedFlags)

	// Case 2: Non-integer float (e.g. 23.9) must be rejected (P1-18)
	floatMap := map[string]any{}
	for k, v := range prob.ExpectedJSON {
		floatMap[k] = float64(v) + 0.9
	}
	floatBytes, _ := json.Marshal(floatMap)
	floatRes := GradeCandyResponse(prob, &OpenAIResponse{
		HTTPStatus:      200,
		ResponseModel:   "gpt-5.4",
		OutputText:      string(floatBytes),
		ReasoningTokens: 300,
	}, "gpt-5.4", "high", 80)
	assert.False(t, floatRes.Matched)
	assert.Contains(t, floatRes.RedFlags, "candy_json_invalid")

	// Case 3: Extra unexpected keys must fail (P1-18)
	extraMap := map[string]int{"extra_key": 999}
	for k, v := range prob.ExpectedJSON {
		extraMap[k] = v
	}
	extraBytes, _ := json.Marshal(extraMap)
	extraRes := GradeCandyResponse(prob, &OpenAIResponse{
		HTTPStatus:      200,
		ResponseModel:   "gpt-5.4",
		OutputText:      string(extraBytes),
		ReasoningTokens: 300,
	}, "gpt-5.4", "high", 80)
	assert.False(t, extraRes.Matched)
	assert.Contains(t, extraRes.RedFlags, "candy_extra_keys")

	// Case 4: Missing response.model must be flagged as model_missing (P1-20)
	missingModel := GradeCandyResponse(prob, &OpenAIResponse{
		HTTPStatus:      200,
		ResponseModel:   "",
		OutputText:      string(expectedBytes),
		ReasoningTokens: 300,
	}, "gpt-5.4", "high", 80)
	assert.Contains(t, missingModel.RedFlags, "model_missing")

	// Case 5: Reasoning stripped (reasoning_tokens=0) must trigger hard red flag
	zeroReason := GradeCandyResponse(prob, &OpenAIResponse{
		HTTPStatus:      200,
		ResponseModel:   "gpt-5.4",
		OutputText:      string(expectedBytes),
		ReasoningTokens: 0,
	}, "gpt-5.4", "high", 80)
	assert.Equal(t, "degraded", zeroReason.Verdict)
	assert.Contains(t, zeroReason.RedFlags, "reasoning_tokens_zero")

	// Case 6: Silent downgrade to mini model must trigger model_mismatch red flag
	downgrade := GradeCandyResponse(prob, &OpenAIResponse{
		HTTPStatus:      200,
		ResponseModel:   "gpt-5.4-mini-2026-08-01",
		OutputText:      string(expectedBytes),
		ReasoningTokens: 200,
	}, "gpt-5.4", "high", 80)
	assert.Equal(t, "degraded", downgrade.Verdict)
	assert.Contains(t, downgrade.RedFlags, "model_mismatch")
}

func TestIsModelFamilyMatch(t *testing.T) {
	cases := []struct {
		expected string
		actual   string
		want     bool
	}{
		{"gpt-5.4", "gpt-5.4", true},
		{"gpt-5.4", "gpt-5.4-2026-11-12", true},
		{"gpt-5.4", "openai/gpt-5.4-2026-11-12", true},
		{"gpt-5.4", "gpt-5.4-mini", false},
		{"gpt-5.4", "gpt-5.4-unknown-variant", false},
		{"gpt-5.4", "gpt-4o-mini", false},
		{"gpt-6.3-astra", "gpt-6.3-astra-2026-12-01", true},
		{"gpt-6.3-astra", "gpt-5-mini-2026-08-07", false},
	}
	for _, tc := range cases {
		assert.Equal(t, tc.want, IsModelFamilyMatch(tc.expected, tc.actual), "expected=%s actual=%s", tc.expected, tc.actual)
	}
}

func TestCrossProtocolFallbackParsing(t *testing.T) {
	// Chat completions payload returned even when Responses parser is tried first (P1-21)
	chatPayload := []byte(`{"model":"gpt-5.4","choices":[{"finish_reason":"stop","message":{"content":"hello world"}}],"usage":{"prompt_tokens":10,"completion_tokens":20,"completion_tokens_details":{"reasoning_tokens":120}}}`)
	var out OpenAIResponse
	err := parseResponsesAPI(chatPayload, &out)
	require.Error(t, err, "responses parser must reject chat completions payload without output")

	err = parseChatCompletionsAPI(chatPayload, &out)
	require.NoError(t, err)
	assert.Equal(t, "hello world", out.OutputText)
	assert.Equal(t, 120, out.ReasoningTokens)
}

func TestValidateTargetURLBlocksInternalGateways(t *testing.T) {
	client := NewOpenAIClientWithOptions(OpenAIClientOptions{
		AllowInsecureHTTP:         false,
		AllowInternalGatewayProbe: false,
	})
	assert.NoError(t, client.ValidateTargetURL("https://api.openai.com"))
	assert.Error(t, client.ValidateTargetURL("http://api.openai.com"))
	assert.Error(t, client.ValidateTargetURL("https://sub2-bridge:8080"))
	assert.Error(t, client.ValidateTargetURL("https://new-api:3000"))
}

func TestAuditAndSanitizePandaSVG(t *testing.T) {
	// Include XSS scripts, foreignObject, external image, and CSS @import to verify strict XML whitelist (P1-24)
	var sb strings.Builder
	sb.WriteString(`<svg viewBox="0 0 800 500" xmlns="http://www.w3.org/2000/svg" onload="alert(1)">`)
	sb.WriteString(`<style>@import url("https://evil.example/a.css");</style>`)
	sb.WriteString(`<script>alert('xss')</script>`)
	sb.WriteString(`<foreignObject><div>bad</div></foreignObject>`)
	sb.WriteString(`<image href="https://evil.example/tracker.png" width="10" height="10"/>`)
	sb.WriteString(`<rect width="800" height="500" fill="#eef3ec" onclick="evil()" />`)
	for i := 0; i < 22; i++ {
		sb.WriteString(`<path d="M 10 20 Q 50 80 120 40 T 240 90 Z" fill="#222" stroke="#111" stroke-width="2" />`)
	}
	sb.WriteString(`<circle cx="200" cy="300" r="45" fill="none" stroke="#333" stroke-width="5" />`)
	sb.WriteString(`<circle cx="420" cy="300" r="45" fill="none" stroke="#333" stroke-width="5" />`)
	sb.WriteString(`</svg>`)

	audit := AuditAndSanitizePandaSVG(sb.String(), "stop")
	assert.True(t, audit.Valid)
	assert.True(t, audit.HasViewBox)
	assert.GreaterOrEqual(t, audit.ElementsCount, 24)
	lower := strings.ToLower(audit.SanitizedSVG)
	assert.NotContains(t, lower, "<script")
	assert.NotContains(t, lower, "onload=")
	assert.NotContains(t, lower, "onclick=")
	assert.NotContains(t, lower, "foreignobject")
	assert.NotContains(t, lower, "<image")
	assert.NotContains(t, lower, "evil.example")

	// Tiny lazy SVG must fail complexity baseline
	tiny := `<svg viewBox="0 0 100 100"><circle cx="50" cy="50" r="10"/></svg>`
	tinyAudit := AuditAndSanitizePandaSVG(tiny, "stop")
	assert.False(t, tinyAudit.Valid)
	assert.Contains(t, tinyAudit.RedFlags, "panda_svg_too_simple")
}
