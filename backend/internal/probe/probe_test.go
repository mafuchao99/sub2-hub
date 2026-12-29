package probe

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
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

	// TEST-11 / P1-08: Premature EOF without response.completed / [DONE] / finish_reason must return error
	// while preserving partial text & metadata so runner classifies it as infra_error instead of false degraded.
	t.Run("premature sse eof returns error with partial capture", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprint(w, "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"model\":\"gpt-6.3-astra\"}}\n\n")
			_, _ = fmt.Fprint(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"<svg viewBox=\\\"0 0 800 500\\\">\"}\n\n")
			// Connection closes normally (EOF) without response.completed or usage!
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
		assert.Contains(t, err.Error(), "prematurely")
		require.NotNil(t, resp)
		assert.Equal(t, "gpt-6.3-astra", resp.ResponseModel)
		assert.Equal(t, `<svg viewBox="0 0 800 500">`, resp.OutputText)
		assert.GreaterOrEqual(t, resp.FirstTokenMs, 0)
	})
}

func TestOpenAIClientHostConcurrencyCapAndSecretScrubbing(t *testing.T) {
	var inFlight, maxSeen int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		cur := atomic.AddInt32(&inFlight, 1)
		for {
			prev := atomic.LoadInt32(&maxSeen)
			if cur <= prev || atomic.CompareAndSwapInt32(&maxSeen, prev, cur) {
				break
			}
		}
		time.Sleep(40 * time.Millisecond)
		atomic.AddInt32(&inFlight, -1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "gpt-6.3-astra", "status": "completed", "output_text": `{"ok":1}`,
			"usage": map[string]any{"input_tokens": 10, "output_tokens": 10, "output_tokens_details": map[string]any{"reasoning_tokens": 50}},
		})
	}))
	defer srv.Close()

	client := NewOpenAIClientWithOptions(OpenAIClientOptions{
		Timeout:           5 * time.Second,
		AllowInsecureHTTP: true,
		HostConcurrency:   1,
	})
	done := make(chan error, 3)
	for i := 0; i < 3; i++ {
		go func() {
			_, err := client.Do(context.Background(), OpenAIRequest{
				BaseURL: srv.URL, APIKey: "sk-test-1234567890", APIMode: "responses", Model: "gpt-6.3-astra",
			})
			done <- err
		}()
	}
	for i := 0; i < 3; i++ {
		require.NoError(t, <-done)
	}
	assert.Equal(t, int32(1), atomic.LoadInt32(&maxSeen), "HostConcurrency=1 must serialize concurrent probes to the same host")

	// TEST-19: ScrubSecrets removes exact API keys, proxy passwords, and generic token patterns.
	scrubbed := ScrubSecrets(
		"upstream failed for https://user:proxyPass99@proxy.local with Bearer tok_abc123 and customKeyXYZ",
		"customKeyXYZ",
		"http://user:proxyPass99@proxy.local:8080",
	)
	assert.NotContains(t, scrubbed, "proxyPass99")
	assert.NotContains(t, scrubbed, "tok_abc123")
	assert.NotContains(t, scrubbed, "customKeyXYZ")
}

func TestVisionJudgeConcurrencyCapAnd429Cooldown(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if atomic.AddInt32(&hits, 1) == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "gpt-4.1-mini",
			"choices": []map[string]any{{
				"finish_reason": "stop",
				"message":       map[string]any{"content": `{"has_subject":true,"has_scene":true,"has_accessory":true,"has_prop_item":true,"coherent_composition":true,"visual_score":90,"reason":"ok"}`},
			}},
		})
	}))
	defer srv.Close()

	judge := NewHTTPVisionJudgeWithOptions(HTTPVisionJudgeOptions{
		AllowInsecureHTTP: true,
		MaxConcurrency:    1,
		StartGap:          20 * time.Millisecond,
	})
	settings := VisionJudgeSettings{
		Enabled: true, BaseURL: srv.URL, APIKey: "sk-judge-12345", Model: "gpt-4.1-mini", MinScore: 70, TimeoutSec: 5,
	}
	_, err := judge.Evaluate(context.Background(), settings, PandaPromptSpec{Prompt: "draw"}, []byte{0x89, 0x50})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "429")

	// Subsequent call waits for cooldown (1s) and succeeds cleanly.
	started := time.Now()
	verdict, err := judge.Evaluate(context.Background(), settings, PandaPromptSpec{Prompt: "draw"}, []byte{0x89, 0x50})
	require.NoError(t, err)
	assert.True(t, verdict.Passed)
	assert.GreaterOrEqual(t, time.Since(started), 800*time.Millisecond)
}

func TestOpenAIAndJudgePostWaitPreSendRejectionAndGlobalStartGap(t *testing.T) {
	// 1. R1-B01 + R1-H01: Post-wait PreSendCheck after HostConcurrency wait aborts with 0 HTTP calls,
	// and global StartGap spaces real HTTP request arrivals.
	var hitTimes []time.Time
	var hitMu int32
	entered := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := atomic.AddInt32(&hitMu, 1)
		if n == 1 {
			close(entered)
			<-release
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "gpt-6.3-astra", "status": "completed", "output_text": `{"ok":1}`,
			"usage": map[string]any{"input_tokens": 10, "output_tokens": 10, "output_tokens_details": map[string]any{"reasoning_tokens": 50}},
		})
	}))
	defer srv.Close()

	client := NewOpenAIClientWithOptions(OpenAIClientOptions{
		Timeout:           5 * time.Second,
		AllowInsecureHTTP: true,
		HostConcurrency:   1,
	})
	done1 := make(chan error, 1)
	go func() {
		_, err := client.Do(context.Background(), OpenAIRequest{
			BaseURL: srv.URL, APIKey: "sk-test-1234567890", APIMode: "responses", Model: "gpt-6.3-astra",
		})
		done1 <- err
	}()
	<-entered

	var paused atomic.Bool
	done2 := make(chan error, 1)
	go func() {
		_, err := client.Do(context.Background(), OpenAIRequest{
			BaseURL: srv.URL, APIKey: "sk-test-1234567890", APIMode: "responses", Model: "gpt-6.3-astra",
			PreSendCheck: func(_ context.Context) error {
				if paused.Load() {
					return fmt.Errorf("channel paused during host wait")
				}
				return nil
			},
		})
		done2 <- err
	}()
	time.Sleep(30 * time.Millisecond)
	paused.Store(true)
	close(release)
	require.NoError(t, <-done1)
	err2 := <-done2
	require.ErrorIs(t, err2, ErrPreOutboundRejected)
	assert.Equal(t, int32(1), atomic.LoadInt32(&hitMu), "rejected post-wait request must incur 0 HTTP hits")

	// 2. R1-H01 / R2-H03 / TEST-01 & TEST-02: Global StartGap enforces real HTTP launch spacing
	// EVEN WHEN PreSendCheck is slow (slow auth must NEVER compress real inter-launch gaps),
	// and rejected PreSendCheck must NOT burn a launch slot.
	var (
		gapTimesMu sync.Mutex
		gapTimes   []time.Time
	)
	gapSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		gapTimesMu.Lock()
		gapTimes = append(gapTimes, time.Now())
		gapTimesMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "gpt-6.3-astra", "status": "completed", "output_text": `{"ok":1}`,
			"usage": map[string]any{"input_tokens": 10, "output_tokens": 10, "output_tokens_details": map[string]any{"reasoning_tokens": 50}},
		})
	}))
	defer gapSrv.Close()
	pacedClient := NewOpenAIClientWithOptions(OpenAIClientOptions{
		Timeout:           5 * time.Second,
		AllowInsecureHTTP: true,
		StartGap:          80 * time.Millisecond,
	})
	gapDone := make(chan error, 4)
	for i := 0; i < 4; i++ {
		idx := i
		go func() {
			_, e := pacedClient.Do(context.Background(), OpenAIRequest{
				BaseURL: gapSrv.URL, APIKey: "sk-test-1234567890", APIMode: "responses", Model: "gpt-6.3-astra",
				PreSendCheck: func(_ context.Context) error {
					if idx == 0 {
						// Slow DB authorization check (longer than StartGap!) must NOT compress gap to next request.
						time.Sleep(110 * time.Millisecond)
						return nil
					}
					if idx == 3 {
						return fmt.Errorf("rejected during launch gate")
					}
					time.Sleep(5 * time.Millisecond)
					return nil
				},
			})
			gapDone <- e
		}()
	}
	rejectedCnt := 0
	for i := 0; i < 4; i++ {
		if err := <-gapDone; err != nil {
			require.ErrorIs(t, err, ErrPreOutboundRejected)
			rejectedCnt++
		}
	}
	assert.Equal(t, 1, rejectedCnt)
	require.Len(t, gapTimes, 3, "exactly 3 authorized requests must reach upstream")
	for i := 1; i < len(gapTimes); i++ {
		delta := gapTimes[i].Sub(gapTimes[i-1])
		assert.GreaterOrEqual(t, delta, 65*time.Millisecond, "adjacent HTTP receive timestamps (%d->%d) must honor StartGap even with slow PreSendCheck (got %v)", i-1, i, delta)
	}
	_ = hitTimes

	// 2b. R2-M03 / R2-B01 / R3-B01: Legitimate SVG IDs like "mask-background" must NOT false-positive,
	// while exact, URL-encoded, and whitespace-split secrets MUST be BOTH detected AND scrubbed!
	validSVG := `<svg viewBox="0 0 800 600"><defs><mask id="mask-background"><rect width="800" height="600" fill="#fff"/></mask></defs><g id="task-panel" mask="url(#mask-background)"><circle cx="200" cy="200" r="80"/></g></svg>`
	assert.False(t, ContainsKnownSecret(validSVG, "custom_nonstandard_key+99"), "valid SVG with mask-background must never false-positive")
	assert.Equal(t, validSVG, ScrubSecrets(validSVG, "custom_nonstandard_key+99"), "valid SVG must remain untouched by ScrubSecrets")
	assert.True(t, ContainsKnownSecret(`<svg><text>custom_nonstandard_key+99</text></svg>`, "custom_nonstandard_key+99"), "exact non-standard secret must be caught")
	assert.True(t, ContainsKnownSecret(`<svg><text>custom_nonstandard_key%2B99</text></svg>`, "custom_nonstandard_key+99"), "URL-encoded secret must be caught")
	assert.True(t, ContainsKnownSecret("<svg><text>custom_nonstandard_\nkey+99</text></svg>", "custom_nonstandard_key+99"), "whitespace-split secret must be caught")
	scrubbedSplit := ScrubSecrets("upstream err: custom_nonstandard_\n  key+99 failed", "custom_nonstandard_key+99")
	assert.NotContains(t, stripWhitespace(scrubbedSplit), "custom_nonstandard_key+99", "ScrubSecrets must eliminate whitespace-split secrets")
	assert.Contains(t, scrubbedSplit, "[REDACTED]")
	assert.Contains(t, scrubbedSplit, "upstream err:")
	assert.Contains(t, scrubbedSplit, "failed")

	// 2d. R3-H02: Concurrent 429 landing during PreSendCheck (MaxConcurrency=2) must force a second
	// cooldown wait AND a second PreSendCheck; disabling during the 429 cooldown must incur 0 extra HTTP hits!
	var r3JudgeHits, r3PreSendCalls atomic.Int32
	var r3JudgeDisabled atomic.Bool
	r3Req1InHTTP := make(chan struct{})
	r3AllowReq1429 := make(chan struct{})
	r3Req1Returned := make(chan struct{})
	r3JudgeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := r3JudgeHits.Add(1)
		if n == 1 {
			close(r3Req1InHTTP)
			<-r3AllowReq1429
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "gpt-4.1-mini",
			"choices": []map[string]any{{
				"finish_reason": "stop",
				"message":       map[string]any{"content": `{"has_subject":true,"has_scene":true,"has_accessory":true,"has_prop_item":true,"coherent_composition":true,"visual_score":90,"reason":"ok"}`},
			}},
		})
	}))
	defer r3JudgeSrv.Close()

	jConc2 := NewHTTPVisionJudgeWithOptions(HTTPVisionJudgeOptions{
		AllowInsecureHTTP: true,
		MaxConcurrency:    2,
	})
	r3Done1 := make(chan error, 1)
	go func() {
		_, e := jConc2.Evaluate(context.Background(), VisionJudgeSettings{
			Enabled: true, BaseURL: r3JudgeSrv.URL, APIKey: "sk-judge-a", Model: "gpt-4.1-mini", MinScore: 70, TimeoutSec: 5,
		}, PandaPromptSpec{Prompt: "draw"}, []byte{0x89, 0x50})
		close(r3Req1Returned)
		r3Done1 <- e
	}()
	<-r3Req1InHTTP

	r3Done2 := make(chan error, 1)
	go func() {
		origSettings := VisionJudgeSettings{
			Enabled: true, BaseURL: r3JudgeSrv.URL, APIKey: "sk-judge-a", Model: "gpt-4.1-mini", MinScore: 70, TimeoutSec: 5,
		}
		origSettings.PreSendCheck = func(_ context.Context) (*VisionJudgeSettings, error) {
			callNum := r3PreSendCalls.Add(1)
			if callNum == 1 {
				// Trigger Req1 to return 429 + record 1s cooldown WHILE Req2 is inside PreSendCheck #1!
				close(r3AllowReq1429)
				<-r3Req1Returned
				// Return fresh copy WITHOUT PreSendCheck (just like runner.go returns &origJudge) to verify
				// reserveJudgeLaunchSlot preserves preSend across the 429 retry loop!
				copyNoCb := origSettings
				copyNoCb.PreSendCheck = nil
				return &copyNoCb, nil
			}
			if r3JudgeDisabled.Load() {
				return nil, fmt.Errorf("judge disabled during 429 cooldown")
			}
			return &origSettings, nil
		}
		_, e := jConc2.Evaluate(context.Background(), origSettings, PandaPromptSpec{Prompt: "draw"}, []byte{0x89, 0x50})
		r3Done2 <- e
	}()
	// Wait until Req1's 429 has definitely been recorded and Req2 is waiting out the 1s cooldown, then disable judge!
	<-r3Req1Returned
	time.Sleep(50 * time.Millisecond)
	r3JudgeDisabled.Store(true)

	require.Error(t, <-r3Done1)
	require.ErrorIs(t, <-r3Done2, ErrPreOutboundRejected, "judge disabled during dynamic 429 cooldown must be rejected before HTTP send")
	assert.Equal(t, int32(2), r3PreSendCalls.Load(), "PreSendCheck must run again after dynamic 429 cooldown")
	assert.Equal(t, int32(1), r3JudgeHits.Load(), "rejected Req2 must incur 0 HTTP hits")

	// 2c. R2-B01: Judge Evaluate must scrub active APIKey BEFORE 120-rune truncation.
	longReasonKey := "judge_boundary_secret_xyz987"
	truncSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		reason := strings.Repeat("评", 110) + longReasonKey + "结尾"
		content, _ := json.Marshal(map[string]any{
			"has_subject": true, "has_scene": true, "has_accessory": true, "has_prop_item": true,
			"coherent_composition": true, "visual_score": 90, "reason": reason,
		})
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "gpt-4.1-mini",
			"choices": []map[string]any{{
				"finish_reason": "stop",
				"message":       map[string]any{"content": string(content)},
			}},
		})
	}))
	defer truncSrv.Close()
	truncJudge := NewHTTPVisionJudge(true)
	vTrunc, err := truncJudge.Evaluate(context.Background(), VisionJudgeSettings{
		Enabled: true, BaseURL: truncSrv.URL, APIKey: longReasonKey, Model: "gpt-4.1-mini", MinScore: 70, TimeoutSec: 5,
	}, PandaPromptSpec{Prompt: "draw"}, []byte{0x89, 0x50})
	require.NoError(t, err)
	assert.NotContains(t, vTrunc.Reason, "judge_boundary", "judge key spanning the 120-rune boundary must be scrubbed BEFORE truncation")

	// 3. R1-B01 + P1-07: Judge concurrency=1 caps peak concurrency AND PreSendCheck rejects if disabled during queue wait.
	var judgeInFlight, judgeMax, judgeHits int32
	judgeEntered := make(chan struct{})
	judgeRelease := make(chan struct{})
	judgeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := atomic.AddInt32(&judgeHits, 1)
		cur := atomic.AddInt32(&judgeInFlight, 1)
		for {
			prev := atomic.LoadInt32(&judgeMax)
			if cur <= prev || atomic.CompareAndSwapInt32(&judgeMax, prev, cur) {
				break
			}
		}
		if n == 1 {
			close(judgeEntered)
			<-judgeRelease
		}
		atomic.AddInt32(&judgeInFlight, -1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "gpt-4.1-mini",
			"choices": []map[string]any{{
				"finish_reason": "stop",
				"message":       map[string]any{"content": `{"has_subject":true,"has_scene":true,"has_accessory":true,"has_prop_item":true,"coherent_composition":true,"visual_score":90,"reason":"ok"}`},
			}},
		})
	}))
	defer judgeSrv.Close()

	jClient := NewHTTPVisionJudgeWithOptions(HTTPVisionJudgeOptions{
		AllowInsecureHTTP: true,
		MaxConcurrency:    1,
	})
	jDone1 := make(chan error, 1)
	go func() {
		_, e := jClient.Evaluate(context.Background(), VisionJudgeSettings{
			Enabled: true, BaseURL: judgeSrv.URL, APIKey: "sk-judge-1", Model: "gpt-4.1-mini", MinScore: 70, TimeoutSec: 5,
		}, PandaPromptSpec{Prompt: "draw"}, []byte{0x89, 0x50})
		jDone1 <- e
	}()
	<-judgeEntered

	var judgeDisabled atomic.Bool
	jDone2 := make(chan error, 1)
	go func() {
		_, e := jClient.Evaluate(context.Background(), VisionJudgeSettings{
			Enabled: true, BaseURL: judgeSrv.URL, APIKey: "sk-judge-1", Model: "gpt-4.1-mini", MinScore: 70, TimeoutSec: 5,
			PreSendCheck: func(_ context.Context) (*VisionJudgeSettings, error) {
				if judgeDisabled.Load() {
					return nil, fmt.Errorf("judge disabled during wait")
				}
				return nil, nil
			},
		}, PandaPromptSpec{Prompt: "draw"}, []byte{0x89, 0x50})
		jDone2 <- e
	}()
	time.Sleep(30 * time.Millisecond)
	judgeDisabled.Store(true)
	close(judgeRelease)
	require.NoError(t, <-jDone1)
	require.ErrorIs(t, <-jDone2, ErrPreOutboundRejected)
	assert.Equal(t, int32(1), atomic.LoadInt32(&judgeHits), "judge disabled during semaphore wait must incur 0 extra HTTP hits")
	assert.Equal(t, int32(1), atomic.LoadInt32(&judgeMax))

	// 4. R1-M04: Chat Completions SSE premature EOF (delta without finish_reason or [DONE]) must return error.
	chatEOFSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, "data: {\"model\":\"gpt-5.4\",\"choices\":[{\"delta\":{\"content\":\"partial\"},\"finish_reason\":null}]}\n\n")
		_, _ = fmt.Fprint(w, "data: {\"model\":\"gpt-5.4\",\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5}}\n\n")
	}))
	defer chatEOFSrv.Close()
	cResp, cErr := client.Do(context.Background(), OpenAIRequest{
		BaseURL: chatEOFSrv.URL, APIKey: "sk-test-1234567890", APIMode: "chat_completions", Model: "gpt-5.4",
	})
	require.Error(t, cErr)
	assert.Contains(t, cErr.Error(), "prematurely")
	require.NotNil(t, cResp)
	assert.Equal(t, "partial", cResp.OutputText)
}

func TestKnownSecretLengthUnicodeAndErrorTruncationBoundary(t *testing.T) {
	// 1. R4-B01: Table-driven coverage across short (2-3 chars), medium (4-7 chars), long non-standard keys,
	//    URL-encoded variants, and Unicode whitespace (\u00A0 NBSP, \u2003 EM SPACE, \u3000 IDEOGRAPHIC SPACE).
	cases := []struct {
		name   string
		secret string
		input  string
	}{
		{name: "2-char exact", secret: "k9", input: "auth failed for k9 on host"},
		{name: "2-char unicode NBSP split", secret: "k9", input: "auth failed for k\u00A09 on host"},
		{name: "3-char ideographic space split", secret: "x7z", input: "err x\u30007\u2003z end"},
		{name: "5-char exact", secret: "ab+12", input: "upstream rejected ab+12"},
		{name: "5-char URL encoded", secret: "ab+12", input: "upstream rejected ab%2B12"},
		{name: "5-char unicode EM space split", secret: "ab+12", input: "upstream rejected ab\u2003+\u00A012 ok"},
		{name: "long non-standard unicode split", secret: "custom_alpha_key+99", input: "err custom_alpha_\u3000key\u00A0+99 done"},
		{name: "proxy URL short password unicode split", secret: "http://u:p9@proxy:8080", input: "proxy p\u00A09 failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.True(t, ContainsKnownSecret(tc.input, tc.secret), "ContainsKnownSecret must detect %s", tc.name)
			scrubbed := ScrubSecrets(tc.input, tc.secret)
			assert.False(t, ContainsKnownSecret(scrubbed, tc.secret), "ScrubSecrets must remove all recoverable variants for %s (got %q)", tc.name, scrubbed)
			assert.NotContains(t, stripWhitespace(scrubbed), stripWhitespace(tc.secret), "normalized scrubbed output must not contain secret for %s", tc.name)
		})
	}

	// Legitimate SVG IDs like "mask-background" remain untouched with normal keys.
	validSVG := `<svg viewBox="0 0 800 600"><defs><mask id="mask-background"><rect width="800" height="600" fill="#fff"/></mask></defs><g id="task-panel" mask="url(#mask-background)"/></svg>`
	assert.False(t, ContainsKnownSecret(validSVG, "custom_alpha_key+99"))
	assert.Equal(t, validSVG, ScrubSecrets(validSVG, "custom_alpha_key+99"))

	// 2. R4-H01: Secrets spanning the 160-260 rune upstream error truncation boundary MUST be scrubbed
	//    BEFORE truncation across JSON, SSE, plain-text, and HTML error payloads!
	const boundaryKey = "boundary_custom_secret_xyz987654"
	client := NewOpenAIClientWithOptions(OpenAIClientOptions{
		Timeout:           5 * time.Second,
		AllowInsecureHTTP: true,
	})

	t.Run("JSON error boundary", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
			msg := strings.Repeat("x", 248) + boundaryKey + " tail"
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"message": msg}})
		}))
		defer srv.Close()
		_, err := client.Do(context.Background(), OpenAIRequest{
			BaseURL: srv.URL, APIKey: boundaryKey, APIMode: "responses", Model: "gpt-5.4",
		})
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "boundary_custom")
		assert.Contains(t, err.Error(), "[REDACTED]")
	})

	t.Run("SSE error event boundary", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			msg := strings.Repeat("y", 248) + boundaryKey + " sse_tail"
			payload, _ := json.Marshal(map[string]any{
				"type":  "error",
				"error": map[string]any{"message": msg},
			})
			_, _ = fmt.Fprintf(w, "data: %s\n\n", payload)
		}))
		defer srv.Close()
		_, err := client.Do(context.Background(), OpenAIRequest{
			BaseURL: srv.URL, APIKey: boundaryKey, APIMode: "responses", Model: "gpt-5.4",
		})
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "boundary_custom")
		assert.Contains(t, err.Error(), "[REDACTED]")
	})

	t.Run("Plain text error boundary", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = fmt.Fprint(w, strings.Repeat("z", 228)+boundaryKey+" plain_tail")
		}))
		defer srv.Close()
		_, err := client.Do(context.Background(), OpenAIRequest{
			BaseURL: srv.URL, APIKey: boundaryKey, APIMode: "responses", Model: "gpt-5.4",
		})
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "boundary_custom")
		assert.Contains(t, err.Error(), "[REDACTED]")
	})

	t.Run("HTML title error boundary", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusGatewayTimeout)
			_, _ = fmt.Fprintf(w, "<!doctype html><html><head><title>%s%s end</title></head><body>err</body></html>",
				strings.Repeat("h", 148), boundaryKey)
		}))
		defer srv.Close()
		_, err := client.Do(context.Background(), OpenAIRequest{
			BaseURL: srv.URL, APIKey: boundaryKey, APIMode: "responses", Model: "gpt-5.4",
		})
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "boundary_custom")
		assert.Contains(t, err.Error(), "[REDACTED]")
	})

	// 3. R4-M01: Streaming findIgnoringSpace avoids huge per-variant compact/index allocations on large clean SVGs.
	largeCleanSVG := `<svg viewBox="0 0 800 600">` + strings.Repeat(`<circle cx="100" cy="100" r="10" fill="#123456"/>`, 1400) + `</svg>`
	allocs := testing.AllocsPerRun(5, func() {
		if ContainsKnownSecret(largeCleanSVG, "custom_alpha_key+99", "http://u:pass1234@proxy:8080") {
			t.Fatal("unexpected match")
		}
	})
	assert.LessOrEqual(t, allocs, 30.0, "clean large SVG check must not allocate per-byte index slices")
}

func TestParseNonStreamingUsageFallbacksAndFailedStatus(t *testing.T) {
	// M8: Non-streaming Chat Completions with usage.output_tokens fallback via top-level parseNonStreamingPayload
	var chatOut OpenAIResponse
	rawChat := []byte(`{"model":"gpt-6.3-astra","choices":[{"finish_reason":"stop","message":{"content":"<svg/>"}}],"usage":{"input_tokens":50,"output_tokens":2400,"output_tokens_details":{"reasoning_tokens":300}}}`)
	require.NoError(t, parseNonStreamingPayload(rawChat, "chat_completions", &chatOut))
	assert.Equal(t, 50, chatOut.InputTokens)
	assert.Equal(t, 2400, chatOut.OutputTokens)
	assert.Equal(t, 300, chatOut.ReasoningTokens)

	// R2-M3: Hybrid payload with top-level status=failed AND valid choices must fail under BOTH
	// "responses" and "chat_completions" modes while preserving reported usage and partial output.
	rawHybridFailed := []byte(`{"model":"gpt-6.3-astra","status":"failed","output_text":"<svg>partial</svg>","choices":[{"finish_reason":"stop","message":{"content":"<svg>fake</svg>"}}],"usage":{"input_tokens":120,"output_tokens":980,"output_tokens_details":{"reasoning_tokens":410}},"error":{"message":"upstream failed"}}`)
	for _, apiMode := range []string{"responses", "chat_completions"} {
		t.Run("hybrid_failed_"+apiMode, func(t *testing.T) {
			var failedOut OpenAIResponse
			err := parseNonStreamingPayload(rawHybridFailed, apiMode, &failedOut)
			require.Error(t, err)
			assert.ErrorIs(t, err, errUpstreamResponseFailed)
			assert.Equal(t, 980, failedOut.OutputTokens)
			assert.Equal(t, 410, failedOut.ReasoningTokens)
			assert.Equal(t, "<svg>partial</svg>", failedOut.OutputText)
		})
	}

	// R2-M4: Secret spanning the 260-char truncation boundary inside a non-standard error object must be scrubbed BEFORE truncation
	// under BOTH protocol modes.
	secret := "sk_r2_boundary_secret_9988"
	rawBoundary := fmt.Sprintf(`{"model":"gpt-6.3-astra","status":"failed","error":{"custom_detail":"%s%s tail"}}`, strings.Repeat("x", 232), secret)
	for _, apiMode := range []string{"responses", "chat_completions"} {
		t.Run("boundary_secret_"+apiMode, func(t *testing.T) {
			var boundaryOut OpenAIResponse
			err := parseNonStreamingPayload([]byte(rawBoundary), apiMode, &boundaryOut, secret)
			require.Error(t, err)
			assert.NotContains(t, err.Error(), "sk_r2_boundary")
			assert.Contains(t, err.Error(), "[REDACTED]")
		})
	}

	// R4-M1: Non-standard field type ("output": "partial" string instead of array) alongside status="failed"
	// must STILL fail under BOTH protocol modes while preserving usage and partial output.
	rawMalformedOutputFailed := []byte(`{"status":"failed","output":"partial","choices":[{"finish_reason":"stop","message":{"content":"<svg>...</svg>"}}],"usage":{"completion_tokens":3000}}`)
	for _, apiMode := range []string{"responses", "chat_completions"} {
		t.Run("malformed_output_failed_"+apiMode, func(t *testing.T) {
			var malformedOut OpenAIResponse
			err := parseNonStreamingPayload(rawMalformedOutputFailed, apiMode, &malformedOut)
			require.Error(t, err)
			assert.ErrorIs(t, err, errUpstreamResponseFailed)
			assert.Equal(t, 3000, malformedOut.OutputTokens)
			assert.Equal(t, "partial", malformedOut.OutputText)
		})
	}
}
