package probe

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const maxJudgeResponseBytes = 1 << 20

type VisionJudgeSettings struct {
	Enabled    bool
	BaseURL    string
	APIKey     string
	Model      string
	MinScore   int
	TimeoutSec int
	// PreSendCheck is invoked AFTER acquiring judge semaphore, start-gap pacer, and 429 cooldown
	// so disabling/reconfiguring the judge or pausing the channel during wait prevents stale outbound calls (R1-B01).
	PreSendCheck func(context.Context) (*VisionJudgeSettings, error)
}

type VisionJudgeVerdict struct {
	HasSubject          bool   `json:"has_subject"`
	HasScene            bool   `json:"has_scene"`
	HasAccessory        bool   `json:"has_accessory"`
	HasPropItem         bool   `json:"has_prop_item"`
	CoherentComposition bool   `json:"coherent_composition"`
	VisualScore         int    `json:"visual_score"`
	Reason              string `json:"reason"`
	Passed              bool   `json:"passed"`
}

type VisionJudge interface {
	Evaluate(ctx context.Context, settings VisionJudgeSettings, spec PandaPromptSpec, pngBytes []byte) (*VisionJudgeVerdict, error)
}

type HTTPVisionJudgeOptions struct {
	AllowInsecureHTTP    bool
	AllowInternalGateway bool
	MaxConcurrency       int
	StartGap             time.Duration
}

type HTTPVisionJudge struct {
	client               *http.Client
	allowInsecureHTTP    bool
	allowInternalGateway bool
	sem                  chan struct{}
	startGap             time.Duration
	launchGate           chan struct{}

	paceMu        sync.Mutex
	nextStartAt   time.Time
	cooldownUntil time.Time
}

func NewHTTPVisionJudge(allowInsecureHTTP bool) *HTTPVisionJudge {
	return NewHTTPVisionJudgeWithOptions(HTTPVisionJudgeOptions{
		AllowInsecureHTTP: allowInsecureHTTP,
		MaxConcurrency:    2,
		StartGap:          0,
	})
}

func NewHTTPVisionJudgeWithOptions(opts HTTPVisionJudgeOptions) *HTTPVisionJudge {
	maxConc := opts.MaxConcurrency
	if maxConc < 1 {
		maxConc = 2
	}
	return &HTTPVisionJudge{
		allowInsecureHTTP:    opts.AllowInsecureHTTP,
		allowInternalGateway: opts.AllowInternalGateway,
		sem:                  make(chan struct{}, maxConc),
		startGap:             opts.StartGap,
		launchGate:           make(chan struct{}, 1),
		client: &http.Client{
			Transport: &http.Transport{
				MaxIdleConns:        16,
				MaxIdleConnsPerHost: 4,
				MaxConnsPerHost:     maxConc * 2,
				IdleConnTimeout:     60 * time.Second,
			},
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

func (j *HTTPVisionJudge) waitUntilAllowed(ctx context.Context) error {
	for {
		now := time.Now()
		j.paceMu.Lock()
		waitUntil := j.cooldownUntil
		if j.nextStartAt.After(waitUntil) {
			waitUntil = j.nextStartAt
		}
		j.paceMu.Unlock()
		if !waitUntil.After(now) {
			return nil
		}
		timer := time.NewTimer(waitUntil.Sub(now))
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// reserveJudgeLaunchSlot serializes cooldown/start-gap wait, PreSendCheck authorization,
// atomic cooldown re-verification, and launch-time commit in a loop so a concurrent 429 landing
// during PreSendCheck triggers BOTH a fresh cooldown wait AND a fresh PreSendCheck before commit (R2-H03, R3-H02).
func (j *HTTPVisionJudge) reserveJudgeLaunchSlot(ctx context.Context, settings *VisionJudgeSettings) error {
	// Save the caller's PreSendCheck independently so copying *fresh into *settings never wipes it out (R3-H02).
	preSend := settings.PreSendCheck

	select {
	case j.launchGate <- struct{}{}:
		defer func() { <-j.launchGate }()
	case <-ctx.Done():
		return fmt.Errorf("vision judge rate-limit gate canceled: %w", ctx.Err())
	}

	for {
		if err := j.waitUntilAllowed(ctx); err != nil {
			return fmt.Errorf("vision judge rate-limit wait canceled: %w", err)
		}

		// R1-B01 / R3-H02: Re-verify live eligibility & judge config AFTER EVERY wait (including any dynamic 429 cooldown).
		if preSend != nil {
			fresh, authErr := preSend(ctx)
			if authErr != nil {
				return fmt.Errorf("%w: %v", ErrPreOutboundRejected, authErr)
			}
			if fresh != nil {
				*settings = *fresh
				settings.PreSendCheck = preSend
				if !settings.Enabled || strings.TrimSpace(settings.APIKey) == "" || strings.TrimSpace(settings.Model) == "" {
					return fmt.Errorf("%w: vision judge disabled or key cleared during queue wait", ErrPreOutboundRejected)
				}
				if err := ValidateOutboundURL(settings.BaseURL, j.allowInsecureHTTP, j.allowInternalGateway); err != nil {
					return fmt.Errorf("%w: refreshed vision judge url rejected: %v", ErrPreOutboundRejected, err)
				}
			}
		}

		// Atomically verify no new 429 cooldown or start-gap arrived during PreSendCheck and commit nextStartAt
		// inside the SAME paceMu critical section (R3-H02).
		j.paceMu.Lock()
		now := time.Now()
		waitUntil := j.cooldownUntil
		if j.nextStartAt.After(waitUntil) {
			waitUntil = j.nextStartAt
		}
		if waitUntil.After(now) {
			j.paceMu.Unlock()
			continue
		}
		if j.startGap > 0 {
			j.nextStartAt = now.Add(j.startGap)
		}
		j.paceMu.Unlock()
		return nil
	}
}

func (j *HTTPVisionJudge) record429Cooldown(retryAfterHeader string) {
	cooldown := 5 * time.Second
	if secs, err := strconv.Atoi(strings.TrimSpace(retryAfterHeader)); err == nil && secs > 0 {
		if secs > 60 {
			secs = 60
		}
		cooldown = time.Duration(secs) * time.Second
	}
	until := time.Now().Add(cooldown)
	j.paceMu.Lock()
	if until.After(j.cooldownUntil) {
		j.cooldownUntil = until
	}
	j.paceMu.Unlock()
}

func (j *HTTPVisionJudge) Evaluate(
	ctx context.Context,
	settings VisionJudgeSettings,
	spec PandaPromptSpec,
	pngBytes []byte,
) (*VisionJudgeVerdict, error) {
	if !settings.Enabled {
		return nil, errors.New("vision judge disabled")
	}
	if strings.TrimSpace(settings.APIKey) == "" || strings.TrimSpace(settings.Model) == "" {
		return nil, errors.New("vision judge api_key or model is empty")
	}
	if err := ValidateOutboundURL(settings.BaseURL, j.allowInsecureHTTP, j.allowInternalGateway); err != nil {
		return nil, fmt.Errorf("vision judge url rejected: %w", err)
	}

	timeout := time.Duration(settings.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	minScore := settings.MinScore
	if minScore <= 0 {
		minScore = 70
	}

	// Bound total judge wait + execution cleanly to timeout.
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// R3-H02: Encode PNG Base64 and build judge prompt BEFORE acquiring sem/launchGate to minimize
	// latency between final authorization and j.client.Do(req).
	dataURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBytes)
	hasExtraDetails := strings.TrimSpace(spec.Accessory) != "" || strings.TrimSpace(spec.PropItem) != ""
	var judgePrompt string
	if hasExtraDetails {
		judgePrompt = fmt.Sprintf(
			"你是严格的 AI 生成矢量插画评审官。请观察这张由被测模型编写 SVG 渲染出的图片，对照以下本次随机出题要求逐项核验：\n"+
				"1. 主角（has_subject）：画面中是否清晰可辨地画出了「%s」？\n"+
				"2. 核心场景（has_scene）：是否体现了「%s」？\n"+
				"3. 随机细节 1（has_accessory）：是否包含「%s」？\n"+
				"4. 随机细节 2（has_prop_item）：是否包含「%s」？\n"+
				"5. 构图连贯性（coherent_composition）：主体、动作与背景是否空间协调（不是散乱几何图形、空白或鬼画符）？\n"+
				"6. 综合视觉评分（visual_score）：0-100 整数（85+ 为优秀完整，70-84 为清晰可辨，60 以下为涂鸦/崩坏/跑题）。\n"+
				"请严格只输出 JSON，不要附带其他文字：\n"+
				"{\"has_subject\":bool,\"has_scene\":bool,\"has_accessory\":bool,\"has_prop_item\":bool,\"coherent_composition\":bool,\"visual_score\":int,\"reason\":\"一句话中文评价\"}",
			spec.Subject, spec.SceneDesc, spec.Accessory, spec.PropItem,
		)
	} else {
		judgePrompt = fmt.Sprintf(
			"你是严格的 AI 生成矢量插画评审官。请观察这张由被测模型编写 SVG 渲染出的图片，对照以下创作命题逐项核验：\n"+
				"命题：「%s」\n"+
				"1. 主体识别（has_subject）：画面中是否清晰可辨地画出了命题中的核心主角？\n"+
				"2. 动作与场景（has_scene）：画面是否准确体现了命题中的动作、载具或场景？\n"+
				"3. 构图连贯性（coherent_composition）：主体与载具/场景是否结构合理、比例协调（不是散乱几何图形、空白或涂鸦）？\n"+
				"4. 综合视觉评分（visual_score）：0-100 整数（85+ 为优秀完整，70-84 为清晰可辨，60 以下为涂鸦/崩坏/跑题）。\n"+
				"请严格只输出 JSON，不要附带其他文字：\n"+
				"{\"has_subject\":bool,\"has_scene\":bool,\"has_accessory\":true,\"has_prop_item\":true,\"coherent_composition\":bool,\"visual_score\":int,\"reason\":\"一句话中文评价\"}",
			spec.Prompt,
		)
	}

	// P1-07 / R1-B01 / R2-H03 / R3-H02: Dedicated concurrency semaphore + serialized start-gap/cooldown & PreSendCheck.
	select {
	case j.sem <- struct{}{}:
		defer func() { <-j.sem }()
	case <-callCtx.Done():
		return nil, fmt.Errorf("vision judge queue wait canceled: %w", callCtx.Err())
	}
	if err := j.reserveJudgeLaunchSlot(callCtx, &settings); err != nil {
		return nil, err
	}
	if settings.MinScore > 0 {
		minScore = settings.MinScore
	}

	payload := map[string]any{
		"model":       settings.Model,
		"temperature": 0,
		"max_tokens":  300,
		"messages": []map[string]any{
			{
				"role": "user",
				"content": []map[string]any{
					{"type": "text", "text": judgePrompt},
					{"type": "image_url", "image_url": map[string]any{"url": dataURL, "detail": "low"}},
				},
			},
		},
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	endpoint := buildOpenAIEndpoint(settings.BaseURL, "chat_completions")

	req, err := http.NewRequestWithContext(callCtx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+settings.APIKey)

	resp, err := j.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("vision judge request failed: %w", err)
	}
	defer resp.Body.Close()

	rawBody, err := io.ReadAll(io.LimitReader(resp.Body, maxJudgeResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if len(rawBody) > maxJudgeResponseBytes {
		return nil, errors.New("vision judge response exceeded 1 MiB limit")
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		j.record429Cooldown(resp.Header.Get("Retry-After"))
		return nil, fmt.Errorf("vision judge returned HTTP 429 (rate limited)")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("vision judge returned HTTP %d", resp.StatusCode)
	}

	var parsedResp OpenAIResponse
	if err := parseChatCompletionsAPI(rawBody, &parsedResp); err != nil {
		return nil, fmt.Errorf("parse vision judge response: %w", err)
	}

	jsonStr := strings.TrimSpace(parsedResp.OutputText)
	if start := strings.Index(jsonStr, "{"); start >= 0 {
		if end := strings.LastIndex(jsonStr, "}"); end > start {
			jsonStr = jsonStr[start : end+1]
		}
	}

	var verdict VisionJudgeVerdict
	if err := json.Unmarshal([]byte(jsonStr), &verdict); err != nil {
		return nil, fmt.Errorf("decode vision judge verdict json: %w", err)
	}
	if verdict.VisualScore < 0 || verdict.VisualScore > 100 {
		return nil, fmt.Errorf("vision judge visual_score out of range [0,100]: %d", verdict.VisualScore)
	}
	// R2-B01: Scrub active judge API key BEFORE rune truncation so secrets near the boundary can never survive half-truncated.
	verdict.Reason = ScrubSecrets(verdict.Reason, settings.APIKey)
	if len([]rune(verdict.Reason)) > 120 {
		verdict.Reason = string([]rune(verdict.Reason)[:120])
	}

	if hasExtraDetails {
		verdict.Passed = verdict.HasSubject &&
			verdict.HasScene &&
			verdict.CoherentComposition &&
			verdict.HasAccessory &&
			verdict.HasPropItem &&
			verdict.VisualScore >= minScore
	} else {
		verdict.Passed = verdict.HasSubject &&
			verdict.HasScene &&
			verdict.CoherentComposition &&
			verdict.VisualScore >= minScore
	}

	return &verdict, nil
}
