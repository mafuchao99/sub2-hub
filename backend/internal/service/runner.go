package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/big"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"sub2-hub/internal/crypto"
	"sub2-hub/internal/model"
	"sub2-hub/internal/probe"
	"sub2-hub/internal/sub2"
)

var (
	ErrProbeInFlight = errors.New("probe already running for this upstream account")
	ErrProbeSkipped  = errors.New("channel is currently ineligible for probing")
)

// ProbeExecMeta carries optional scheduling cycle metadata into ProbeRun persistence (P1-16).
type ProbeExecMeta struct {
	CycleID     string
	TriggerType string // "scheduled" | "manual" | "fallback"
	SVGPromptID uint   // optional: pin a specific SVGPrompt ID for manual panda probes
}

// ProbeRunner executes point-to-point Candy and Panda verification probes against individual upstream channels.
type ProbeRunner struct {
	db         *gorm.DB
	cipher     *crypto.Cipher
	reader     sub2.Reader
	openai     *probe.OpenAIClient
	renderer   probe.SVGRenderer
	judge      probe.VisionJudge
	aggregator *AggregatorService

	sem              chan struct{} // shared concurrency cap across BOTH scheduled and manual probes
	credRefreshAfter time.Duration // re-fetch live read-only credential if queued longer than this (R2-H04)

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
		db:               db,
		cipher:           cipher,
		reader:           reader,
		openai:           openai,
		renderer:         renderer,
		judge:            judge,
		sem:              make(chan struct{}, maxConcurrency),
		credRefreshAfter: 5 * time.Second,
		inFlight:         make(map[string]struct{}),
		stateLock:        make(map[uint]*sync.Mutex),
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
	trigger := "scheduled"
	if manual {
		trigger = "manual"
	}
	return r.RunChannelProbeWithMeta(ctx, channelID, suite, manual, nil, ProbeExecMeta{TriggerType: trigger})
}

// RunChannelProbeWithGuard executes a probe and, for non-manual runs, invokes an optional preOutboundCheck
// right after acquiring the account lock & concurrency semaphore and right before any paid outbound call.
func (r *ProbeRunner) RunChannelProbeWithGuard(
	ctx context.Context,
	channelID uint,
	suite string,
	manual bool,
	preOutboundCheck func(context.Context) bool,
) (*model.ProbeRun, error) {
	trigger := "scheduled"
	if manual {
		trigger = "manual"
	}
	return r.RunChannelProbeWithMeta(ctx, channelID, suite, manual, preOutboundCheck, ProbeExecMeta{TriggerType: trigger})
}

// RunChannelProbeWithMeta executes a probe with explicit scheduling cycle metadata and unified pre-spend checks.
func (r *ProbeRunner) RunChannelProbeWithMeta(
	ctx context.Context,
	channelID uint,
	suite string,
	manual bool,
	preOutboundCheck func(context.Context) bool,
	meta ProbeExecMeta,
) (*model.ProbeRun, error) {
	if suite != "candy" && suite != "panda" {
		return nil, fmt.Errorf("unsupported probe suite %q", suite)
	}

	var ch model.ChannelConfig
	if err := r.db.WithContext(ctx).First(&ch, channelID).Error; err != nil {
		return nil, fmt.Errorf("load channel: %w", err)
	}

	// P0-04: Acquire account-level lock BEFORE blocking on the global concurrency semaphore so
	// duplicate manual/scheduled requests for the same real API key immediately fail fast with
	// ErrProbeInFlight instead of queuing behind a busy worker and double-spending back-to-back.
	if !r.acquireAccountLock(ch.SourceID, ch.Sub2AccountID) {
		return nil, ErrProbeInFlight
	}
	defer r.releaseAccountLock(ch.SourceID, ch.Sub2AccountID)

	// Shared concurrency cap across scheduled + manual runs.
	select {
	case r.sem <- struct{}{}:
		defer func() { <-r.sem }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}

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
	credFetchedAt := time.Now().UTC()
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
	if cooldown := cred.CooldownReason(credFetchedAt); cooldown != "" {
		return nil, fmt.Errorf("%w: %s", ErrProbeSkipped, cooldown)
	}

	// P0-03: Unified final pre-spend validation for BOTH manual and scheduled runs right after
	// waiting on semaphore and live credential fetch.
	if err := r.validateBeforeSpend(ctx, src.ID, policy.ID, ch.ID, suite, manual, preOutboundCheck, policy.TargetModel, src.ReadonlyPGDSNEnc); err != nil {
		return nil, err
	}

	effectiveModel := sub2.ResolveMappedModel(policy.TargetModel, cred.ModelMapping, cred.DefaultMapping)
	runUID := newPublicRunUID()
	secrets := []string{cred.APIKey, cred.ProxyURL, dsn}

	// R1-B01 / R2-H04: Post-wait authorization callback invoked by OpenAIClient AFTER acquiring proxy/host
	// concurrency slots and global start-gap pacer, immediately before issuing the outbound HTTP call.
	// Re-verifies local config/guards, cached credential expiration/cooldown, and refreshes live read-only
	// sub2api account state when the wait exceeded credRefreshAfter.
	postWaitAuth := func(checkCtx context.Context) error {
		if err := r.validateBeforeSpend(checkCtx, src.ID, policy.ID, ch.ID, suite, manual, preOutboundCheck, policy.TargetModel, src.ReadonlyPGDSNEnc); err != nil {
			return err
		}
		now := time.Now().UTC()
		if cooldown := cred.CooldownReason(now); cooldown != "" {
			return fmt.Errorf("%w: %s", ErrProbeSkipped, cooldown)
		}
		if r.credRefreshAfter > 0 && now.Sub(credFetchedAt) >= r.credRefreshAfter {
			freshCred, refreshErr := r.reader.FetchLiveCredential(checkCtx, dsn, ch.Sub2GroupID, ch.Sub2AccountID)
			if refreshErr != nil {
				return fmt.Errorf("%w: re-verify live sub2 credential failed: %v", ErrProbeSkipped, refreshErr)
			}
			if !strings.EqualFold(freshCred.Platform, "openai") || !sub2.IsDirectAPIKeyType(freshCred.AccountType) {
				return fmt.Errorf("%w: live sub2api account type/platform changed during wait", ErrProbeSkipped)
			}
			if policy.OnlySchedulable && (!freshCred.Schedulable || !strings.EqualFold(freshCred.Status, "active")) {
				return fmt.Errorf("%w: live sub2api account became inactive/unschedulable during wait", ErrProbeSkipped)
			}
			freshMapped := sub2.ResolveMappedModel(policy.TargetModel, freshCred.ModelMapping, freshCred.DefaultMapping)
			if freshCred.APIKey != cred.APIKey || freshCred.BaseURL != cred.BaseURL || freshCred.ProxyURL != cred.ProxyURL || freshMapped != effectiveModel {
				return fmt.Errorf("%w: live sub2api credential/proxy/model mapping changed during wait", ErrProbeSkipped)
			}
			// R3-H01: Re-run local authorization & final cooldown check AFTER the potentially slow
			// read-only FetchLiveCredential round-trip so pausing/switching/expiring during refresh still incurs 0 spend.
			if err := r.validateBeforeSpend(checkCtx, src.ID, policy.ID, ch.ID, suite, manual, preOutboundCheck, policy.TargetModel, src.ReadonlyPGDSNEnc); err != nil {
				return err
			}
			if cooldown := freshCred.CooldownReason(time.Now().UTC()); cooldown != "" {
				return fmt.Errorf("%w: %s", ErrProbeSkipped, cooldown)
			}
		}
		return nil
	}

	var run *model.ProbeRun
	if suite == "candy" {
		run, err = r.runCandyProbe(ctx, runUID, ch, policy, cred, effectiveModel, meta, secrets, postWaitAuth)
	} else {
		run, err = r.runPandaProbe(ctx, runUID, ch, policy, cred, effectiveModel, manual, preOutboundCheck, meta, secrets, postWaitAuth, src.ReadonlyPGDSNEnc)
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
		r.aggregator.InvalidateMetricsCache()
	}
	return run, nil
}

func (r *ProbeRunner) validateBeforeSpend(
	ctx context.Context,
	sourceID, policyID, channelID uint,
	suite string,
	manual bool,
	preOutboundCheck func(context.Context) bool,
	expectedTargetModel string,
	expectedDSNEnc string,
) error {
	var src model.Sub2Source
	if err := r.db.WithContext(ctx).First(&src, sourceID).Error; err != nil || !src.Enabled {
		return fmt.Errorf("%w: source is no longer enabled before upstream call", ErrProbeSkipped)
	}
	if expectedDSNEnc != "" && src.ReadonlyPGDSNEnc != expectedDSNEnc {
		return fmt.Errorf("%w: source DSN rotated before upstream call", ErrProbeSkipped)
	}
	var p model.Sub2GroupPolicy
	if err := r.db.WithContext(ctx).First(&p, policyID).Error; err != nil {
		return fmt.Errorf("%w: group policy unavailable before upstream call", ErrProbeSkipped)
	}
	if expectedTargetModel != "" && p.TargetModel != expectedTargetModel {
		return fmt.Errorf("%w: target model changed during wait before upstream call", ErrProbeSkipped)
	}
	var ch model.ChannelConfig
	if err := r.db.WithContext(ctx).First(&ch, channelID).Error; err != nil {
		return fmt.Errorf("%w: channel unavailable before upstream call", ErrProbeSkipped)
	}
	if reason := ChannelSkipReason(p, ch); reason != "" {
		return fmt.Errorf("%w: %s", ErrProbeSkipped, reason)
	}
	if !manual {
		if !p.Enabled {
			return fmt.Errorf("%w: group policy paused before upstream call", ErrProbeSkipped)
		}
		if suite == "panda" && !p.EnablePandaProbe {
			return fmt.Errorf("%w: panda probe disabled before upstream call", ErrProbeSkipped)
		}
		if preOutboundCheck != nil && !preOutboundCheck(ctx) {
			return fmt.Errorf("%w: schedule guard rejected probe before upstream call", ErrProbeSkipped)
		}
	}
	return nil
}

func persistContext(ctx context.Context) (context.Context, context.CancelFunc) {
	// R1-H08: 8s per attempt (max 2 attempts + 150ms = ~16.15s) strictly fits inside main.go's 25s unified shutdown budget.
	return context.WithTimeout(context.WithoutCancel(ctx), 8*time.Second)
}

func (r *ProbeRunner) runCandyProbe(
	ctx context.Context,
	runUID string,
	ch model.ChannelConfig,
	policy model.Sub2GroupPolicy,
	cred *sub2.LiveCredential,
	effectiveModel string,
	meta ProbeExecMeta,
	secrets []string,
	postWaitAuth func(context.Context) error,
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
		KnownSecrets:    secrets,
		PreSendCheck:    postWaitAuth,
	})
	// R1-B01: Post-wait pre-send rejection incurred zero upstream spend -> return clean ErrProbeSkipped.
	if callErr != nil && errors.Is(callErr, probe.ErrPreOutboundRejected) {
		return nil, fmt.Errorf("%w: %v", ErrProbeSkipped, callErr)
	}

	run := &model.ProbeRun{
		RunUID:          runUID,
		SourceID:        ch.SourceID,
		Sub2GroupID:     ch.Sub2GroupID,
		ChannelID:       ch.ID,
		Sub2AccountID:   ch.Sub2AccountID,
		ChannelName:     truncateRunes(ch.Name, 160),
		GroupName:       truncateRunes(policy.GroupName, 120),
		BaseURLDisplay:  truncateRunes(ch.BaseURLDisplay, 255),
		Suite:           "candy",
		CycleID:         truncateRunes(meta.CycleID, 64),
		TriggerType:     truncateRunes(meta.TriggerType, 16),
		RequestedModel:  truncateRunes(policy.TargetModel, 120),
		EffectiveModel:  truncateRunes(effectiveModel, 120),
		APIMode:         truncateRunes(policy.APIMode, 32),
		ReasoningEffort: truncateRunes(policy.ReasoningEffort, 20),
		RedFlagsJSON:    "[]",
		SnapshotJSON:    "{}",
		CreatedAt:       time.Now().UTC(),
	}

	if callErr != nil {
		scrubbedErr := scrubErrorText(callErr.Error(), secrets...)
		run.Verdict = "infra_error"
		run.ErrorMessage = scrubbedErr
		// R1-H07: Tag local concurrency/pacing waits distinctly so they never count toward upstream offline detection.
		if errors.Is(callErr, probe.ErrLocalConcurrencyWait) {
			run.RedFlagsJSON = MarshalStringSliceJSON([]string{"local_concurrency_wait"})
		}
		if resp != nil {
			run.HTTPStatus = resp.HTTPStatus
			run.ResponseModel = truncateRunes(probe.ScrubSecrets(resp.ResponseModel, secrets...), 120)
			run.InputTokens = resp.InputTokens
			run.OutputTokens = resp.OutputTokens
			run.ReasoningTokens = resp.ReasoningTokens
			run.TtftMs = resp.HeaderMs
			run.FirstTokenMs = resp.FirstTokenMs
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
		// R1-B02: Scrub any echoed credentials from Candy grade note and unexpected JSON keys before persistence.
		grade.Note = probe.ScrubSecrets(grade.Note, secrets...)
		if len(grade.ActualJSON) > 0 {
			cleanActual := make(map[string]int, len(grade.ActualJSON))
			for k, v := range grade.ActualJSON {
				cleanActual[probe.ScrubSecrets(k, secrets...)] = v
			}
			grade.ActualJSON = cleanActual
		}
		run.HTTPStatus = resp.HTTPStatus
		run.ResponseModel = truncateRunes(probe.ScrubSecrets(resp.ResponseModel, secrets...), 120)
		run.ReasoningTokens = resp.ReasoningTokens
		run.InputTokens = resp.InputTokens
		run.OutputTokens = resp.OutputTokens
		run.TtftMs = resp.HeaderMs
		run.FirstTokenMs = resp.FirstTokenMs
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

	if err := r.persistWithRetry(ctx, run.RunUID, ch.ID, "candy", run.InputTokens+run.OutputTokens, func(pCtx context.Context) error {
		return r.db.WithContext(pCtx).Create(run).Error
	}); err != nil {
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

func (r *ProbeRunner) selectSVGPrompt(ctx context.Context, explicitPromptID uint) (probe.PandaPromptSpec, error) {
	r.promptMu.Lock()
	defer r.promptMu.Unlock()

	if explicitPromptID > 0 {
		var chosen model.SVGPrompt
		if err := r.db.WithContext(ctx).First(&chosen, explicitPromptID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return probe.PandaPromptSpec{}, fmt.Errorf("%w: 指定的 SVG 提示词 #%d 不存在", ErrProbeSkipped, explicitPromptID)
			}
			return probe.PandaPromptSpec{}, fmt.Errorf("load explicit svg prompt: %w", err)
		}
		if !chosen.Enabled {
			return probe.PandaPromptSpec{}, fmt.Errorf("%w: 指定的 SVG 提示词 #%d 已停用", ErrProbeSkipped, explicitPromptID)
		}
		return probe.BuildCustomSVGPromptSpec(chosen.ID, chosen.Title, chosen.Content), nil
	}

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
	meta ProbeExecMeta,
	secrets []string,
	postWaitAuth func(context.Context) error,
	origDSNEnc string,
) (*model.ProbeRun, error) {
	spec, err := r.selectSVGPrompt(ctx, meta.SVGPromptID)
	if err != nil {
		return nil, err
	}
	// P0-03: Re-verify eligibility AFTER prompt selection (which acquires promptMu & hits DB)
	// immediately before initiating the paid outbound SVG generation request.
	if err := r.validateBeforeSpend(ctx, ch.SourceID, policy.ID, ch.ID, "panda", manual, preOutboundCheck, policy.TargetModel, origDSNEnc); err != nil {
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
		KnownSecrets:    secrets,
		PreSendCheck:    postWaitAuth,
	})
	// R1-B01: Post-wait pre-send rejection incurred zero upstream spend -> return clean ErrProbeSkipped.
	if callErr != nil && errors.Is(callErr, probe.ErrPreOutboundRejected) {
		return nil, fmt.Errorf("%w: %v", ErrProbeSkipped, callErr)
	}

	now := time.Now().UTC()
	run := &model.ProbeRun{
		RunUID:          runUID,
		SourceID:        ch.SourceID,
		Sub2GroupID:     ch.Sub2GroupID,
		ChannelID:       ch.ID,
		Sub2AccountID:   ch.Sub2AccountID,
		ChannelName:     truncateRunes(ch.Name, 160),
		GroupName:       truncateRunes(policy.GroupName, 120),
		BaseURLDisplay:  truncateRunes(ch.BaseURLDisplay, 255),
		Suite:           "panda",
		CycleID:         truncateRunes(meta.CycleID, 64),
		TriggerType:     truncateRunes(meta.TriggerType, 16),
		RequestedModel:  truncateRunes(policy.TargetModel, 120),
		EffectiveModel:  truncateRunes(effectiveModel, 120),
		APIMode:         truncateRunes(policy.APIMode, 32),
		ReasoningEffort: truncateRunes(policy.ReasoningEffort, 20),
		RedFlagsJSON:    "[]",
		SnapshotJSON:    "{}",
		CreatedAt:       now,
	}

	if callErr != nil {
		scrubbedErr := scrubErrorText(callErr.Error(), secrets...)
		run.Verdict = "infra_error"
		run.ErrorMessage = scrubbedErr
		if errors.Is(callErr, probe.ErrLocalConcurrencyWait) {
			run.RedFlagsJSON = MarshalStringSliceJSON([]string{"local_concurrency_wait"})
		}
		var partialRaw, partialFinish string
		if resp != nil {
			run.HTTPStatus = resp.HTTPStatus
			run.ResponseModel = truncateRunes(probe.ScrubSecrets(resp.ResponseModel, secrets...), 120)
			run.InputTokens = resp.InputTokens
			run.OutputTokens = resp.OutputTokens
			run.ReasoningTokens = resp.ReasoningTokens
			run.TtftMs = resp.HeaderMs
			run.FirstTokenMs = resp.FirstTokenMs
			run.TotalMs = resp.TotalMs
			partialRaw = capArtifactText(probe.ScrubSecrets(resp.OutputText, secrets...), 256<<10)
			partialFinish = truncateRunes(probe.ScrubSecrets(resp.FinishReason, secrets...), 64)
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
		err = r.persistWithRetry(ctx, run.RunUID, ch.ID, "panda", run.InputTokens+run.OutputTokens, func(pCtx context.Context) error {
			return r.db.WithContext(pCtx).Transaction(func(tx *gorm.DB) error {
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
		})
		if err != nil {
			return nil, fmt.Errorf("persist panda infra_error run: %w", err)
		}
		return run, nil
	}

	metaScore, redFlags := probe.EvaluateMetaScore(
		effectiveModel,
		resp.ResponseModel,
		policy.ReasoningEffort,
		resp.ReasoningTokens,
		policy.MinReasoningTokens,
	)

	audit := probe.AuditAndSanitizePandaSVG(resp.OutputText, resp.FinishReason)
	// R1-B02: Scrub check details and block any SVG echoing live credentials/secrets from entering public PandaArtwork!
	for i := range audit.Checks {
		audit.Checks[i].Detail = probe.ScrubSecrets(audit.Checks[i].Detail, secrets...)
	}
	svgContainsSecret := probe.ContainsKnownSecret(audit.SanitizedSVG, secrets...)
	if svgContainsSecret {
		audit.Valid = false
		audit.SanitizedSVG = ""
		audit.RedFlags = append(audit.RedFlags, "svg_secret_echo_blocked")
		audit.Checks = append(audit.Checks, probe.PandaCheckItem{
			Label:  "敏感凭证回显安全校验",
			Passed: false,
			Detail: "检测到模型输出疑似回显敏感凭据，已阻断进入公开作品库",
		})
	}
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
		run.ErrorMessage = scrubErrorText("vision judge config error: "+judgeLoadErr.Error(), secrets...)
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
			run.ErrorMessage = scrubErrorText("resvg render error: "+renderErr.Error(), secrets...)
			checks = append(checks, probe.PandaCheckItem{
				Label:  "矢量渲染管线（resvg）",
				Passed: false,
				Detail: "SVG 转 PNG 渲染超时或异常，未能送审视觉裁判",
			})
			passed = false
		} else {
			// P0-03 / R1-B01: Re-check BOTH channel/policy eligibility AND live vision judge config right after render,
			// AND attach a post-wait PreSendCheck callback to re-verify AFTER judge semaphore/start-gap/429 cooldown!
			// Never return ErrProbeSkipped because upstream spend already occurred.
			freshJudge, freshJudgeEnabled, freshJudgeErr := r.loadVisionJudgeSettings(ctx)
			preJudgeErr := r.validateBeforeSpend(ctx, ch.SourceID, policy.ID, ch.ID, "panda", manual, preOutboundCheck, policy.TargetModel, origDSNEnc)
			if preJudgeErr != nil {
				redFlags = append(redFlags, "vision_judge_skipped_paused")
				run.Verdict = "infra_error"
				run.ErrorMessage = "group, schedule guard, or channel paused before vision judge call"
				checks = append(checks, probe.PandaCheckItem{
					Label:  fmt.Sprintf("独立视觉裁判（%s）", judgeSettings.Model),
					Passed: false,
					Detail: "分组或渠道在渲染期间已暂停，已跳过视觉裁判调用以节省费用",
				})
				passed = false
			} else if freshJudgeErr != nil {
				redFlags = append(redFlags, "vision_judge_error")
				run.Verdict = "infra_error"
				run.ErrorMessage = scrubErrorText("vision judge config error: "+freshJudgeErr.Error(), secrets...)
				checks = append(checks, probe.PandaCheckItem{
					Label:  "独立视觉裁判配置校验",
					Passed: false,
					Detail: "视觉裁判配置在渲染期间变更且不可用，已跳过调用",
				})
				passed = false
			} else if !freshJudgeEnabled {
				// Vision judge was disabled by admin during resvg render -> skip judge cleanly.
				judgeModel = ""
			} else {
				origJudge := freshJudge
				judgeSettings = origJudge
				judgeSettings.PreSendCheck = func(checkCtx context.Context) (*probe.VisionJudgeSettings, error) {
					if err := r.validateBeforeSpend(checkCtx, ch.SourceID, policy.ID, ch.ID, "panda", manual, preOutboundCheck, policy.TargetModel, origDSNEnc); err != nil {
						return nil, err
					}
					latestCfg, latestEnabled, latestErr := r.loadVisionJudgeSettings(checkCtx)
					if latestErr != nil {
						return nil, latestErr
					}
					if !latestEnabled {
						return nil, errors.New("vision judge disabled while waiting for judge slot")
					}
					// R2-B01: Reject if judge provider, API key, or model rotated while queued so the runner's
					// secret scrubbing set and recorded judgeModel can NEVER diverge from the actual HTTP call.
					if latestCfg.BaseURL != origJudge.BaseURL || latestCfg.APIKey != origJudge.APIKey || latestCfg.Model != origJudge.Model {
						return nil, errors.New("vision judge configuration rotated during queue wait")
					}
					return &origJudge, nil
				}
				judgeModel = origJudge.Model
				judgeSecrets := append(append([]string(nil), secrets...), origJudge.APIKey)
				verdict, judgeErr := r.judge.Evaluate(ctx, judgeSettings, spec, pngBytes)
				if judgeErr != nil {
					if errors.Is(judgeErr, probe.ErrPreOutboundRejected) {
						redFlags = append(redFlags, "vision_judge_skipped_paused")
						run.Verdict = "infra_error"
						run.ErrorMessage = "group, schedule guard, channel, or vision judge changed during judge queue wait"
						checks = append(checks, probe.PandaCheckItem{
							Label:  fmt.Sprintf("独立视觉裁判（%s）", judgeSettings.Model),
							Passed: false,
							Detail: "排队等待期间策略或裁判状态已变更，已跳过视觉裁判调用以节省费用",
						})
					} else {
						redFlags = append(redFlags, "vision_judge_error")
						run.Verdict = "infra_error"
						run.ErrorMessage = scrubErrorText("vision judge error: "+judgeErr.Error(), judgeSecrets...)
						checks = append(checks, probe.PandaCheckItem{
							Label:  fmt.Sprintf("独立视觉裁判（%s）", judgeSettings.Model),
							Passed: false,
							Detail: "视觉裁判请求异常，本次未完成视觉验收",
						})
					}
					passed = false
				} else {
					judgeUsed = true
					judgeReason = probe.ScrubSecrets(verdict.Reason, judgeSecrets...)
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
							judgeReason,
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
	run.ResponseModel = truncateRunes(probe.ScrubSecrets(resp.ResponseModel, secrets...), 120)
	run.ReasoningTokens = resp.ReasoningTokens
	run.InputTokens = resp.InputTokens
	run.OutputTokens = resp.OutputTokens
	run.TtftMs = resp.HeaderMs
	run.FirstTokenMs = resp.FirstTokenMs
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

	scrubbedRaw := capArtifactText(probe.ScrubSecrets(resp.OutputText, secrets...), 256<<10)
	scrubbedAuditErr := scrubErrorText(audit.ParseError, secrets...)
	safeFinish := truncateRunes(probe.ScrubSecrets(resp.FinishReason, secrets...), 64)

	err = r.persistWithRetry(ctx, run.RunUID, ch.ID, "panda", run.InputTokens+run.OutputTokens, func(pCtx context.Context) error {
		return r.db.WithContext(pCtx).Transaction(func(tx *gorm.DB) error {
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
				RawOutput:    scrubbedRaw,
				FinishReason: safeFinish,
				AuditError:   scrubbedAuditErr,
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
					Model:            truncateRunes(policy.TargetModel, 120),
					SceneTitle:       spec.SceneTitle,
					SceneSubtitle:    spec.SceneSubtitle,
					RequiredProps:    spec.RequiredProps,
					PromptSeed:       truncateRunes(spec.Seed, 64),
					Passed:           artworkPassed,
					Score:            totalScore,
					SVGElementsCount: audit.ElementsCount,
					ReasoningTokens:  resp.ReasoningTokens,
					OutputTokens:     resp.OutputTokens,
					SanitizedSVG:     audit.SanitizedSVG,
					ChecksJSON:       string(checksBytes),
					JudgeUsed:        judgeUsed,
					JudgeModel:       truncateRunes(judgeModel, 120),
					JudgeReason:      judgeReason,
					CreatedAt:        now,
				}
				if err := tx.Create(art).Error; err != nil {
					return err
				}
			}
			return nil
		})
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
// and verifies live policy.TargetModel inside the commit transaction with conditional WHERE
// so in-flight runs from a previous model can NEVER race past an admin model switch (P0-05, R1-H05).
// RecomputeChannelRollingState refreshes (or resets to pending if no runs remain) a channel's rolling status
// for its policy's current target model, e.g. after admin deletes historical probe runs.
func (r *ProbeRunner) RecomputeChannelRollingState(ctx context.Context, channelID uint) error {
	var ch model.ChannelConfig
	if err := r.db.WithContext(ctx).Select("id", "source_id", "sub2_group_id").First(&ch, channelID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		return err
	}
	var livePolicy model.Sub2GroupPolicy
	if err := r.db.WithContext(ctx).
		Select("target_model").
		Where("source_id = ? AND sub2_group_id = ?", ch.SourceID, ch.Sub2GroupID).
		First(&livePolicy).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		return err
	}
	return r.updateChannelRollingStateInternal(ctx, channelID, livePolicy.TargetModel, true)
}

func (r *ProbeRunner) updateChannelRollingState(ctx context.Context, channelID uint, targetModel string) error {
	return r.updateChannelRollingStateInternal(ctx, channelID, targetModel, false)
}

func (r *ProbeRunner) updateChannelRollingStateInternal(ctx context.Context, channelID uint, targetModel string, resetOnEmpty bool) error {
	chMu := r.getChannelStateMutex(channelID)
	chMu.Lock()
	defer chMu.Unlock()

	var ch model.ChannelConfig
	if err := r.db.WithContext(ctx).Select("id", "source_id", "sub2_group_id").First(&ch, channelID).Error; err != nil {
		return err
	}
	var livePolicy model.Sub2GroupPolicy
	if err := r.db.WithContext(ctx).
		Select("target_model").
		Where("source_id = ? AND sub2_group_id = ?", ch.SourceID, ch.Sub2GroupID).
		First(&livePolicy).Error; err != nil {
		// R1-H05: Fail closed if policy cannot be loaded; never write unverified rolling state.
		return fmt.Errorf("load live group policy for rolling state: %w", err)
	}
	if strings.TrimSpace(livePolicy.TargetModel) != "" && livePolicy.TargetModel != targetModel {
		return nil
	}

	var recent []model.ProbeRun
	if err := r.db.WithContext(ctx).
		Where("channel_id = ? AND requested_model = ?", channelID, targetModel).
		Order("created_at DESC").
		Limit(12).
		Find(&recent).Error; err != nil {
		return err
	}
	if len(recent) == 0 {
		if !resetOnEmpty {
			return nil
		}
		resetUpdates := map[string]any{
			"last_status":          "pending",
			"last_score":           0.0,
			"last_meta_score":      0.0,
			"last_logic_score":     0.0,
			"last_panda_score":     0.0,
			"avg_reasoning_tokens": 0,
			"avg_ttft_ms":          0,
			"model_match_rate":     0.0,
			"red_flags_json":       "[]",
			"last_probed_at":       nil,
			"last_candy_probed_at": nil,
			"last_panda_probed_at": nil,
		}
		return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			var p model.Sub2GroupPolicy
			policyQuery := tx.Select("target_model").
				Where("source_id = ? AND sub2_group_id = ?", ch.SourceID, ch.Sub2GroupID)
			if tx.Dialector != nil && tx.Dialector.Name() == "postgres" {
				policyQuery = policyQuery.Clauses(clause.Locking{Strength: "SHARE"})
			}
			if err := policyQuery.First(&p).Error; err != nil {
				return err
			}
			if strings.TrimSpace(p.TargetModel) != "" && p.TargetModel != targetModel {
				return nil
			}
			return tx.Model(&model.ChannelConfig{}).
				Where("id = ?", channelID).
				Updates(resetUpdates).Error
		})
	}

	// Count consecutive leading UPSTREAM infra errors (exclude local judge/render/concurrency-wait errors).
	consecutiveUpstreamInfra := 0
	for _, run := range recent {
		if run.Verdict != "infra_error" {
			break
		}
		flags := ParseStringSliceJSON(run.RedFlagsJSON)
		if sliceContains(flags, "vision_judge_error") ||
			sliceContains(flags, "panda_render_failed") ||
			sliceContains(flags, "vision_judge_skipped_paused") ||
			sliceContains(flags, "local_concurrency_wait") {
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
		"last_probed_model":    truncateRunes(targetModel, 120),
		"last_probed_at":       recent[0].CreatedAt,
	}
	if len(validRuns) > 0 {
		updates["model_match_rate"] = roundFloat1(float64(matchCount) / float64(len(validRuns)) * 100)
	} else if resetOnEmpty {
		updates["model_match_rate"] = 0.0
	}
	if latestValidCandy != nil {
		updates["last_logic_score"] = latestValidCandy.LogicScore
		updates["last_candy_probed_at"] = latestValidCandy.CreatedAt
	} else if resetOnEmpty {
		updates["last_logic_score"] = 0.0
		updates["last_candy_probed_at"] = nil
	}
	if latestValidPanda != nil {
		updates["last_panda_score"] = latestValidPanda.PandaScore
	} else if resetOnEmpty {
		updates["last_panda_score"] = 0.0
	}
	if latestAnyPanda != nil {
		updates["last_panda_probed_at"] = latestAnyPanda.CreatedAt
	} else if resetOnEmpty {
		updates["last_panda_probed_at"] = nil
	}

	// R1-H05 / R2-H02: Perform authoritative policy TargetModel check + channel UPDATE inside a single
	// transaction (with FOR SHARE row lock on PostgreSQL; SQLite serializes via MaxOpenConns=1).
	// Checking policy.TargetModel as the authoritative source prevents stale model A probes from clobbering
	// a switch to model B, while ensuring valid model B probes ALWAYS succeed even on legacy channels.
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var p model.Sub2GroupPolicy
		policyQuery := tx.Select("target_model").
			Where("source_id = ? AND sub2_group_id = ?", ch.SourceID, ch.Sub2GroupID)
		if tx.Dialector != nil && tx.Dialector.Name() == "postgres" {
			policyQuery = policyQuery.Clauses(clause.Locking{Strength: "SHARE"})
		}
		if err := policyQuery.First(&p).Error; err != nil {
			return err
		}
		if strings.TrimSpace(p.TargetModel) != "" && p.TargetModel != targetModel {
			return nil
		}
		res := tx.Model(&model.ChannelConfig{}).
			Where("id = ?", channelID).
			Updates(updates)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return fmt.Errorf("channel %d not found when updating rolling state", channelID)
		}
		return nil
	})
}

func newPublicRunUID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return "pr_" + hex.EncodeToString(b)
}

func (r *ProbeRunner) persistWithRetry(ctx context.Context, runUID string, channelID uint, suite string, totalTokens int, fn func(context.Context) error) error {
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 {
			time.Sleep(150 * time.Millisecond)
		}
		pCtx, pCancel := persistContext(ctx)
		err := fn(pCtx)
		pCancel()
		if err == nil {
			return nil
		}
		lastErr = err
	}
	log.Printf("[CRITICAL][BILLING_PERSIST_FAILED] run_uid=%s channel=%d suite=%s tokens=%d err=%v",
		runUID, channelID, suite, totalTokens, scrubErrorText(lastErr.Error()))
	return lastErr
}

func scrubErrorText(raw string, knownSecrets ...string) string {
	s := probe.ScrubSecrets(raw, knownSecrets...)
	runes := []rune(s)
	if len(runes) > 500 {
		s = string(runes[:500]) + "..."
	}
	return s
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes])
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
