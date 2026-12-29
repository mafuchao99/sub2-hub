package probe

import (
	"bufio"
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

const (
	maxResponseBodyBytes = 4 << 20  // 4 MiB safety cap
	maxErrorBodyBytes    = 64 << 10 // 64 KiB cap when reading non-2xx error bodies
)

var (
	// ErrPreOutboundRejected indicates a pre-send authorization callback rejected the request
	// AFTER waiting on local semaphores/pacing and BEFORE issuing any outbound HTTP call (R1-B01).
	ErrPreOutboundRejected = errors.New("outbound request rejected by pre-send authorization")
	// ErrLocalConcurrencyWait indicates the request timed out or was canceled while waiting for
	// local host/proxy concurrency or global pacing slots, BEFORE contacting the upstream (R1-H07).
	ErrLocalConcurrencyWait = errors.New("local outbound concurrency or pacing wait canceled")
)

var (
	reHTMLTitle = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	reHTMLTags  = regexp.MustCompile(`<[^>]+>`)
)

var blockedGatewayHosts = map[string]struct{}{
	"new-api":     {},
	"sub2-bridge": {},
	"sub2api":     {},
}

type OpenAIClientOptions struct {
	Timeout                   time.Duration
	AllowInsecureHTTP         bool
	AllowInternalGatewayProbe bool
	HostConcurrency           int           // 0 = unlimited; caps concurrent requests per upstream host
	ProxyConcurrency          int           // 0 = unlimited; caps concurrent requests per proxy endpoint
	StartGap                  time.Duration // global minimum gap between consecutive outbound HTTP launches (R1-H01)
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
	// KnownSecrets optionally supplies additional credentials (e.g. source DSN) to scrub from
	// upstream error details BEFORE any truncation occurs (R4-H01). APIKey and ProxyURL are always included.
	KnownSecrets []string
	// PreSendCheck is invoked AFTER acquiring proxy/host semaphores and global StartGap pacer,
	// immediately before client.Do so paused/disabled/expired jobs incur zero upstream spend (R1-B01).
	PreSendCheck func(context.Context) error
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
	FirstTokenMs    int
	TotalMs         int
}

type transportEntry struct {
	tr       *http.Transport
	lastUsed time.Time
}

type scopedSemEntry struct {
	sem   chan struct{}
	inUse int
}

type OpenAIClient struct {
	opts        OpenAIClientOptions
	mu          sync.Mutex
	transports  map[string]*transportEntry
	hostSems    map[string]*scopedSemEntry
	proxySems   map[string]*scopedSemEntry
	launchGate  chan struct{}
	nextStartAt time.Time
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
		transports: make(map[string]*transportEntry),
		hostSems:   make(map[string]*scopedSemEntry),
		proxySems:  make(map[string]*scopedSemEntry),
		launchGate: make(chan struct{}, 1),
	}
}

func (c *OpenAIClient) CloseIdleConnections() {
	c.mu.Lock()
	trs := make([]*http.Transport, 0, len(c.transports))
	for _, entry := range c.transports {
		trs = append(trs, entry.tr)
	}
	c.mu.Unlock()
	for _, tr := range trs {
		tr.CloseIdleConnections()
	}
}

func (c *OpenAIClient) ValidateTargetURL(rawURL string) error {
	return ValidateOutboundURL(rawURL, c.opts.AllowInsecureHTTP, c.opts.AllowInternalGatewayProbe)
}

func (c *OpenAIClient) acquireScopedSem(ctx context.Context, m map[string]*scopedSemEntry, key string, limit int) (func(), error) {
	if limit <= 0 || key == "" {
		return func() {}, nil
	}
	c.mu.Lock()
	entry, ok := m[key]
	if !ok {
		entry = &scopedSemEntry{sem: make(chan struct{}, limit)}
		m[key] = entry
	}
	entry.inUse++
	c.mu.Unlock()

	releaseRef := func() {
		c.mu.Lock()
		entry.inUse--
		// Reclaim idle semaphore entries when map grows beyond 64 keys (R1-M03).
		if entry.inUse <= 0 && len(m) > 64 {
			delete(m, key)
		}
		c.mu.Unlock()
	}

	select {
	case entry.sem <- struct{}{}:
		return func() {
			<-entry.sem
			releaseRef()
		}, nil
	case <-ctx.Done():
		releaseRef()
		return nil, ctx.Err()
	}
}

// reserveGlobalLaunchSlot serializes final launch-gap wait, post-wait authorization, and launch
// timestamp commit WITHOUT holding the gate during the HTTP round-trip (R1-H01, R2-H03).
// Because nextStartAt is committed ONLY after preSend succeeds and immediately before client.Do,
// slow pre-send DB checks can NEVER compress the real HTTP start interval, and rejected probes
// never consume a pacing slot.
func (c *OpenAIClient) reserveGlobalLaunchSlot(ctx context.Context, preSend func(context.Context) error) error {
	gap := c.opts.StartGap
	if gap <= 0 {
		if preSend != nil {
			if err := preSend(ctx); err != nil {
				return fmt.Errorf("%w: %v", ErrPreOutboundRejected, err)
			}
		}
		return nil
	}

	select {
	case c.launchGate <- struct{}{}:
		defer func() { <-c.launchGate }()
	case <-ctx.Done():
		return fmt.Errorf("%w: global start gap gate: %v", ErrLocalConcurrencyWait, ctx.Err())
	}

	if wait := time.Until(c.nextStartAt); wait > 0 {
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("%w: global start gap: %v", ErrLocalConcurrencyWait, ctx.Err())
		case <-timer.C:
		}
	}

	if preSend != nil {
		if err := preSend(ctx); err != nil {
			return fmt.Errorf("%w: %v", ErrPreOutboundRejected, err)
		}
	}

	c.nextStartAt = time.Now().Add(gap)
	return nil
}

func (c *OpenAIClient) getTransport(proxyURL string) (*http.Transport, error) {
	key := strings.TrimSpace(proxyURL)
	now := time.Now()

	c.mu.Lock()
	if entry, ok := c.transports[key]; ok {
		entry.lastUsed = now
		tr := entry.tr
		c.mu.Unlock()
		return tr, nil
	}
	c.mu.Unlock()

	dialer := &net.Dialer{
		Timeout:   15 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	maxConnsPerHost := 0
	if c.opts.HostConcurrency > 0 {
		maxConnsPerHost = c.opts.HostConcurrency * 2
	}
	tr := &http.Transport{
		DialContext:           dialer.DialContext,
		MaxIdleConns:          32,
		MaxIdleConnsPerHost:   4,
		MaxConnsPerHost:       maxConnsPerHost,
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

	var evicted *http.Transport
	c.mu.Lock()
	if existing, ok := c.transports[key]; ok {
		existing.lastUsed = now
		res := existing.tr
		c.mu.Unlock()
		tr.CloseIdleConnections()
		return res, nil
	}
	if len(c.transports) >= 64 {
		var (
			oldestKey  string
			oldestTime time.Time
			found      bool
		)
		for k, entry := range c.transports {
			if !found || entry.lastUsed.Before(oldestTime) {
				oldestKey = k
				oldestTime = entry.lastUsed
				found = true
			}
		}
		if found {
			evicted = c.transports[oldestKey].tr
			delete(c.transports, oldestKey)
		}
	}
	c.transports[key] = &transportEntry{tr: tr, lastUsed: now}
	c.mu.Unlock()
	if evicted != nil {
		evicted.CloseIdleConnections()
	}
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

	// P1-06 / R1-H01 / R1-H07: Enforce deterministic proxy -> host concurrency caps + global HTTP start gap.
	// Any cancellation/timeout before outbound send is wrapped with ErrLocalConcurrencyWait so it is NEVER counted as upstream offline.
	if proxyKey := normalizeProxyKey(req.ProxyURL); proxyKey != "" && c.opts.ProxyConcurrency > 0 {
		releaseProxy, semErr := c.acquireScopedSem(callCtx, c.proxySems, proxyKey, c.opts.ProxyConcurrency)
		if semErr != nil {
			return nil, fmt.Errorf("%w: proxy slot: %v", ErrLocalConcurrencyWait, semErr)
		}
		defer releaseProxy()
	}
	if hostKey := normalizeHostKey(endpoint); hostKey != "" && c.opts.HostConcurrency > 0 {
		releaseHost, semErr := c.acquireScopedSem(callCtx, c.hostSems, hostKey, c.opts.HostConcurrency)
		if semErr != nil {
			return nil, fmt.Errorf("%w: upstream host slot: %v", ErrLocalConcurrencyWait, semErr)
		}
		defer releaseHost()
	}
	if err := c.reserveGlobalLaunchSlot(callCtx, req.PreSendCheck); err != nil {
		return nil, err
	}

	httpReq, err := http.NewRequestWithContext(callCtx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("create http request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream, application/json")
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
		return &OpenAIResponse{
			TotalMs: int(time.Since(startedAt).Milliseconds()),
		}, fmt.Errorf("upstream request failed: %w", err)
	}
	headerMs := int(time.Since(startedAt).Milliseconds())
	defer resp.Body.Close()

	out := &OpenAIResponse{
		HTTPStatus: resp.StatusCode,
		HeaderMs:   headerMs,
	}

	// R4-H01: Always scrub upstream error details with active credentials BEFORE truncating to 160-260 runes.
	reqSecrets := make([]string, 0, 2+len(req.KnownSecrets))
	reqSecrets = append(reqSecrets, req.APIKey, req.ProxyURL)
	reqSecrets = append(reqSecrets, req.KnownSecrets...)

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes))
		out.TotalMs = int(time.Since(startedAt).Milliseconds())
		if detail := extractUpstreamErrorDetail(errBody, reqSecrets...); detail != "" {
			return out, fmt.Errorf("upstream returned HTTP %d: %s", resp.StatusCode, detail)
		}
		return out, fmt.Errorf("upstream returned HTTP %d", resp.StatusCode)
	}

	limited := &countingLimitReader{
		r:     resp.Body,
		limit: maxResponseBodyBytes,
	}
	br := bufio.NewReaderSize(limited, 32*1024)

	firstByte, peekErr := peekFirstNonSpaceByte(br)
	isSSE := strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream")
	if peekErr == nil {
		if firstByte == '{' || firstByte == '[' {
			isSSE = false
		} else {
			isSSE = true
		}
	}

	if isSSE {
		parseErr := parseSSEStream(br, req.APIMode, c.opts.Timeout, startedAt, out, reqSecrets...)
		out.TotalMs = int(time.Since(startedAt).Milliseconds())
		if limited.exceeded {
			return out, errors.New("upstream response exceeded 4 MiB limit")
		}
		if parseErr != nil {
			return out, parseErr
		}
		return out, nil
	}

	rawBody, err := io.ReadAll(br)
	out.TotalMs = int(time.Since(startedAt).Milliseconds())
	out.FirstTokenMs = out.TotalMs
	if limited.exceeded {
		return out, errors.New("upstream response exceeded 4 MiB limit")
	}
	if err != nil {
		return out, fmt.Errorf("read upstream response: %w", err)
	}

	if err := parseNonStreamingPayload(rawBody, req.APIMode, out, reqSecrets...); err != nil {
		return out, err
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
	if req.APIMode == "responses" {
		payload := map[string]any{
			"model":  req.Model,
			"stream": true,
			"store":  false,
			"input": []map[string]any{
				{"role": "system", "content": req.SystemPrompt},
				{"role": "user", "content": req.UserPrompt},
			},
		}
		if req.MaxOutputTokens > 0 {
			payload["max_output_tokens"] = req.MaxOutputTokens
		}
		if eff := strings.TrimSpace(req.ReasoningEffort); eff != "" && eff != "none" {
			payload["reasoning"] = map[string]any{"effort": eff}
		}
		return json.Marshal(payload)
	}

	payload := map[string]any{
		"model":  req.Model,
		"stream": true,
		"stream_options": map[string]any{
			"include_usage": true,
		},
		"messages": []map[string]any{
			{"role": "system", "content": req.SystemPrompt},
			{"role": "user", "content": req.UserPrompt},
		},
	}
	if req.MaxOutputTokens > 0 {
		payload["max_completion_tokens"] = req.MaxOutputTokens
	}
	if eff := strings.TrimSpace(req.ReasoningEffort); eff != "" && eff != "none" {
		payload["reasoning_effort"] = eff
	}
	return json.Marshal(payload)
}

type countingLimitReader struct {
	r        io.Reader
	limit    int64
	read     int64
	exceeded bool
}

func (c *countingLimitReader) Read(p []byte) (int, error) {
	if c.read > c.limit {
		c.exceeded = true
		return 0, io.EOF
	}
	remaining := (c.limit + 1) - c.read
	if int64(len(p)) > remaining {
		p = p[:remaining]
	}
	n, err := c.r.Read(p)
	c.read += int64(n)
	if c.read > c.limit {
		c.exceeded = true
		return n, io.EOF
	}
	return n, err
}

func peekFirstNonSpaceByte(br *bufio.Reader) (byte, error) {
	for {
		b, err := br.ReadByte()
		if err != nil {
			return 0, err
		}
		if b == ' ' || b == '\t' || b == '\r' || b == '\n' {
			continue
		}
		_ = br.UnreadByte()
		return b, nil
	}
}

var errUpstreamResponseFailed = errors.New("upstream response failed")

// checkTopLevelFailedResponse catches explicit top-level status="failed" payloads BEFORE protocol
// dispatch so neither "responses" nor "chat_completions" mode can treat a hybrid failed payload as success,
// while preserving reported usage, partial output, and secret-scrubbed error details (R2-M3, R2-M4, R4-M1).
func checkTopLevelFailedResponse(raw []byte, out *OpenAIResponse, secrets ...string) error {
	// Step 1 (R4-M1): Determine status using a minimal struct so non-standard types on auxiliary fields
	// (e.g. "output": "partial") can NEVER cause unmarshal failure and bypass the failed check.
	var statusOnly struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(raw, &statusOnly); err != nil {
		return nil
	}
	if !strings.EqualFold(strings.TrimSpace(statusOnly.Status), "failed") {
		return nil
	}

	// Step 2: Best-effort extract auxiliary fields independently; any decode error on one field never alters the failed verdict.
	var rawFields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &rawFields)

	var modelStr string
	if mRaw, ok := rawFields["model"]; ok {
		_ = json.Unmarshal(mRaw, &modelStr)
	}
	var text string
	if otRaw, ok := rawFields["output_text"]; ok {
		_ = json.Unmarshal(otRaw, &text)
		text = strings.TrimSpace(text)
	}
	if text == "" {
		if outRaw, ok := rawFields["output"]; ok {
			var outputArr []struct {
				Type    string `json:"type"`
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			}
			if err := json.Unmarshal(outRaw, &outputArr); err == nil {
				var sb strings.Builder
				for _, item := range outputArr {
					if item.Type != "" && item.Type != "message" {
						continue
					}
					for _, part := range item.Content {
						if part.Type != "" && part.Type != "output_text" && part.Type != "text" {
							continue
						}
						if part.Text != "" {
							sb.WriteString(part.Text)
						}
					}
				}
				text = strings.TrimSpace(sb.String())
			} else {
				var outStr string
				if err2 := json.Unmarshal(outRaw, &outStr); err2 == nil {
					text = strings.TrimSpace(outStr)
				}
			}
		}
	}
	if text == "" {
		if chRaw, ok := rawFields["choices"]; ok {
			var choices []struct {
				Message struct {
					Content string `json:"content"`
				} `json:"message"`
			}
			if err := json.Unmarshal(chRaw, &choices); err == nil && len(choices) > 0 {
				text = strings.TrimSpace(choices[0].Message.Content)
			}
		}
	}

	if out != nil {
		out.ResponseModel = modelStr
		out.OutputText = text
		out.FinishReason = statusOnly.Status
		if uRaw, ok := rawFields["usage"]; ok {
			var usage struct {
				InputTokens             int `json:"input_tokens"`
				PromptTokens            int `json:"prompt_tokens"`
				OutputTokens            int `json:"output_tokens"`
				CompletionTokens        int `json:"completion_tokens"`
				OutputTokensDetails     struct {
					ReasoningTokens int `json:"reasoning_tokens"`
				} `json:"output_tokens_details"`
				CompletionTokensDetails struct {
					ReasoningTokens int `json:"reasoning_tokens"`
				} `json:"completion_tokens_details"`
			}
			if err := json.Unmarshal(uRaw, &usage); err == nil {
				if usage.InputTokens > 0 {
					out.InputTokens = usage.InputTokens
				} else {
					out.InputTokens = usage.PromptTokens
				}
				if usage.OutputTokens > 0 {
					out.OutputTokens = usage.OutputTokens
				} else {
					out.OutputTokens = usage.CompletionTokens
				}
				if usage.OutputTokensDetails.ReasoningTokens > 0 {
					out.ReasoningTokens = usage.OutputTokensDetails.ReasoningTokens
				} else {
					out.ReasoningTokens = usage.CompletionTokensDetails.ReasoningTokens
				}
			}
		}
	}

	detail := ""
	if errRaw, ok := rawFields["error"]; ok && hasNonNullRawJSON(errRaw) {
		detail = formatRawErrorJSON(errRaw, secrets...)
	}
	if detail == "" {
		detail = "response status=failed"
	}
	return fmt.Errorf("%w: %s", errUpstreamResponseFailed, detail)
}

func parseNonStreamingPayload(rawBody []byte, apiMode string, out *OpenAIResponse, secrets ...string) error {
	if err := checkTopLevelFailedResponse(rawBody, out, secrets...); err != nil {
		return err
	}
	if apiMode == "responses" {
		if err := parseResponsesAPI(rawBody, out, secrets...); err != nil {
			if errors.Is(err, errUpstreamResponseFailed) {
				return err
			}
			if fallbackErr := parseChatCompletionsAPI(rawBody, out); fallbackErr != nil {
				if detail := extractJSONErrorOnly(rawBody, secrets...); detail != "" {
					return fmt.Errorf("upstream error: %s", detail)
				}
				return err
			}
		}
		return nil
	}
	if err := parseChatCompletionsAPI(rawBody, out); err != nil {
		if fallbackErr := parseResponsesAPI(rawBody, out, secrets...); fallbackErr != nil {
			if errors.Is(fallbackErr, errUpstreamResponseFailed) {
				return fallbackErr
			}
			if detail := extractJSONErrorOnly(rawBody, secrets...); detail != "" {
				return fmt.Errorf("upstream error: %s", detail)
			}
			return err
		}
	}
	return nil
}

type sseErrorPayload struct {
	Message string `json:"message"`
	Type    string `json:"type"`
	Code    any    `json:"code"`
}

func (e *sseErrorPayload) format() string {
	if e == nil {
		return ""
	}
	parts := make([]string, 0, 3)
	if s := strings.TrimSpace(e.Type); s != "" {
		parts = append(parts, s)
	}
	if e.Code != nil {
		codeStr := strings.TrimSpace(fmt.Sprint(e.Code))
		if codeStr != "" && codeStr != "<nil>" && codeStr != e.Type {
			parts = append(parts, codeStr)
		}
	}
	msg := strings.TrimSpace(e.Message)
	if len(parts) > 0 && msg != "" {
		return fmt.Sprintf("%s: %s", strings.Join(parts, "/"), msg)
	}
	if msg != "" {
		return msg
	}
	return strings.Join(parts, "/")
}

func normalizeHostKey(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" {
		return ""
	}
	return strings.ToLower(u.Host)
}

func normalizeProxyKey(rawProxy string) string {
	trimmed := strings.TrimSpace(rawProxy)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" {
		return trimmed
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
}

func parseSSEStream(br *bufio.Reader, apiMode string, timeout time.Duration, startedAt time.Time, out *OpenAIResponse, secrets ...string) error {
	var (
		eventName string
		dataLines []string

		validEvents   int
		lastEventType string
		streamDone    bool
		firstTokenSet bool

		// Responses API streaming accumulator
		respSeen         bool
		respModel        string
		respFinishReason string
		respFinalText    string
		respDeltaText    strings.Builder
		respDoneText     strings.Builder
		respItemDoneText strings.Builder
		respInTok        int
		respOutTok       int
		respReasonTok    int

		// Chat Completions streaming accumulator
		chatSeen         bool
		chatModel        string
		chatFinishReason string
		chatDeltaText    strings.Builder
		chatInTok        int
		chatOutTok       int
		chatReasonTok    int
	)
	recordFirstToken := func() {
		if !firstTokenSet {
			firstTokenSet = true
			out.FirstTokenMs = int(time.Since(startedAt).Milliseconds())
		}
	}

	dispatchEvent := func() error {
		if len(dataLines) == 0 {
			eventName = ""
			return nil
		}
		rawData := strings.TrimSpace(strings.Join(dataLines, "\n"))
		curEvent := strings.TrimSpace(eventName)
		dataLines = dataLines[:0]
		eventName = ""

		if rawData == "" {
			return nil
		}
		if rawData == "[DONE]" {
			streamDone = true
			return nil
		}

		var ev struct {
			Type     string          `json:"type"`
			Model    string          `json:"model"`
			Delta    string          `json:"delta"`
			Text     string          `json:"text"`
			Message  string          `json:"message"`
			Code     any             `json:"code"`
			Error    json.RawMessage `json:"error"`
			Response *struct {
				Model             string          `json:"model"`
				Status            string          `json:"status"`
				OutputText        string          `json:"output_text"`
				Error             json.RawMessage `json:"error"`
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
				Usage *struct {
					InputTokens         int `json:"input_tokens"`
					OutputTokens        int `json:"output_tokens"`
					OutputTokensDetails struct {
						ReasoningTokens int `json:"reasoning_tokens"`
					} `json:"output_tokens_details"`
				} `json:"usage"`
			} `json:"response"`
			Item *struct {
				Type    string `json:"type"`
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"item"`
			Choices []struct {
				FinishReason string `json:"finish_reason"`
				Delta        struct {
					Content string `json:"content"`
				} `json:"delta"`
				Message struct {
					Content string `json:"content"`
				} `json:"message"`
			} `json:"choices"`
			Usage *struct {
				PromptTokens            int `json:"prompt_tokens"`
				CompletionTokens        int `json:"completion_tokens"`
				InputTokens             int `json:"input_tokens"`
				OutputTokens            int `json:"output_tokens"`
				CompletionTokensDetails struct {
					ReasoningTokens int `json:"reasoning_tokens"`
				} `json:"completion_tokens_details"`
				OutputTokensDetails struct {
					ReasoningTokens int `json:"reasoning_tokens"`
				} `json:"output_tokens_details"`
			} `json:"usage"`
		}

		if err := json.Unmarshal([]byte(rawData), &ev); err != nil {
			return nil
		}
		validEvents++

		evType := strings.TrimSpace(ev.Type)
		if evType == "" {
			evType = curEvent
		}
		if evType != "" {
			lastEventType = evType
		}

		if evType == "error" || hasNonNullRawJSON(ev.Error) {
			detail := formatRawErrorJSON(ev.Error, secrets...)
			if detail == "" {
				detail = truncateCleanError(ev.Message, 260, secrets...)
			}
			if detail == "" {
				detail = extractUpstreamErrorDetail([]byte(rawData), secrets...)
			}
			return fmt.Errorf("upstream stream error: %s", detail)
		}

		if evType == "response.failed" {
			detail := ""
			if ev.Response != nil && hasNonNullRawJSON(ev.Response.Error) {
				detail = formatRawErrorJSON(ev.Response.Error, secrets...)
			}
			if detail == "" {
				detail = extractUpstreamErrorDetail([]byte(rawData), secrets...)
			}
			return fmt.Errorf("upstream response failed: %s", detail)
		}

		// Responses API SSE events
		if strings.HasPrefix(evType, "response.") || ev.Response != nil {
			respSeen = true
			if ev.Response != nil {
				if m := strings.TrimSpace(ev.Response.Model); m != "" {
					respModel = m
				}
				if ev.Response.Usage != nil {
					if ev.Response.Usage.InputTokens > 0 {
						respInTok = ev.Response.Usage.InputTokens
					}
					if ev.Response.Usage.OutputTokens > 0 {
						respOutTok = ev.Response.Usage.OutputTokens
					}
					if ev.Response.Usage.OutputTokensDetails.ReasoningTokens > 0 {
						respReasonTok = ev.Response.Usage.OutputTokensDetails.ReasoningTokens
					}
				}
				if ev.Response.IncompleteDetails != nil && ev.Response.IncompleteDetails.Reason != "" {
					respFinishReason = ev.Response.IncompleteDetails.Reason
				} else if ev.Response.Status != "" {
					respFinishReason = ev.Response.Status
				}
				if evType == "response.completed" || evType == "response.incomplete" {
					text := strings.TrimSpace(ev.Response.OutputText)
					if text == "" {
						var sb strings.Builder
						for _, item := range ev.Response.Output {
							if item.Type != "" && item.Type != "message" {
								continue
							}
							for _, part := range item.Content {
								if part.Type != "" && part.Type != "output_text" && part.Type != "text" {
									continue
								}
								if part.Text != "" {
									sb.WriteString(part.Text)
								}
							}
						}
						text = strings.TrimSpace(sb.String())
					}
					if text != "" {
						respFinalText = text
					}
					streamDone = true
				}
			} else if evType == "response.completed" || evType == "response.incomplete" {
				streamDone = true
			}
			switch evType {
			case "response.output_text.delta":
				if ev.Delta != "" {
					recordFirstToken()
					respDeltaText.WriteString(ev.Delta)
				}
			case "response.output_text.done":
				if ev.Text != "" {
					recordFirstToken()
					respDoneText.WriteString(ev.Text)
				}
			case "response.output_item.done":
				if ev.Item != nil && (ev.Item.Type == "" || ev.Item.Type == "message") {
					for _, part := range ev.Item.Content {
						if part.Type != "" && part.Type != "output_text" && part.Type != "text" {
							continue
						}
						if part.Text != "" {
							recordFirstToken()
							respItemDoneText.WriteString(part.Text)
						}
					}
				}
			}
		}

		// Chat Completions SSE chunks (including final usage-only chunk where choices is empty)
		if len(ev.Choices) > 0 || (ev.Usage != nil && !strings.HasPrefix(evType, "response.") && ev.Response == nil) || (ev.Model != "" && !strings.HasPrefix(evType, "response.") && ev.Response == nil) {
			if len(ev.Choices) > 0 || ev.Usage != nil {
				chatSeen = true
			}
			if m := strings.TrimSpace(ev.Model); m != "" {
				chatModel = m
			}
			if len(ev.Choices) > 0 {
				if ev.Choices[0].Delta.Content != "" {
					recordFirstToken()
					chatDeltaText.WriteString(ev.Choices[0].Delta.Content)
				} else if ev.Choices[0].Message.Content != "" {
					recordFirstToken()
					chatDeltaText.WriteString(ev.Choices[0].Message.Content)
				}
				if ev.Choices[0].FinishReason != "" {
					chatFinishReason = ev.Choices[0].FinishReason
				}
			}
			if ev.Usage != nil {
				if ev.Usage.PromptTokens > 0 {
					chatInTok = ev.Usage.PromptTokens
				} else if ev.Usage.InputTokens > 0 {
					chatInTok = ev.Usage.InputTokens
				}
				if ev.Usage.CompletionTokens > 0 {
					chatOutTok = ev.Usage.CompletionTokens
				} else if ev.Usage.OutputTokens > 0 {
					chatOutTok = ev.Usage.OutputTokens
				}
				if ev.Usage.CompletionTokensDetails.ReasoningTokens > 0 {
					chatReasonTok = ev.Usage.CompletionTokensDetails.ReasoningTokens
				} else if ev.Usage.OutputTokensDetails.ReasoningTokens > 0 {
					chatReasonTok = ev.Usage.OutputTokensDetails.ReasoningTokens
				}
			}
		}

		return nil
	}

	populatePartialMeta := func() {
		if respModel != "" {
			out.ResponseModel = respModel
		} else if chatModel != "" {
			out.ResponseModel = chatModel
		}
		if respInTok > 0 {
			out.InputTokens = respInTok
		} else if chatInTok > 0 {
			out.InputTokens = chatInTok
		}
		if respOutTok > 0 {
			out.OutputTokens = respOutTok
		} else if chatOutTok > 0 {
			out.OutputTokens = chatOutTok
		}
		if respReasonTok > 0 {
			out.ReasoningTokens = respReasonTok
		} else if chatReasonTok > 0 {
			out.ReasoningTokens = chatReasonTok
		}
		if respFinishReason != "" {
			out.FinishReason = respFinishReason
		} else if chatFinishReason != "" {
			out.FinishReason = chatFinishReason
		}
		if respFinalText != "" {
			out.OutputText = respFinalText
		} else if respDeltaText.Len() > 0 {
			out.OutputText = respDeltaText.String()
		} else if respDoneText.Len() > 0 {
			out.OutputText = respDoneText.String()
		} else if respItemDoneText.Len() > 0 {
			out.OutputText = respItemDoneText.String()
		} else if chatDeltaText.Len() > 0 {
			out.OutputText = chatDeltaText.String()
		}
	}

	accumulatedTextChars := func() int {
		n := respDeltaText.Len()
		if len(respFinalText) > n {
			n = len(respFinalText)
		}
		if respDoneText.Len() > n {
			n = respDoneText.Len()
		}
		if respItemDoneText.Len() > n {
			n = respItemDoneText.Len()
		}
		if chatDeltaText.Len() > n {
			n = chatDeltaText.Len()
		}
		return n
	}

	for !streamDone {
		line, err := br.ReadString('\n')
		if len(line) > 0 {
			trimmed := strings.TrimRight(line, "\r\n")
			if trimmed == "" {
				if dispErr := dispatchEvent(); dispErr != nil {
					populatePartialMeta()
					return dispErr
				}
				if streamDone {
					break
				}
			} else if strings.HasPrefix(trimmed, ":") {
				// SSE keepalive comment; ignore
			} else if strings.HasPrefix(trimmed, "event:") {
				// Some non-standard proxies omit blank lines between events; flush pending JSON event before new event header.
				if len(dataLines) > 0 && json.Valid([]byte(strings.TrimSpace(strings.Join(dataLines, "\n")))) {
					if dispErr := dispatchEvent(); dispErr != nil {
						populatePartialMeta()
						return dispErr
					}
					if streamDone {
						break
					}
				}
				eventName = strings.TrimSpace(strings.TrimPrefix(trimmed, "event:"))
			} else if strings.HasPrefix(trimmed, "data:") {
				val := strings.TrimPrefix(trimmed, "data:")
				if strings.HasPrefix(val, " ") {
					val = val[1:]
				}
				valTrimmed := strings.TrimSpace(val)
				if valTrimmed == "[DONE]" {
					if len(dataLines) > 0 {
						if dispErr := dispatchEvent(); dispErr != nil {
							populatePartialMeta()
							return dispErr
						}
					}
					streamDone = true
					break
				}
				// If a non-standard proxy sends consecutive single-line JSON `data:` lines without blank separators,
				// dispatch the already-complete previous JSON event before buffering the next one.
				if len(dataLines) > 0 && json.Valid([]byte(strings.TrimSpace(strings.Join(dataLines, "\n")))) {
					if dispErr := dispatchEvent(); dispErr != nil {
						populatePartialMeta()
						return dispErr
					}
					if streamDone {
						break
					}
				}
				dataLines = append(dataLines, val)
				// Immediately dispatch terminal Responses API events even if proxy omits trailing blank line or keeps connection open.
				if len(dataLines) == 1 && strings.HasPrefix(valTrimmed, "{") && strings.HasSuffix(valTrimmed, "}") &&
					(eventName == "response.completed" || eventName == "response.incomplete" ||
						strings.Contains(valTrimmed, `"response.completed"`) || strings.Contains(valTrimmed, `"response.incomplete"`)) &&
					json.Valid([]byte(valTrimmed)) {
					if dispErr := dispatchEvent(); dispErr != nil {
						populatePartialMeta()
						return dispErr
					}
					if streamDone {
						break
					}
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				if dispErr := dispatchEvent(); dispErr != nil {
					populatePartialMeta()
					return dispErr
				}
				break
			}
			populatePartialMeta()
			timeoutLabel := timeout.Round(time.Second).String()
			if timeout < time.Second {
				timeoutLabel = timeout.Round(time.Millisecond).String()
			}
			if lastEventType != "" {
				return fmt.Errorf("read upstream stream: %w (timeout=%s, events=%d, text_chars=%d, last_event=%s)",
					err, timeoutLabel, validEvents, accumulatedTextChars(), lastEventType)
			}
			return fmt.Errorf("read upstream stream: %w (timeout=%s, events=%d, text_chars=%d)",
				err, timeoutLabel, validEvents, accumulatedTextChars())
		}
	}

	if validEvents == 0 {
		return errors.New("upstream stream returned no valid events")
	}

	// P1-08 / R1-M04: Guard against premature mid-stream EOF (TCP close before terminal completion)
	// across Responses, Chat Completions, and mixed-protocol gateways so partial responses are
	// classified as infra_error with captured diagnostics instead of false degradation.
	respCompleted := streamDone || respFinalText != ""
	chatCompleted := streamDone || chatFinishReason != ""
	if apiMode == "responses" {
		if respSeen && !respCompleted {
			populatePartialMeta()
			return fmt.Errorf("upstream stream ended prematurely before completion (events=%d, text_chars=%d, last_event=%s)",
				validEvents, accumulatedTextChars(), lastEventType)
		}
		if !respSeen && chatSeen && !chatCompleted {
			populatePartialMeta()
			return fmt.Errorf("upstream chat stream ended prematurely before finish_reason or [DONE] (events=%d, text_chars=%d)",
				validEvents, accumulatedTextChars())
		}
	} else {
		if chatSeen && !chatCompleted {
			populatePartialMeta()
			return fmt.Errorf("upstream chat stream ended prematurely before finish_reason or [DONE] (events=%d, text_chars=%d)",
				validEvents, accumulatedTextChars())
		}
		if !chatSeen && respSeen && !respCompleted {
			populatePartialMeta()
			return fmt.Errorf("upstream stream ended prematurely before completion (events=%d, text_chars=%d, last_event=%s)",
				validEvents, accumulatedTextChars(), lastEventType)
		}
	}

	applyResponses := func() bool {
		if !respSeen {
			return false
		}
		text := respFinalText
		if text == "" {
			text = strings.TrimSpace(respDeltaText.String())
		}
		if text == "" {
			text = strings.TrimSpace(respDoneText.String())
		}
		if text == "" {
			text = strings.TrimSpace(respItemDoneText.String())
		}
		out.ResponseModel = respModel
		out.OutputText = text
		out.FinishReason = respFinishReason
		out.InputTokens = respInTok
		out.OutputTokens = respOutTok
		out.ReasoningTokens = respReasonTok
		return true
	}

	applyChat := func() bool {
		if !chatSeen {
			return false
		}
		out.ResponseModel = chatModel
		out.OutputText = strings.TrimSpace(chatDeltaText.String())
		out.FinishReason = chatFinishReason
		out.InputTokens = chatInTok
		out.OutputTokens = chatOutTok
		out.ReasoningTokens = chatReasonTok
		return true
	}

	if apiMode == "responses" {
		if !applyResponses() && !applyChat() {
			return errors.New("upstream stream did not contain recognizable responses or chat events")
		}
	} else {
		if !applyChat() && !applyResponses() {
			return errors.New("upstream stream did not contain recognizable chat or responses events")
		}
	}
	return nil
}

func hasNonNullRawJSON(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s != "" && s != "null"
}

func formatRawErrorJSON(raw json.RawMessage, secrets ...string) string {
	if !hasNonNullRawJSON(raw) {
		return ""
	}
	var obj sseErrorPayload
	if err := json.Unmarshal(raw, &obj); err == nil {
		if formatted := obj.format(); formatted != "" {
			return truncateCleanError(formatted, 260, secrets...)
		}
	}
	var str string
	if err := json.Unmarshal(raw, &str); err == nil && strings.TrimSpace(str) != "" {
		return truncateCleanError(str, 260, secrets...)
	}
	return truncateCleanError(string(raw), 260, secrets...)
}

func extractJSONErrorOnly(raw []byte, secrets ...string) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed[0] != '{' {
		return ""
	}
	var jsonErr struct {
		Error   any    `json:"error"`
		Message string `json:"message"`
		Detail  string `json:"detail"`
	}
	if err := json.Unmarshal([]byte(trimmed), &jsonErr); err != nil {
		return ""
	}
	if errObj, ok := jsonErr.Error.(map[string]any); ok {
		p := &sseErrorPayload{}
		if v, ok := errObj["message"].(string); ok {
			p.Message = v
		}
		if v, ok := errObj["type"].(string); ok {
			p.Type = v
		}
		p.Code = errObj["code"]
		if formatted := p.format(); formatted != "" {
			return truncateCleanError(formatted, 260, secrets...)
		}
	} else if errStr, ok := jsonErr.Error.(string); ok && strings.TrimSpace(errStr) != "" {
		return truncateCleanError(errStr, 260, secrets...)
	}
	if strings.TrimSpace(jsonErr.Message) != "" {
		return truncateCleanError(jsonErr.Message, 260, secrets...)
	}
	if strings.TrimSpace(jsonErr.Detail) != "" {
		return truncateCleanError(jsonErr.Detail, 260, secrets...)
	}
	return ""
}

func extractUpstreamErrorDetail(raw []byte, secrets ...string) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return ""
	}
	if jsonDetail := extractJSONErrorOnly(raw, secrets...); jsonDetail != "" {
		return jsonDetail
	}

	// HTML error page (e.g., Nginx 504 / Cloudflare 403)
	lower := strings.ToLower(trimmed)
	if strings.Contains(lower, "<html") || strings.Contains(lower, "<!doctype") {
		if m := reHTMLTitle.FindStringSubmatch(trimmed); len(m) > 1 {
			if title := truncateCleanError(m[1], 160, secrets...); title != "" {
				return title
			}
		}
		stripped := reHTMLTags.ReplaceAllString(trimmed, " ")
		return truncateCleanError(stripped, 200, secrets...)
	}

	return truncateCleanError(trimmed, 240, secrets...)
}

// truncateCleanError scrubs known credentials BEFORE normalizing whitespace and truncating to maxRunes
// so secrets spanning the truncation boundary can never leave partial plaintext fragments (R4-H01).
func truncateCleanError(s string, maxRunes int, secrets ...string) string {
	scrubbed := ScrubSecrets(s, secrets...)
	fields := strings.Fields(scrubbed)
	clean := strings.Join(fields, " ")
	runes := []rune(clean)
	if len(runes) > maxRunes {
		return string(runes[:maxRunes]) + "..."
	}
	return clean
}

func parseResponsesAPI(raw []byte, out *OpenAIResponse, secrets ...string) error {
	var body struct {
		Model             string          `json:"model"`
		Status            string          `json:"status"`
		OutputText        string          `json:"output_text"`
		Error             json.RawMessage `json:"error"`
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

	text := strings.TrimSpace(body.OutputText)
	if text == "" {
		var sb strings.Builder
		for _, item := range body.Output {
			if item.Type != "" && item.Type != "message" {
				continue
			}
			for _, part := range item.Content {
				if part.Type != "" && part.Type != "output_text" && part.Type != "text" {
					continue
				}
				if part.Text != "" {
					sb.WriteString(part.Text)
				}
			}
		}
		text = strings.TrimSpace(sb.String())
	}

	// R2-M3 / R2-M4: Always preserve reported model, usage, and partial output even on status=failed,
	// scrub known secrets BEFORE truncation, and return a non-fallback sentinel error so mixed payloads never pass.
	if strings.EqualFold(strings.TrimSpace(body.Status), "failed") {
		if out != nil {
			out.ResponseModel = body.Model
			out.OutputText = text
			out.InputTokens = body.Usage.InputTokens
			out.OutputTokens = body.Usage.OutputTokens
			out.ReasoningTokens = body.Usage.OutputTokensDetails.ReasoningTokens
			out.FinishReason = body.Status
		}
		detail := ""
		if hasNonNullRawJSON(body.Error) {
			detail = formatRawErrorJSON(body.Error, secrets...)
		}
		if detail == "" {
			detail = "response status=failed"
		}
		return fmt.Errorf("%w: %s", errUpstreamResponseFailed, detail)
	}

	// Require actual Responses API structure (output_text or output array) so Chat Completions payloads trigger fallback!
	if strings.TrimSpace(body.OutputText) == "" && len(body.Output) == 0 {
		return errors.New("not a responses api payload")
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
			InputTokens             int `json:"input_tokens"`
			CompletionTokens        int `json:"completion_tokens"`
			OutputTokens            int `json:"output_tokens"`
			CompletionTokensDetails struct {
				ReasoningTokens int `json:"reasoning_tokens"`
			} `json:"completion_tokens_details"`
			OutputTokensDetails struct {
				ReasoningTokens int `json:"reasoning_tokens"`
			} `json:"output_tokens_details"`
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
	if body.Usage.PromptTokens > 0 {
		out.InputTokens = body.Usage.PromptTokens
	} else {
		out.InputTokens = body.Usage.InputTokens
	}
	if body.Usage.CompletionTokens > 0 {
		out.OutputTokens = body.Usage.CompletionTokens
	} else {
		out.OutputTokens = body.Usage.OutputTokens
	}
	if body.Usage.CompletionTokensDetails.ReasoningTokens > 0 {
		out.ReasoningTokens = body.Usage.CompletionTokensDetails.ReasoningTokens
	} else {
		out.ReasoningTokens = body.Usage.OutputTokensDetails.ReasoningTokens
	}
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
