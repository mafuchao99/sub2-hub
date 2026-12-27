package probe

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/proxy"
)

const maxResponseBodyBytes = 4 << 20 // 4 MiB safety cap

var blockedGatewayHosts = map[string]struct{}{
	"new-api":     {},
	"sub2-bridge": {},
	"sub2api":     {},
}

type OpenAIClientOptions struct {
	Timeout                   time.Duration
	AllowInsecureHTTP         bool
	AllowInternalGatewayProbe bool
}

type OpenAIRequest struct {
	BaseURL         string
	APIKey          string
	ProxyURL        string
	APIMode         string // "responses" | "chat_completions"
	Model           string
	ReasoningEffort string // "none" | "low" | "medium" | "high"
	SystemPrompt    string
	UserPrompt      string
	MaxOutputTokens int
}

type OpenAIResponse struct {
	HTTPStatus      int
	ResponseModel   string
	OutputText      string
	FinishReason    string
	InputTokens     int
	OutputTokens    int
	ReasoningTokens int
	HeaderMs        int
	TotalMs         int
}

type OpenAIClient struct {
	opts       OpenAIClientOptions
	mu         sync.Mutex
	transports map[string]*http.Transport
}

func NewOpenAIClient(timeout time.Duration) *OpenAIClient {
	return NewOpenAIClientWithOptions(OpenAIClientOptions{
		Timeout:           timeout,
		AllowInsecureHTTP: true, // unit tests / httptest compatibility when called directly
	})
}

func NewOpenAIClientWithOptions(opts OpenAIClientOptions) *OpenAIClient {
	if opts.Timeout <= 0 {
		opts.Timeout = 120 * time.Second
	}
	return &OpenAIClient{
		opts:       opts,
		transports: make(map[string]*http.Transport),
	}
}

func (c *OpenAIClient) CloseIdleConnections() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, tr := range c.transports {
		tr.CloseIdleConnections()
	}
}

func (c *OpenAIClient) ValidateTargetURL(rawURL string) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return errors.New("invalid upstream base_url")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && !(scheme == "http" && c.opts.AllowInsecureHTTP) {
		return fmt.Errorf("upstream scheme %q rejected (HTTPS required)", scheme)
	}
	host := strings.ToLower(u.Hostname())
	if !c.opts.AllowInternalGatewayProbe {
		if _, blocked := blockedGatewayHosts[host]; blocked {
			return fmt.Errorf("refusing to probe internal billing gateway host %q", host)
		}
	}
	return nil
}

func (c *OpenAIClient) getTransport(proxyURL string) (*http.Transport, error) {
	key := strings.TrimSpace(proxyURL)

	c.mu.Lock()
	if tr, ok := c.transports[key]; ok {
		c.mu.Unlock()
		return tr, nil
	}
	c.mu.Unlock()

	dialer := &net.Dialer{
		Timeout:   15 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	tr := &http.Transport{
		DialContext:           dialer.DialContext,
		MaxIdleConns:          32,
		MaxIdleConnsPerHost:   4,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: c.opts.Timeout,
		ExpectContinueTimeout: 2 * time.Second,
	}

	if key != "" {
		parsed, err := url.Parse(key)
		if err != nil {
			return nil, fmt.Errorf("invalid proxy url: %w", err)
		}
		switch strings.ToLower(parsed.Scheme) {
		case "http", "https":
			tr.Proxy = http.ProxyURL(parsed)
		case "socks5", "socks5h":
			var auth *proxy.Auth
			if parsed.User != nil {
				pwd, _ := parsed.User.Password()
				auth = &proxy.Auth{
					User:     parsed.User.Username(),
					Password: pwd,
				}
			}
			socksDialer, err := proxy.SOCKS5("tcp", parsed.Host, auth, dialer)
			if err != nil {
				return nil, fmt.Errorf("build socks5 dialer: %w", err)
			}
			if ctxDialer, ok := socksDialer.(proxy.ContextDialer); ok {
				tr.DialContext = ctxDialer.DialContext
			} else {
				tr.DialContext = func(_ context.Context, network, addr string) (net.Conn, error) {
					return socksDialer.Dial(network, addr)
				}
			}
		default:
			return nil, fmt.Errorf("unsupported proxy scheme %q", parsed.Scheme)
		}
	}

	c.mu.Lock()
	if existing, ok := c.transports[key]; ok {
		c.mu.Unlock()
		tr.CloseIdleConnections()
		return existing, nil
	}
	if len(c.transports) >= 64 {
		for k, old := range c.transports {
			old.CloseIdleConnections()
			delete(c.transports, k)
			break
		}
	}
	c.transports[key] = tr
	c.mu.Unlock()
	return tr, nil
}

func (c *OpenAIClient) Do(ctx context.Context, req OpenAIRequest) (*OpenAIResponse, error) {
	if strings.TrimSpace(req.APIKey) == "" {
		return nil, errors.New("upstream api_key is empty")
	}
	if err := c.ValidateTargetURL(req.BaseURL); err != nil {
		return nil, err
	}
	tr, err := c.getTransport(req.ProxyURL)
	if err != nil {
		return nil, err
	}

	endpoint := buildOpenAIEndpoint(req.BaseURL, req.APIMode)
	bodyBytes, err := buildRequestPayload(req)
	if err != nil {
		return nil, err
	}

	callCtx, cancel := context.WithTimeout(ctx, c.opts.Timeout)
	defer cancel()

	httpReq, err := http.NewRequestWithContext(callCtx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("create http request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+req.APIKey)
	httpReq.Header.Set("User-Agent", "sub2-hub-probe/1.0")

	// Never follow redirects blindly so credentials cannot be forwarded to an unintended host.
	client := &http.Client{
		Transport: tr,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	startedAt := time.Now()
	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("upstream request failed: %w", err)
	}
	headerMs := int(time.Since(startedAt).Milliseconds())
	defer resp.Body.Close()

	rawBody, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBodyBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read upstream response: %w", err)
	}
	totalMs := int(time.Since(startedAt).Milliseconds())

	out := &OpenAIResponse{
		HTTPStatus: resp.StatusCode,
		HeaderMs:   headerMs,
		TotalMs:    totalMs,
	}
	if len(rawBody) > maxResponseBodyBytes {
		return out, errors.New("upstream response exceeded 4 MiB limit")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return out, fmt.Errorf("upstream returned HTTP %d", resp.StatusCode)
	}

	if req.APIMode == "responses" {
		if err := parseResponsesAPI(rawBody, out); err != nil {
			if fallbackErr := parseChatCompletionsAPI(rawBody, out); fallbackErr != nil {
				return out, err
			}
		}
	} else {
		if err := parseChatCompletionsAPI(rawBody, out); err != nil {
			if fallbackErr := parseResponsesAPI(rawBody, out); fallbackErr != nil {
				return out, err
			}
		}
	}
	return out, nil
}

func buildOpenAIEndpoint(baseURL, apiMode string) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		base = "https://api.openai.com"
	}
	suffix := "/chat/completions"
	if apiMode == "responses" {
		suffix = "/responses"
	}
	if strings.HasSuffix(base, "/v1") {
		return base + suffix
	}
	return base + "/v1" + suffix
}

func buildRequestPayload(req OpenAIRequest) ([]byte, error) {
	maxTokens := req.MaxOutputTokens
	if maxTokens <= 0 {
		maxTokens = 2048
	}

	if req.APIMode == "responses" {
		payload := map[string]any{
			"model":             req.Model,
			"max_output_tokens": maxTokens,
			"store":             false,
			"input": []map[string]any{
				{"role": "system", "content": req.SystemPrompt},
				{"role": "user", "content": req.UserPrompt},
			},
		}
		if eff := strings.TrimSpace(req.ReasoningEffort); eff != "" && eff != "none" {
			payload["reasoning"] = map[string]any{"effort": eff}
		}
		return json.Marshal(payload)
	}

	payload := map[string]any{
		"model":                 req.Model,
		"max_completion_tokens": maxTokens,
		"messages": []map[string]any{
			{"role": "system", "content": req.SystemPrompt},
			{"role": "user", "content": req.UserPrompt},
		},
	}
	if eff := strings.TrimSpace(req.ReasoningEffort); eff != "" && eff != "none" {
		payload["reasoning_effort"] = eff
	}
	return json.Marshal(payload)
}

func parseResponsesAPI(raw []byte, out *OpenAIResponse) error {
	var body struct {
		Model             string `json:"model"`
		Status            string `json:"status"`
		OutputText        string `json:"output_text"`
		IncompleteDetails *struct {
			Reason string `json:"reason"`
		} `json:"incomplete_details"`
		Output []struct {
			Type    string `json:"type"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"output"`
		Usage struct {
			InputTokens         int `json:"input_tokens"`
			OutputTokens        int `json:"output_tokens"`
			OutputTokensDetails struct {
				ReasoningTokens int `json:"reasoning_tokens"`
			} `json:"output_tokens_details"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return fmt.Errorf("decode responses json: %w", err)
	}
	// Require actual Responses API structure (output_text or output array) so Chat Completions payloads trigger fallback!
	if strings.TrimSpace(body.OutputText) == "" && len(body.Output) == 0 {
		return errors.New("not a responses api payload")
	}

	text := strings.TrimSpace(body.OutputText)
	if text == "" {
		var sb strings.Builder
		for _, item := range body.Output {
			for _, part := range item.Content {
				if part.Text != "" {
					sb.WriteString(part.Text)
				}
			}
		}
		text = strings.TrimSpace(sb.String())
	}

	out.ResponseModel = body.Model
	out.OutputText = text
	out.InputTokens = body.Usage.InputTokens
	out.OutputTokens = body.Usage.OutputTokens
	out.ReasoningTokens = body.Usage.OutputTokensDetails.ReasoningTokens
	if body.IncompleteDetails != nil && body.IncompleteDetails.Reason != "" {
		out.FinishReason = body.IncompleteDetails.Reason
	} else {
		out.FinishReason = body.Status
	}
	return nil
}

func parseChatCompletionsAPI(raw []byte, out *OpenAIResponse) error {
	var body struct {
		Model   string `json:"model"`
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens            int `json:"prompt_tokens"`
			CompletionTokens        int `json:"completion_tokens"`
			CompletionTokensDetails struct {
				ReasoningTokens int `json:"reasoning_tokens"`
			} `json:"completion_tokens_details"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return fmt.Errorf("decode chat completions json: %w", err)
	}
	// Require actual choices array so Responses API payloads cleanly fall through.
	if len(body.Choices) == 0 {
		return errors.New("not a chat completions payload")
	}
	out.ResponseModel = body.Model
	out.OutputText = strings.TrimSpace(body.Choices[0].Message.Content)
	out.FinishReason = body.Choices[0].FinishReason
	out.InputTokens = body.Usage.PromptTokens
	out.OutputTokens = body.Usage.CompletionTokens
	out.ReasoningTokens = body.Usage.CompletionTokensDetails.ReasoningTokens
	return nil
}

var reSnapshotDateSuffix = regexp.MustCompile(`^-(?:20\d{2}-\d{2}-\d{2}|20\d{6}|latest|preview|preview-\d{2}-\d{2})$`)

// IsModelFamilyMatch verifies exact model match or standard dated snapshot suffix,
// rejecting silent downgrades like "-mini", "-nano", or unrelated variants.
func IsModelFamilyMatch(expectedModel, actualModel string) bool {
	exp := strings.ToLower(strings.TrimSpace(expectedModel))
	act := strings.ToLower(strings.TrimSpace(actualModel))
	if exp == "" || act == "" {
		return false
	}
	if idx := strings.LastIndex(act, "/"); idx >= 0 {
		act = act[idx+1:]
	}
	if idx := strings.LastIndex(exp, "/"); idx >= 0 {
		exp = exp[idx+1:]
	}
	if act == exp {
		return true
	}
	if !strings.HasPrefix(act, exp) {
		return false
	}
	suffix := strings.TrimPrefix(act, exp)
	return reSnapshotDateSuffix.MatchString(suffix)
}
