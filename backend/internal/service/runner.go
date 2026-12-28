package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"sub2-hub/internal/crypto"
	"sub2-hub/internal/model"
	"sub2-hub/internal/probe"
	"sub2-hub/internal/sub2"
)

var (
	ErrProbeInFlight = errors.New("probe already running for this upstream account")
	ErrProbeSkipped  = errors.New("channel is currently ineligible for probing")
)

var reSecretToken = regexp.MustCompile(`(?i)(bearer\s+[a-z0-9._\-]+|sk-[a-z0-9._\-]{8,})`)

// ProbeRunner executes point-to-point Candy and Panda verification probes against individual upstream channels.
type ProbeRunner struct {
	db         *gorm.DB
	cipher     *crypto.Cipher
	reader     sub2.Reader
	openai     *probe.OpenAIClient
	renderer   probe.SVGRenderer
	judge      probe.VisionJudge
	aggregator *AggregatorService

	sem chan struct{} // shared concurrency cap across BOTH scheduled and manual probes

	mu        sync.Mutex
	promptMu  sync.Mutex
	inFlight  map[string]struct{} // keyed by "sourceID:sub2AccountID" so the same real key is never probed concurrently
	stateLock map[uint]*sync.Mutex
}

func NewProbeRunner(
	db *gorm.DB,
	cipher *crypto.Cipher,
	reader sub2.Reader,
	openai *probe.OpenAIClient,
	renderer probe.SVGRenderer,
	judge probe.VisionJudge,
	maxConcurrency int,
) *ProbeRunner {
	if maxConcurrency < 1 {
		maxConcurrency = 4
	}
	return &ProbeRunner{
		db:        db,
		cipher:    cipher,
		reader:    reader,
		openai:    openai,
		renderer:  renderer,
		judge:     judge,
		sem:       make(chan struct{}, maxConcurrency),
		inFlight:  make(map[string]struct{}),
		stateLock: make(map[uint]*sync.Mutex),
	}
}

func (r *ProbeRunner) SetAggregator(agg *AggregatorService) {
	r.aggregator = agg
}

func (r *ProbeRunner) acquireAccountLock(sourceID uint, sub2AccountID int64) bool {
	key := fmt.Sprintf("%d:%d", sourceID, sub2AccountID)
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.inFlight[key]; exists {
		return false
	}
	r.inFlight[key] = struct{}{}
	return true
}

func (r *ProbeRunner) releaseAccountLock(sourceID uint, sub2AccountID int64) {
	key := fmt.Sprintf("%d:%d", sourceID, sub2AccountID)
	r.mu.Lock()
	delete(r.inFlight, key)
	r.mu.Unlock()
}

func (r *ProbeRunner) getChannelStateMutex(channelID uint) *sync.Mutex {
	r.mu.Lock()
	defer r.mu.Unlock()
	m, ok := r.stateLock[channelID]
	if !ok {
		m = &sync.Mutex{}
		r.stateLock[channelID] = m
	}
	return m
}

// RunChannelProbe executes either "candy" or "panda" verification directly against the channel's upstream base_url.
// Performs full final eligibility validation right before any outbound HTTP call so disabled/paused channels incur ZERO token spend.
func (r *ProbeRunner) RunChannelProbe(ctx context.Context, channelID uint, suite string, manual bool) (*model.ProbeRun, error) {
	return r.RunChannelProbeWithGuard(ctx, channelID, suite, manual, nil)
}

// RunChannelProbeWithGuard executes a probe and, for non-manual runs, invokes an optional preOutboundCheck
// right after acquiring the concurrency semaphore & account lock and right before any paid outbound call.
func (r *ProbeRunner) RunChannelProbeWithGuard(
	ctx context.Context,
	channelID uint,
	suite string,
	manual bool,
	preOutboundCheck func(context.Context) bool,
) (*model.ProbeRun, error) {
	if suite != "candy" && suite != "panda" {
		return nil, fmt.Errorf("unsupported probe suite %q", suite)
	}

	var ch model.ChannelConfig
	if err := r.db.WithContext(ctx).First(&ch, channelID).Error; err != nil {
		return nil, fmt.Errorf("load channel: %w", err)
	}

	// Shared concurrency cap across scheduled + manual runs.
	select {
	case r.sem <- struct{}{}:
		defer func() { <-r.sem }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	// Account-level lock prevents concurrent probing of the same real API key across groups or suites.
	if !r.acquireAccountLock(ch.SourceID, ch.Sub2AccountID) {
		return nil, ErrProbeInFlight
	}
	defer r.releaseAccountLock(ch.SourceID, ch.Sub2AccountID)

	// Re-read fresh config inside lock to avoid TOCTOU races after admin disables channel/source/policy.
	if err := r.db.WithContext(ctx).First(&ch, channelID).Error; err != nil {
		return nil, fmt.Errorf("reload channel: %w", err)
	}
	var policy model.Sub2GroupPolicy
	if err := r.db.WithContext(ctx).
		Where("source_id = ? AND sub2_group_id = ?", ch.SourceID, ch.Sub2GroupID).
		First(&policy).Error; err != nil {
		return nil, fmt.Errorf("load group policy: %w", err)
	}
	var src model.Sub2Source
	if err := r.db.WithContext(ctx).First(&src, ch.SourceID).Error; err != nil {
		return nil, fmt.Errorf("load source: %w", err)
	}

	if !src.Enabled {
		return nil, fmt.Errorf("%w: source %q is disabled", ErrProbeSkipped, src.Name)
	}
	// Channel-level cost/safety guardrails apply to BOTH scheduled and manual probes so disabled/filtered channels incur 0 spend.
	if reason := ChannelSkipReason(policy, ch); reason != "" {
		return nil, fmt.Errorf("%w: %s", ErrProbeSkipped, reason)
	}
	// Manual probes may bypass group auto-schedule pause and automatic panda schedule switch only.
	if !manual {
		if !policy.Enabled {
			return nil, fmt.Errorf("%w: group policy is disabled", ErrProbeSkipped)
		}
		if suite == "panda" && !policy.EnablePandaProbe {
			return nil, fmt.Errorf("%w: panda probe is disabled for this group", ErrProbeSkipped)
		}
	}

	dsn, err := r.cipher.Decrypt(src.ReadonlyPGDSNEnc)
	if err != nil {
		return nil, fmt.Errorf("decrypt source dsn: %w", err)
	}

	cred, err := r.reader.FetchLiveCredential(ctx, dsn, ch.Sub2GroupID, ch.Sub2AccountID)
	if err != nil {
		return nil, fmt.Errorf("fetch live sub2 credential: %w", err)
	}
	if !strings.EqualFold(cred.Platform, "openai") {
		return nil, fmt.Errorf("%w: account platform %q is not openai", ErrProbeSkipped, cred.Platform)
	}
	if !sub2.IsDirectAPIKeyType(cred.AccountType) {
		return nil, fmt.Errorf("%w: account_type %q is not direct apikey", ErrProbeSkipped, cred.AccountType)
	}
	if policy.OnlySchedulable && (!cred.Schedulable || !strings.EqualFold(cred.Status, "active")) {
		return nil, fmt.Errorf("%w: live sub2api account is not active/schedulable", ErrProbeSkipped)
	}
	// Always respect live expiration, 429 cooldown, overload, and temp-unschedulable protection windows.
	if cooldown := cred.CooldownReason(time.Now().UTC()); cooldown != "" {
		return nil, fmt.Errorf("%w: %s", ErrProbeSkipped, cooldown)
	}

	// Re-verify full auto-schedule eligibility (including scheduler guard: window/fixed_times/config fingerprint)
	// immediately before outbound spend, AFTER waiting on semaphore, account lock, and live credential fetch.
	if !manual {
		if !r.isAutoProbeStillEnabled(ctx, src.ID, policy.ID, ch.ID, suite) ||
			(preOutboundCheck != nil && !preOutboundCheck(ctx)) {
			return nil, fmt.Errorf("%w: source, group policy, schedule guard, or channel is no longer eligible before upstream call", ErrProbeSkipped)
		}
	}

	effectiveModel := sub2.ResolveMappedModel(policy.TargetModel, cred.ModelMapping, cred.DefaultMapping)
	runUID := newPublicRunUID()

	var run *model.ProbeRun
	if suite == "candy" {
		run, err = r.runCandyProbe(ctx, runUID, ch, policy, cred, effectiveModel)
	} else {
		run, err = r.runPandaProbe(ctx, runUID, ch, policy, cred, effectiveModel, manual, preOutboundCheck)
	}
	if err != nil {
		return nil, err
	}

	persistCtx, persistCancel := persistContext(ctx)
	defer persistCancel()
	if err := r.updateChannelRollingState(persistCtx, ch.ID, policy.TargetModel); err != nil {
		return run, fmt.Errorf("update channel rolling status: %w", err)
	}
	if r.aggregator != nil {
		r.aggregator.InvalidateCache()
	}
	return run, nil
}

func persistContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
}

func (r *ProbeRunner) runCandyProbe(
	ctx context.Context,
	runUID string,
	ch model.ChannelConfig,
	policy model.Sub2GroupPolicy,
	cred *sub2.LiveCredential,
	effectiveModel string,
) (*model.ProbeRun, error) {
	problem := probe.GenerateCandyProblem()
	resp, callErr := r.openai.Do(ctx, probe.OpenAIRequest{
		BaseURL:         cred.BaseURL,
		APIKey:          cred.APIKey,
		ProxyURL:        cred.ProxyURL,
		APIMode:         policy.APIMode,
		Model:           effectiveModel,
		ReasoningEffort: policy.ReasoningEffort,
		SystemPrompt:    "你是一个精确的逻辑推理引擎。请仔细逐步推演后，严格只输出题目要求的 JSON 对象，不要包含多余说明。",
		UserPrompt:      problem.Prompt,
		MaxOutputTokens: 0,
	})

	run := &model.ProbeRun{
		RunUID:          runUID,
		SourceID:        ch.SourceID,
		Sub2GroupID:     ch.Sub2GroupID,
		ChannelID:       ch.ID,
		Sub2AccountID:   ch.Sub2AccountID,
		ChannelName:     ch.Name,
		GroupName:       policy.GroupName,
		BaseURLDisplay:  ch.BaseURLDisplay,
		Suite:           "candy",
		RequestedModel:  policy.TargetModel,
		EffectiveModel:  effectiveModel,
		APIMode:         policy.APIMode,
		ReasoningEffort: policy.ReasoningEffort,
		RedFlagsJSON:    "[]",
		SnapshotJSON:    "{}",
		CreatedAt:       time.Now().UTC(),
	}

	if callErr != nil {
		scrubbedErr := scrubErrorText(callErr.Error())
		run.Verdict = "infra_error"
		run.ErrorMessage = scrubbedErr
		if resp != nil {
			run.HTTPStatus = resp.HTTPStatus
			run.ResponseModel = resp.ResponseModel
			run.InputTokens = resp.InputTokens
			run.OutputTokens = resp.OutputTokens
			run.ReasoningTokens = resp.ReasoningTokens
			run.TtftMs = resp.HeaderMs
			run.TotalMs = resp.TotalMs
		}
		snap, _ := json.Marshal(map[string]any{
			"candy": map[string]any{
				"seed":          problem.Seed,
				"prompt":        problem.Prompt,
				"expected_json": problem.ExpectedJSON,
				"actual_json":   nil,
				"matched":       false,
				"note":          "上游网络或服务暂时异常（不归类为降智）。",
			},
		})
		run.SnapshotJSON = string(snap)
	} else {
		grade := probe.GradeCandyResponse(
			problem,
			resp,
			effectiveModel,
			policy.ReasoningEffort,
			policy.MinReasoningTokens,
		)
		run.HTTPStatus = resp.HTTPStatus
		run.ResponseModel = resp.ResponseModel
		run.ReasoningTokens = resp.ReasoningTokens
		run.InputTokens = resp.InputTokens
		run.OutputTokens = resp.OutputTokens
		run.TtftMs = resp.HeaderMs
		run.TotalMs = resp.TotalMs
		run.MetaScore = grade.MetaScore
		run.LogicScore = grade.LogicScore
		run.TotalScore = grade.TotalScore
		run.Verdict = grade.Verdict
		run.RedFlagsJSON = MarshalStringSliceJSON(grade.RedFlags)

		snap, _ := json.Marshal(map[string]any{
			"candy": grade,
		})
		run.SnapshotJSON = string(snap)
	}

	persistCtx, persistCancel := persistContext(ctx)
	defer persistCancel()
	if err := r.db.WithContext(persistCtx).Create(run).Error; err != nil {
		return nil, fmt.Errorf("persist candy probe run: %w", err)
	}
	return run, nil
}

func (r *ProbeRunner) isAutoProbeStillEnabled(ctx context.Context, sourceID, policyID, channelID uint, suite string) bool {
	var src model.Sub2Source
	if err := r.db.WithContext(ctx).Select("enabled").First(&src, sourceID).Error; err != nil || !src.Enabled {
		return false
	}
	var p model.Sub2GroupPolicy
	if err := r.db.WithContext(ctx).First(&p, policyID).Error; err != nil || !p.Enabled {
		return false
	}
	if suite == "panda" && !p.EnablePandaProbe {
		return false
	}
	var ch model.ChannelConfig
	if err := r.db.WithContext(ctx).First(&ch, channelID).Error; err != nil {
		return false
	}
	return ChannelSkipReason(p, ch) == ""
}

func (r *ProbeRunner) selectSVGPrompt(ctx context.Context) (probe.PandaPromptSpec, error) {
	r.promptMu.Lock()
	defer r.promptMu.Unlock()

	var enabled []model.SVGPrompt
	if err := r.db.WithContext(ctx).
		Where("enabled = ?", true).
		Order("sort_order ASC, id ASC").
		Find(&enabled).Error; err != nil {
		return probe.PandaPromptSpec{}, fmt.Errorf("load svg prompts: %w", err)
	}
	if len(enabled) == 0 {
		return probe.PandaPromptSpec{}, fmt.Errorf("%w: SVG 提示词库为空或已全部停用，请在「SVG 提示词库」中启用至少一条提示词", ErrProbeSkipped)
	}

	var cfg model.SVGPromptConfig
	if err := r.db.WithContext(ctx).Order("id ASC").First(&cfg).Error; err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return probe.PandaPromptSpec{}, fmt.Errorf("load svg prompt config: %w", err)
		}
		cfg.SelectionMode = "random_all"
	}

	pickRandom := func(list []model.SVGPrompt) model.SVGPrompt {
		if len(list) == 1 {
			return list[0]
		}
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(list))))
		if err != nil {
			return list[0]
		}
		return list[int(n.Int64())]
	}

	var chosen model.SVGPrompt
	switch cfg.SelectionMode {
	case "fixed":
		found := false
		if cfg.FixedPromptID > 0 {
			for _, p := range enabled {
				if p.ID == cfg.FixedPromptID {
					chosen = p
					found = true
					break
				}
			}
		}
		if !found {
			chosen = enabled[0]
		}

	case "random_subset":
		var selectedIDs []uint
		_ = json.Unmarshal([]byte(cfg.SelectedPromptIDsJSON), &selectedIDs)
		selectedSet := make(map[uint]bool, len(selectedIDs))
		for _, id := range selectedIDs {
			selectedSet[id] = true
		}
		subset := make([]model.SVGPrompt, 0, len(selectedIDs))
		for _, p := range enabled {
			if selectedSet[p.ID] {
				subset = append(subset, p)
			}
		}
		if len(subset) > 0 {
			chosen = pickRandom(subset)
		} else {
			chosen = pickRandom(enabled)
		}

	case "sequential":
		idx := cfg.SequentialCursor
		if idx < 0 {
			idx = 0
		}
		chosen = enabled[idx%len(enabled)]
		nextCursor := (idx + 1) % len(enabled)
		if cfg.ID > 0 {
			_ = r.db.WithContext(ctx).Model(&model.SVGPromptConfig{}).
				Where("id = ?", cfg.ID).
				Update("sequential_cursor", nextCursor).Error
		}

	default: // "random_all"
		chosen = pickRandom(enabled)
	}

	return probe.BuildCustomSVGPromptSpec(chosen.ID, chosen.Title, chosen.Content), nil
}

func (r *ProbeRunner) runPandaProbe(
	ctx context.Context,
	runUID string,
	ch model.ChannelConfig,
	policy model.Sub2GroupPolicy,
	cred *sub2.LiveCredential,
	effectiveModel string,
	manual bool,
	preOutboundCheck func(context.Context) bool,
) (*model.ProbeRun, error) {
	spec, err := r.selectSVGPrompt(ctx)
	if err != nil {
		return nil, err
	}
	resp, callErr := r.openai.Do(ctx, probe.OpenAIRequest{
		BaseURL:         cred.BaseURL,
		APIKey:          cred.APIKey,
		ProxyURL:        cred.ProxyURL,
		APIMode:         policy.APIMode,
		Model:           effectiveModel,
		ReasoningEffort: policy.ReasoningEffort,
		SystemPrompt:    "你是一位精通 SVG 矢量插画与动画的前端工程师。严格只输出完整闭合的 <svg viewBox=\"0 0 800 500\" xmlns=\"http://www.w3.org/2000/svg\">...</svg> 代码，不要附带 Markdown 或解释文字，禁止包含 <script> 或外链资源。",
		UserPrompt:      spec.Prompt,
		MaxOutputTokens: 0,
	})

	now := time.Now().UTC()
	run := &model.ProbeRun{
		RunUID:          runUID,
		SourceID:        ch.SourceID,
		Sub2GroupID:     ch.Sub2GroupID,
		ChannelID:       ch.ID,
		Sub2AccountID:   ch.Sub2AccountID,
		ChannelName:     ch.Name,
		GroupName:       policy.GroupName,
		BaseURLDisplay:  ch.BaseURLDisplay,
		Suite:           "panda",
		RequestedModel:  policy.TargetModel,
		EffectiveModel:  effectiveModel,
		APIMode:         policy.APIMode,
		ReasoningEffort: policy.ReasoningEffort,
		RedFlagsJSON:    "[]",
		SnapshotJSON:    "{}",
		CreatedAt:       now,
	}

	if callErr != nil {
		scrubbedErr := scrubErrorText(callErr.Error())
		run.Verdict = "infra_error"
		run.ErrorMessage = scrubbedErr
		var partialRaw, partialFinish string
		if resp != nil {
			run.HTTPStatus = resp.HTTPStatus
			run.ResponseModel = resp.ResponseModel
			run.InputTokens = resp.InputTokens
			run.OutputTokens = resp.OutputTokens
			run.ReasoningTokens = resp.ReasoningTokens
			run.TtftMs = resp.HeaderMs
			run.TotalMs = resp.TotalMs
			partialRaw = capArtifactText(resp.OutputText, 256<<10)
			partialFinish = resp.FinishReason
		}
		snap, _ := json.Marshal(map[string]any{
			"panda": map[string]any{
				"seed":           spec.Seed,
				"scene_title":    spec.SceneTitle,
				"required_props": spec.RequiredProps,
				"note":           "上游请求故障（网络/限流/5xx，不归类为降智）。",
			},
		})
		run.SnapshotJSON = string(snap)
		persistCtx, persistCancel := persistContext(ctx)
		defer persistCancel()
		err = r.db.WithContext(persistCtx).Transaction(func(tx *gorm.DB) error {
			if err := tx.Create(run).Error; err != nil {
				return err
			}
			artifact := &model.ProbeArtifact{
				RunUID:       runUID,
				ChannelID:    ch.ID,
				Suite:        "panda",
				Prompt:       spec.Prompt,
				RawOutput:    partialRaw,
				FinishReason: partialFinish,
				AuditError:   scrubbedErr,
				CreatedAt:    now,
			}
			return tx.Create(artifact).Error
		})
		if err != nil {
			return nil, fmt.Errorf("persist panda infra_error run: %w", err)
		}
		return run, nil
	}

	redFlags := make([]string, 0)
	metaScore := 100.0
	if strings.TrimSpace(resp.ResponseModel) == "" {
		metaScore -= 20
		redFlags = append(redFlags, "model_missing")
	} else if !probe.IsModelFamilyMatch(effectiveModel, resp.ResponseModel) {
		metaScore -= 60
		redFlags = append(redFlags, "model_mismatch")
	}
	requireReasoning := policy.ReasoningEffort != "" && policy.ReasoningEffort != "none"
	if requireReasoning {
		if resp.ReasoningTokens == 0 {
			metaScore -= 50
			redFlags = append(redFlags, "reasoning_tokens_zero")
		} else if policy.MinReasoningTokens > 0 && resp.ReasoningTokens < policy.MinReasoningTokens {
			metaScore -= 25
			redFlags = append(redFlags, "reasoning_tokens_low")
		}
	}
	if metaScore < 0 {
		metaScore = 0
	}

	audit := probe.AuditAndSanitizePandaSVG(resp.OutputText, resp.FinishReason)
	redFlags = append(redFlags, audit.RedFlags...)
	checks := append([]probe.PandaCheckItem{}, audit.Checks...)

	checks = append(checks, probe.PandaCheckItem{
		Label:  "思考链与模型指纹核验",
		Passed: metaScore >= 80,
		Detail: fmt.Sprintf("reasoning_tokens = %d，模型指纹核验%s", resp.ReasoningTokens, passWord(metaScore >= 80)),
	})

	pandaScore := audit.StructuralScore
	passed := audit.Valid && metaScore >= 80
	judgeUsed := false
	judgeModel := ""
	judgeReason := ""

	judgeSettings, judgeConfiguredEnabled, judgeLoadErr := r.loadVisionJudgeSettings(ctx)
	if judgeLoadErr != nil {
		// Vision Judge was enabled in DB, but failed to decrypt/load key: fail transparently as infra_error (never silently pass!).
		redFlags = append(redFlags, "vision_judge_error")
		run.Verdict = "infra_error"
		run.ErrorMessage = scrubErrorText("vision judge config error: " + judgeLoadErr.Error())
		checks = append(checks, probe.PandaCheckItem{
			Label:  "独立视觉裁判配置校验",
			Passed: false,
			Detail: "视觉裁判配置不可用，本次未完成视觉验收",
		})
		passed = false
	} else if audit.Valid && judgeConfiguredEnabled {
		judgeModel = judgeSettings.Model
		pngBytes, renderErr := r.renderer.RenderPNG(ctx, audit.SanitizedSVG)
		if renderErr != nil {
			redFlags = append(redFlags, "panda_render_failed")
			run.Verdict = "infra_error"
			run.ErrorMessage = scrubErrorText("resvg render error: " + renderErr.Error())
			checks = append(checks, probe.PandaCheckItem{
				Label:  "矢量渲染管线（resvg）",
				Passed: false,
				Detail: "SVG 转 PNG 渲染超时或异常，未能送审视觉裁判",
			})
			passed = false
		} else {
			if !manual && (!r.isAutoProbeStillEnabled(ctx, ch.SourceID, policy.ID, ch.ID, "panda") ||
				(preOutboundCheck != nil && !preOutboundCheck(ctx))) {
				// Upstream tokens were ALREADY spent: NEVER return ErrProbeSkipped (which would drop usage/artwork
				// and trigger rotate fallback double-spend!). Persist run & artwork with judge skipped transparently.
				redFlags = append(redFlags, "vision_judge_skipped_paused")
				run.Verdict = "infra_error"
				run.ErrorMessage = "group, schedule guard, or channel paused before vision judge call"
				checks = append(checks, probe.PandaCheckItem{
					Label:  fmt.Sprintf("独立视觉裁判（%s）", judgeSettings.Model),
					Passed: false,
					Detail: "分组或渠道在渲染期间已暂停，已跳过视觉裁判调用以节省费用",
				})
				passed = false
			} else {
				verdict, judgeErr := r.judge.Evaluate(ctx, judgeSettings, spec, pngBytes)
				if judgeErr != nil {
					redFlags = append(redFlags, "vision_judge_error")
					run.Verdict = "infra_error"
					run.ErrorMessage = scrubErrorText("vision judge error: " + judgeErr.Error())
					checks = append(checks, probe.PandaCheckItem{
						Label:  fmt.Sprintf("独立视觉裁判（%s）", judgeSettings.Model),
						Passed: false,
						Detail: "视觉裁判请求异常，本次未完成视觉验收",
					})
					passed = false
				} else {
					judgeUsed = true
					judgeReason = verdict.Reason
					pandaScore = roundFloat1(audit.StructuralScore*0.25 + float64(verdict.VisualScore)*0.75)
					passed = audit.Valid && metaScore >= 80 && verdict.Passed

					checks = append(checks, probe.PandaCheckItem{
						Label:  fmt.Sprintf("独立视觉裁判核验（%s）", judgeSettings.Model),
						Passed: verdict.Passed,
						Detail: fmt.Sprintf(
							"视觉评分 %d 分 · 主角:%s 场景:%s 配饰:%s 道具:%s · %s",
							verdict.VisualScore,
							checkMark(verdict.HasSubject),
							checkMark(verdict.HasScene),
							checkMark(verdict.HasAccessory),
							checkMark(verdict.HasPropItem),
							verdict.Reason,
						),
					})
					if !verdict.Passed {
						redFlags = append(redFlags, "panda_visual_failed")
					}
				}
			}
		}
	}

	totalScore := roundFloat1(pandaScore*0.70 + metaScore*0.30)
	if run.Verdict == "" {
		hasHardRedFlag := sliceContains(redFlags, "model_mismatch") ||
			sliceContains(redFlags, "reasoning_tokens_zero") ||
			sliceContains(redFlags, "panda_svg_missing")
		switch {
		case hasHardRedFlag || (!passed && totalScore < 65):
			run.Verdict = "degraded"
		case !passed || totalScore < 85:
			run.Verdict = "warn"
		default:
			run.Verdict = "pass"
		}
	}
	// Strictly unify artwork pass state with run verdict so gallery & timeline NEVER disagree.
	artworkPassed := run.Verdict == "pass"

	run.HTTPStatus = resp.HTTPStatus
	run.ResponseModel = resp.ResponseModel
	run.ReasoningTokens = resp.ReasoningTokens
	run.InputTokens = resp.InputTokens
	run.OutputTokens = resp.OutputTokens
	run.TtftMs = resp.HeaderMs
	run.TotalMs = resp.TotalMs
	run.MetaScore = metaScore
	run.PandaScore = pandaScore
	run.TotalScore = totalScore
	run.RedFlagsJSON = MarshalStringSliceJSON(redFlags)

	snap, _ := json.Marshal(map[string]any{
		"panda": map[string]any{
			"seed":           spec.Seed,
			"scene_title":    spec.SceneTitle,
			"scene_subtitle": spec.SceneSubtitle,
			"required_props": spec.RequiredProps,
			"elements_count": audit.ElementsCount,
			"judge_used":     judgeUsed,
			"judge_model":    judgeModel,
			"judge_reason":   judgeReason,
			"checks":         checks,
		},
	})
	run.SnapshotJSON = string(snap)
	checksBytes, _ := json.Marshal(checks)

	persistCtx, persistCancel := persistContext(ctx)
	defer persistCancel()
	err = r.db.WithContext(persistCtx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(run).Error; err != nil {
			return err
		}
		// Always persist complete raw graphic probe output & prompt for post-mortem analysis,
		// regardless of whether the SVG passed structural/visual validation.
		artifact := &model.ProbeArtifact{
			RunUID:       runUID,
			ChannelID:    ch.ID,
			Suite:        "panda",
			Prompt:       spec.Prompt,
			RawOutput:    capArtifactText(resp.OutputText, 256<<10),
			FinishReason: resp.FinishReason,
			AuditError:   audit.ParseError,
			CreatedAt:    now,
		}
		if err := tx.Create(artifact).Error; err != nil {
			return err
		}
		// Only persist sanitized SVG into public gallery table when XML audit passed!
		if audit.Valid && audit.SanitizedSVG != "" {
			art := &model.PandaArtwork{
				RunUID:           runUID,
				Sub2GroupID:      ch.Sub2GroupID,
				ChannelID:        ch.ID,
				Model:            policy.TargetModel,
				SceneTitle:       spec.SceneTitle,
				SceneSubtitle:    spec.SceneSubtitle,
				RequiredProps:    spec.RequiredProps,
				PromptSeed:       spec.Seed,
				Passed:           artworkPassed,
				Score:            totalScore,
				SVGElementsCount: audit.ElementsCount,
				ReasoningTokens:  resp.ReasoningTokens,
				OutputTokens:     resp.OutputTokens,
				SanitizedSVG:     audit.SanitizedSVG,
				ChecksJSON:       string(checksBytes),
				JudgeUsed:        judgeUsed,
				JudgeModel:       judgeModel,
				JudgeReason:      judgeReason,
				CreatedAt:        now,
			}
			if err := tx.Create(art).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("persist panda probe & artwork: %w", err)
	}
	return run, nil
}

func (r *ProbeRunner) loadVisionJudgeSettings(ctx context.Context) (probe.VisionJudgeSettings, bool, error) {
	var cfg model.VisionJudgeConfig
	err := r.db.WithContext(ctx).Order("id ASC").First(&cfg).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return probe.VisionJudgeSettings{}, false, nil
	}
	if err != nil {
		return probe.VisionJudgeSettings{}, false, err
	}
	if !cfg.Enabled {
		return probe.VisionJudgeSettings{}, false, nil
	}
	apiKey, decErr := r.cipher.Decrypt(cfg.APIKeyEnc)
	if decErr != nil {
		return probe.VisionJudgeSettings{}, true, fmt.Errorf("decrypt vision judge key: %w", decErr)
	}
	if strings.TrimSpace(apiKey) == "" {
		return probe.VisionJudgeSettings{}, true, errors.New("vision judge enabled but api_key is empty")
	}
	return probe.VisionJudgeSettings{
		Enabled:    true,
		BaseURL:    cfg.BaseURL,
		APIKey:     apiKey,
		Model:      cfg.Model,
		MinScore:   cfg.MinScore,
		TimeoutSec: cfg.TimeoutSec,
	}, true, nil
}

// updateChannelRollingState serializes per-channel rolling state recomputation
// and filters strictly by requested_model so model changes never bleed old scores.
func (r *ProbeRunner) updateChannelRollingState(ctx context.Context, channelID uint, targetModel string) error {
	chMu := r.getChannelStateMutex(channelID)
	chMu.Lock()
	defer chMu.Unlock()

	var recent []model.ProbeRun
	if err := r.db.WithContext(ctx).
		Where("channel_id = ? AND requested_model = ?", channelID, targetModel).
		Order("created_at DESC").
		Limit(12).
		Find(&recent).Error; err != nil {
		return err
	}
	if len(recent) == 0 {
		return nil
	}

	// Count consecutive leading UPSTREAM infra errors (exclude local judge/render errors from marking upstream offline).
	consecutiveUpstreamInfra := 0
	for _, run := range recent {
		if run.Verdict != "infra_error" {
			break
		}
		flags := ParseStringSliceJSON(run.RedFlagsJSON)
		if sliceContains(flags, "vision_judge_error") || sliceContains(flags, "panda_render_failed") || sliceContains(flags, "vision_judge_skipped_paused") {
			continue
		}
		consecutiveUpstreamInfra++
	}

	validRuns := make([]model.ProbeRun, 0, 3)
	var latestValidCandy, latestValidPanda, latestAnyPanda *model.ProbeRun
	for i := range recent {
		run := &recent[i]
		if run.Suite == "panda" && latestAnyPanda == nil {
			latestAnyPanda = run
		}
		if run.Verdict != "infra_error" {
			if run.Suite == "candy" && latestValidCandy == nil {
				latestValidCandy = run
			}
			if run.Suite == "panda" && latestValidPanda == nil {
				latestValidPanda = run
			}
			if len(validRuns) < 3 {
				validRuns = append(validRuns, *run)
			}
		}
	}

	status := "pending"
	avgScore := 0.0
	avgMeta := 0.0
	avgReasoning := 0
	avgTtft := 0
	matchCount := 0

	if consecutiveUpstreamInfra >= 3 {
		status = "offline"
	} else if len(validRuns) > 0 {
		degradedCnt := 0
		for _, vr := range validRuns {
			avgScore += vr.TotalScore
			avgMeta += vr.MetaScore
			avgReasoning += vr.ReasoningTokens
			avgTtft += vr.TtftMs
			if vr.Verdict == "degraded" {
				degradedCnt++
			}
			flags := ParseStringSliceJSON(vr.RedFlagsJSON)
			if !sliceContains(flags, "model_mismatch") && !sliceContains(flags, "model_missing") {
				matchCount++
			}
		}
		n := float64(len(validRuns))
		avgScore = roundFloat1(avgScore / n)
		avgMeta = roundFloat1(avgMeta / n)
		avgReasoning = int(float64(avgReasoning) / n)
		avgTtft = int(float64(avgTtft) / n)

		// Match DESIGN.md debounce rule: >=2 degraded out of last 3 valid runs -> suspected_degraded;
		// single initial degraded run -> degraded (fluctuating) until confirmed.
		switch {
		case degradedCnt >= 2:
			status = "suspected_degraded"
		case avgScore >= 85 && validRuns[0].Verdict == "pass":
			status = "healthy"
		default:
			status = "degraded"
		}
	}

	updates := map[string]any{
		"last_status":          status,
		"last_score":           avgScore,
		"last_meta_score":      avgMeta,
		"avg_reasoning_tokens": avgReasoning,
		"avg_ttft_ms":          avgTtft,
		"red_flags_json":       recent[0].RedFlagsJSON,
		"last_probed_at":       recent[0].CreatedAt,
	}
	if len(validRuns) > 0 {
		updates["model_match_rate"] = roundFloat1(float64(matchCount) / float64(len(validRuns)) * 100)
	}
	if latestValidCandy != nil {
		updates["last_logic_score"] = latestValidCandy.LogicScore
		updates["last_candy_probed_at"] = latestValidCandy.CreatedAt
	}
	if latestValidPanda != nil {
		updates["last_panda_score"] = latestValidPanda.PandaScore
	}
	if latestAnyPanda != nil {
		updates["last_panda_probed_at"] = latestAnyPanda.CreatedAt
	}

	return r.db.WithContext(ctx).Model(&model.ChannelConfig{}).Where("id = ?", channelID).Updates(updates).Error
}

func newPublicRunUID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return "pr_" + hex.EncodeToString(b)
}

func scrubErrorText(raw string) string {
	s := reSecretToken.ReplaceAllString(raw, "[REDACTED]")
	runes := []rune(s)
	if len(runes) > 500 {
		s = string(runes[:500]) + "..."
	}
	return s
}

func capArtifactText(raw string, maxBytes int) string {
	if maxBytes <= 0 || len(raw) <= maxBytes {
		return raw
	}
	// Truncate cleanly on a UTF-8 rune boundary.
	b := []byte(raw[:maxBytes])
	for len(b) > 0 && (b[len(b)-1]&0xC0) == 0x80 {
		b = b[:len(b)-1]
	}
	if len(b) > 0 && b[len(b)-1] >= 0xC0 {
		b = b[:len(b)-1]
	}
	return string(b) + "\n<!-- truncated: exceeded 256 KiB capture cap -->"
}

func passWord(ok bool) string {
	if ok {
		return "通过"
	}
	return "异常"
}

func checkMark(ok bool) string {
	if ok {
		return "✓"
	}
	return "✗"
}

func sliceContains(items []string, target string) bool {
	for _, s := range items {
		if s == target {
			return true
		}
	}
	return false
}

func roundFloat1(v float64) float64 {
	return float64(int(v*10+0.5)) / 10
}
