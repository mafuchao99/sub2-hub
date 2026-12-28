package probe

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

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
	assert.Contains(t, audit.SanitizedSVG, `xmlns="http://www.w3.org/2000/svg"`, "root svg must retain SVG xmlns for resvg/usvg rendering")
	lower := strings.ToLower(audit.SanitizedSVG)
	assert.NotContains(t, lower, "<script")
	assert.NotContains(t, lower, "onload=")
	assert.NotContains(t, lower, "onclick=")
	assert.NotContains(t, lower, "foreignobject")
	assert.NotContains(t, lower, "<image")
	assert.NotContains(t, lower, "evil.example")

	// Missing xmlns on root <svg> must be auto-injected, while foreign xmlns on child elements is stripped
	noXMLNS := strings.Replace(sb.String(), `xmlns="http://www.w3.org/2000/svg"`, "", 1)
	noXMLNS = strings.Replace(noXMLNS, `<rect `, `<rect xmlns="http://www.w3.org/1999/xhtml" `, 1)
	auditInjected := AuditAndSanitizePandaSVG(noXMLNS, "stop")
	assert.True(t, auditInjected.Valid)
	assert.Contains(t, auditInjected.SanitizedSVG, `xmlns="http://www.w3.org/2000/svg"`)
	assert.NotContains(t, auditInjected.SanitizedSVG, "xhtml")

	// Native SMIL animations (<animate>, <animateTransform>), <defs>, <pattern>, <filter>, and local <use href="#...">
	// must be preserved freely, while external <use href="https://..."> and SMIL targeting href/on* are blocked.
	var smil strings.Builder
	smil.WriteString(`<svg viewBox="0 0 800 500" xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink">`)
	smil.WriteString(`<defs>`)
	smil.WriteString(`<filter id="softShadow"><feGaussianBlur stdDeviation="3"/></filter>`)
	smil.WriteString(`<pattern id="dots" width="20" height="20" patternUnits="userSpaceOnUse"><circle cx="5" cy="5" r="2" fill="#ccc"/></pattern>`)
	smil.WriteString(`<path id="spoke" d="M-50 0H50"/>`)
	smil.WriteString(`<g id="wheel"><use href="#spoke"/><use xlink:href="#spoke" transform="rotate(45)"/>`)
	smil.WriteString(`<animateTransform attributeName="transform" type="rotate" from="0" to="360" dur="1s" repeatCount="indefinite" onbegin="alert(1)"/>`)
	smil.WriteString(`<animate attributeName="href" to="https://evil.example/x.svg" dur="1s"/>`)
	smil.WriteString(`</g>`)
	smil.WriteString(`</defs>`)
	smil.WriteString(`<rect width="800" height="500" fill="url(#dots)" filter="url(#softShadow)"/>`)
	smil.WriteString(`<use href="https://evil.example/bad.svg#p"/>`)
	smil.WriteString(`<a href="javascript:alert(1)"><circle cx="10" cy="10" r="5"/></a>`)
	for i := 0; i < 20; i++ {
		smil.WriteString(`<path d="M 10 20 Q 50 80 120 40 T 240 90 Z" fill="#222"><animate attributeName="opacity" values="0.8;1;0.8" dur="2s" repeatCount="indefinite"/></path>`)
	}
	smil.WriteString(`<use href="#wheel" transform="translate(200 350)"/>`)
	smil.WriteString(`<use href="#wheel" transform="translate(550 350)"/>`)
	smil.WriteString(`</svg>`)

	smilAudit := AuditAndSanitizePandaSVG(smil.String(), "completed")
	assert.True(t, smilAudit.Valid)
	assert.Contains(t, smilAudit.SanitizedSVG, `<animateTransform `)
	assert.Contains(t, smilAudit.SanitizedSVG, `<animate `)
	assert.Contains(t, smilAudit.SanitizedSVG, `href="#wheel"`)
	assert.Contains(t, smilAudit.SanitizedSVG, `href="#spoke"`)
	assert.Contains(t, smilAudit.SanitizedSVG, `<feGaussianBlur `)
	assert.Contains(t, smilAudit.SanitizedSVG, `<pattern `)
	smilLower := strings.ToLower(smilAudit.SanitizedSVG)
	assert.NotContains(t, smilLower, "evil.example")
	assert.NotContains(t, smilLower, "onbegin")
	assert.NotContains(t, smilLower, "javascript:")
	assert.NotContains(t, smilLower, `attributename="href"`)

	// Tiny lazy SVG must fail complexity baseline
	tiny := `<svg viewBox="0 0 100 100"><circle cx="50" cy="50" r="10"/></svg>`
	tinyAudit := AuditAndSanitizePandaSVG(tiny, "stop")
	assert.False(t, tinyAudit.Valid)
	assert.Contains(t, tinyAudit.RedFlags, "panda_svg_too_simple")
}

func TestOpenAIClientResponsesSSEStreaming(t *testing.T) {
	var capturedBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/v1/responses", r.URL.Path)
		require.NoError(t, json.NewDecoder(r.Body).Decode(&capturedBody))

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)

		events := []string{
			": keep-alive\n\n",
			"event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\",\"model\":\"gpt-6.3-astra\"}}\n\n",
			"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"<svg \"}\n\n",
			"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"viewBox=\\\"0 0 800 500\\\"></svg>\"}\n\n",
			"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"model\":\"gpt-6.3-astra\",\"status\":\"completed\",\"usage\":{\"input_tokens\":320,\"output_tokens\":4100,\"output_tokens_details\":{\"reasoning_tokens\":1850}}}}\n\n",
			"data: [DONE]\n\n",
		}
		for _, chunk := range events {
			_, _ = fmt.Fprint(w, chunk)
			if flusher != nil {
				flusher.Flush()
			}
		}
	}))
	defer srv.Close()

	client := NewOpenAIClient(5 * time.Second)
	resp, err := client.Do(context.Background(), OpenAIRequest{
		BaseURL:         srv.URL,
		APIKey:          "sk-test-1234567890",
		APIMode:         "responses",
		Model:           "gpt-6.3-astra",
		ReasoningEffort: "high",
		SystemPrompt:    "sys",
		UserPrompt:      "usr",
		MaxOutputTokens: 0,
	})
	require.NoError(t, err)
	require.NotNil(t, resp)

	assert.Equal(t, true, capturedBody["stream"])
	_, hasMaxTokens := capturedBody["max_output_tokens"]
	assert.False(t, hasMaxTokens, "max_output_tokens should be omitted when MaxOutputTokens is 0")

	assert.Equal(t, http.StatusOK, resp.HTTPStatus)
	assert.Equal(t, "gpt-6.3-astra", resp.ResponseModel)
	assert.Equal(t, `<svg viewBox="0 0 800 500"></svg>`, resp.OutputText)
	assert.Equal(t, "completed", resp.FinishReason)
	assert.Equal(t, 320, resp.InputTokens)
	assert.Equal(t, 4100, resp.OutputTokens)
	assert.Equal(t, 1850, resp.ReasoningTokens)
}

func TestOpenAIClientChatCompletionsSSEStreaming(t *testing.T) {
	var capturedBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/v1/chat/completions", r.URL.Path)
		require.NoError(t, json.NewDecoder(r.Body).Decode(&capturedBody))

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, strings.Join([]string{
			`data: {"id":"chatcmpl-1","model":"gpt-5.4","choices":[{"index":0,"delta":{"content":"{\"a\":"},"finish_reason":null}]}`,
			``,
			`data: {"id":"chatcmpl-1","model":"gpt-5.4","choices":[{"index":0,"delta":{"content":"1}"},"finish_reason":"stop"}]}`,
			``,
			`data: {"id":"chatcmpl-1","model":"gpt-5.4","choices":[],"usage":{"prompt_tokens":88,"completion_tokens":450,"completion_tokens_details":{"reasoning_tokens":310}}}`,
			``,
			`data: [DONE]`,
			``,
		}, "\n"))
	}))
	defer srv.Close()

	client := NewOpenAIClient(5 * time.Second)
	resp, err := client.Do(context.Background(), OpenAIRequest{
		BaseURL:         srv.URL,
		APIKey:          "sk-test-1234567890",
		APIMode:         "chat_completions",
		Model:           "gpt-5.4",
		ReasoningEffort: "high",
		SystemPrompt:    "sys",
		UserPrompt:      "usr",
	})
	require.NoError(t, err)
	assert.Equal(t, true, capturedBody["stream"])
	assert.Equal(t, map[string]any{"include_usage": true}, capturedBody["stream_options"])
	assert.Equal(t, "gpt-5.4", resp.ResponseModel)
	assert.Equal(t, `{"a":1}`, resp.OutputText)
	assert.Equal(t, "stop", resp.FinishReason)
	assert.Equal(t, 88, resp.InputTokens)
	assert.Equal(t, 450, resp.OutputTokens)
	assert.Equal(t, 310, resp.ReasoningTokens)
}

func TestOpenAIClientErrorDetailsAndElapsedTiming(t *testing.T) {
	t.Run("non-2xx json error body", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"type":"permission_error","code":"ip_blocked","message":"access denied by upstream WAF"}}`))
		}))
		defer srv.Close()

		client := NewOpenAIClient(5 * time.Second)
		resp, err := client.Do(context.Background(), OpenAIRequest{
			BaseURL: srv.URL,
			APIKey:  "sk-test-1234567890",
			APIMode: "responses",
			Model:   "gpt-6.3-astra",
		})
		require.Error(t, err)
		require.NotNil(t, resp)
		assert.Equal(t, http.StatusForbidden, resp.HTTPStatus)
		assert.Contains(t, err.Error(), "HTTP 403")
		assert.Contains(t, err.Error(), "access denied by upstream WAF")
	})

	t.Run("non-2xx html gateway timeout", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusGatewayTimeout)
			_, _ = w.Write([]byte(`<html><head><title>504 Gateway Time-out</title></head><body><h1>504 Gateway Time-out</h1></body></html>`))
		}))
		defer srv.Close()

		client := NewOpenAIClient(5 * time.Second)
		resp, err := client.Do(context.Background(), OpenAIRequest{
			BaseURL: srv.URL,
			APIKey:  "sk-test-1234567890",
			APIMode: "responses",
			Model:   "gpt-6.3-astra",
		})
		require.Error(t, err)
		require.NotNil(t, resp)
		assert.Equal(t, http.StatusGatewayTimeout, resp.HTTPStatus)
		assert.Contains(t, err.Error(), "504 Gateway Time-out")
	})

	t.Run("sse response.failed event", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprint(w, "event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"error\":{\"code\":\"server_error\",\"message\":\"upstream worker overloaded\"}}}\n\n")
		}))
		defer srv.Close()

		client := NewOpenAIClient(5 * time.Second)
		resp, err := client.Do(context.Background(), OpenAIRequest{
			BaseURL: srv.URL,
			APIKey:  "sk-test-1234567890",
			APIMode: "responses",
			Model:   "gpt-6.3-astra",
		})
		require.Error(t, err)
		require.NotNil(t, resp)
		assert.Contains(t, err.Error(), "upstream worker overloaded")
	})

	t.Run("sse string error payload", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprint(w, "data: {\"error\":\"upstream rate limit exceeded\"}\n\n")
		}))
		defer srv.Close()

		client := NewOpenAIClient(5 * time.Second)
		resp, err := client.Do(context.Background(), OpenAIRequest{
			BaseURL: srv.URL,
			APIKey:  "sk-test-1234567890",
			APIMode: "responses",
			Model:   "gpt-6.3-astra",
		})
		require.Error(t, err)
		require.NotNil(t, resp)
		assert.Contains(t, err.Error(), "upstream rate limit exceeded")
	})

	t.Run("http 200 json error despite event-stream header", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"error":{"message":"insufficient quota"}}`))
		}))
		defer srv.Close()

		client := NewOpenAIClient(5 * time.Second)
		resp, err := client.Do(context.Background(), OpenAIRequest{
			BaseURL: srv.URL,
			APIKey:  "sk-test-1234567890",
			APIMode: "responses",
			Model:   "gpt-6.3-astra",
		})
		require.Error(t, err)
		require.NotNil(t, resp)
		assert.Contains(t, err.Error(), "insufficient quota")
	})

	t.Run("request timeout still records elapsed totalMs", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-time.After(500 * time.Millisecond):
			case <-r.Context().Done():
			}
		}))
		defer srv.Close()

		client := NewOpenAIClient(60 * time.Millisecond)
		resp, err := client.Do(context.Background(), OpenAIRequest{
			BaseURL: srv.URL,
			APIKey:  "sk-test-1234567890",
			APIMode: "responses",
			Model:   "gpt-6.3-astra",
		})
		require.Error(t, err)
		require.NotNil(t, resp)
		assert.GreaterOrEqual(t, resp.TotalMs, 40)
	})

	t.Run("responses sse returns immediately on response.completed even if stream stays open", func(t *testing.T) {
		release := make(chan struct{})
		defer close(release)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			flusher, _ := w.(http.Flusher)
			_, _ = fmt.Fprint(w, "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"model\":\"gpt-6.3-astra\"}}\n\n")
			_, _ = fmt.Fprint(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"<svg viewBox=\\\"0 0 800 500\\\"></svg>\"}\n\n")
			_, _ = fmt.Fprint(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"model\":\"gpt-6.3-astra\",\"status\":\"completed\",\"usage\":{\"input_tokens\":100,\"output_tokens\":500,\"output_tokens_details\":{\"reasoning_tokens\":200}}}}\n")
			if flusher != nil {
				flusher.Flush()
			}
			// Simulate proxy keeping SSE stream open past completion without closing TCP/HTTP stream.
			select {
			case <-release:
			case <-r.Context().Done():
			case <-time.After(3 * time.Second):
			}
		}))
		defer srv.Close()

		client := NewOpenAIClient(2 * time.Second)
		started := time.Now()
		resp, err := client.Do(context.Background(), OpenAIRequest{
			BaseURL: srv.URL,
			APIKey:  "sk-test-1234567890",
			APIMode: "responses",
			Model:   "gpt-6.3-astra",
		})
		require.NoError(t, err)
		require.NotNil(t, resp)
		assert.Less(t, time.Since(started), time.Second, "should not wait for EOF after response.completed")
		assert.Equal(t, "gpt-6.3-astra", resp.ResponseModel)
		assert.Equal(t, `<svg viewBox="0 0 800 500"></svg>`, resp.OutputText)
		assert.Equal(t, 200, resp.ReasoningTokens)
	})

	t.Run("chat sse returns immediately on [DONE] even if stream stays open", func(t *testing.T) {
		release := make(chan struct{})
		defer close(release)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			flusher, _ := w.(http.Flusher)
			_, _ = fmt.Fprint(w, "data: {\"model\":\"gpt-5.4\",\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n")
			_, _ = fmt.Fprint(w, "data: {\"model\":\"gpt-5.4\",\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":20,\"completion_tokens_details\":{\"reasoning_tokens\":5}}}\n")
			_, _ = fmt.Fprint(w, "data: [DONE]\n")
			if flusher != nil {
				flusher.Flush()
			}
			select {
			case <-release:
			case <-r.Context().Done():
			case <-time.After(3 * time.Second):
			}
		}))
		defer srv.Close()

		client := NewOpenAIClient(2 * time.Second)
		started := time.Now()
		resp, err := client.Do(context.Background(), OpenAIRequest{
			BaseURL: srv.URL,
			APIKey:  "sk-test-1234567890",
			APIMode: "chat_completions",
			Model:   "gpt-5.4",
		})
		require.NoError(t, err)
		require.NotNil(t, resp)
		assert.Less(t, time.Since(started), time.Second, "should not wait for EOF after [DONE]")
		assert.Equal(t, "ok", resp.OutputText)
		assert.Equal(t, 5, resp.ReasoningTokens)
	})

	t.Run("mid-stream timeout preserves model and includes progress diagnostics", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			flusher, _ := w.(http.Flusher)
			_, _ = fmt.Fprint(w, "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"model\":\"gpt-6.3-astra\"}}\n\n")
			_, _ = fmt.Fprint(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"<svg viewBox=\\\"0 0 800 500\\\">\"}\n\n")
			if flusher != nil {
				flusher.Flush()
			}
			select {
			case <-r.Context().Done():
			case <-time.After(2 * time.Second):
			}
		}))
		defer srv.Close()

		client := NewOpenAIClient(150 * time.Millisecond)
		resp, err := client.Do(context.Background(), OpenAIRequest{
			BaseURL: srv.URL,
			APIKey:  "sk-test-1234567890",
			APIMode: "responses",
			Model:   "gpt-6.3-astra",
		})
		require.Error(t, err)
		require.NotNil(t, resp)
		assert.Equal(t, "gpt-6.3-astra", resp.ResponseModel)
		assert.Equal(t, `<svg viewBox="0 0 800 500">`, resp.OutputText)
		assert.Contains(t, err.Error(), "timeout=150ms")
		assert.Contains(t, err.Error(), "events=2")
		assert.Contains(t, err.Error(), "text_chars=27")
		assert.Contains(t, err.Error(), "last_event=response.output_text.delta")
	})
}
