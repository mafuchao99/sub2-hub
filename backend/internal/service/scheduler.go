package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"sub2-hub/internal/model"
)

type probeScheduleGuard struct {
	PolicyID          uint
	ConfigFingerprint string
	SuiteExpiresAt    map[string]time.Time
}

type probeJob struct {
	ChannelID      uint
	Suites         []string
	Attempt        int
	CandyFallbacks []uint // optional fallback channel IDs in stagger mode if primary is live-skipped (0 upstream spend)
	PandaFallbacks []uint // optional fallback channel IDs in rotate mode if primary is live-skipped (0 upstream spend)
	Guard          *probeScheduleGuard
}

type deferredEntry struct {
	ChannelIDs        map[uint]bool
	ConfigFingerprint string
	ScheduleMode      string
	PandaSampleMode   string
	ExpiresAt         time.Time
}

type Scheduler struct {
	db                 *gorm.DB
	runner             *ProbeRunner
	syncSvc            *SyncService
	location           *time.Location
	workers            int
	retentionDays      int
	retryDelay         time.Duration
	maxInFlightRetries int
	nowFunc            func() time.Time // defaults to time.Now; overrideable in tests for deterministic clock checks
	onInFlightRetry    func(channelID uint, suite string, attempt int) // optional test hook

	jobs             chan probeJob
	qMu              sync.Mutex
	queued           map[string]struct{}
	candyAttemptedAt map[uint]time.Time
	pandaAttemptedAt map[uint]time.Time
	deferredCycle    map[string]*deferredEntry
	lastScheduledMem map[string]time.Time // in-memory dedup guard if schedule timestamp DB write fails
	wg               sync.WaitGroup
}

func NewScheduler(
	db *gorm.DB,
	runner *ProbeRunner,
	syncSvc *SyncService,
	location *time.Location,
	workers int,
	retentionDays int,
) *Scheduler {
	if location == nil {
		location = time.UTC
	}
	if workers < 1 {
		workers = 4
	}
	if retentionDays < 1 {
		retentionDays = 30
	}
	return &Scheduler{
		db:                 db,
		runner:             runner,
		syncSvc:            syncSvc,
		location:           location,
		workers:            workers,
		retentionDays:      retentionDays,
		retryDelay:         20 * time.Second,
		maxInFlightRetries: 24, // 480s total retry budget covers worst-case 360s streaming probe + resvg + vision judge
		nowFunc:            time.Now,
		jobs:               make(chan probeJob, 256),
		queued:             make(map[string]struct{}),
		candyAttemptedAt:   make(map[uint]time.Time),
		pandaAttemptedAt:   make(map[uint]time.Time),
		deferredCycle:      make(map[string]*deferredEntry),
		lastScheduledMem:   make(map[string]time.Time),
	}
}

func (s *Scheduler) Start(ctx context.Context) {
	for i := 0; i < s.workers; i++ {
		s.wg.Add(1)
		go s.workerLoop(ctx, i+1)
	}

	s.wg.Add(1)
	go s.tickLoop(ctx)

	s.wg.Add(1)
	go s.maintenanceLoop(ctx)
}

func (s *Scheduler) Wait() {
	s.wg.Wait()
}

func (s *Scheduler) workerLoop(ctx context.Context, workerID int) {
	defer s.wg.Done()
	for {
		select {
		case <-ctx.Done():
			return
		case job := <-s.jobs:
			s.runJobSafely(ctx, workerID, job)
		}
	}
}

func (s *Scheduler) runJobSafely(ctx context.Context, workerID int, job probeJob) {
	pending := append([]string(nil), job.Suites...)
	defer func() {
		if len(pending) > 0 {
			s.releaseQueuedSuites(job.ChannelID, pending)
		}
	}()
	defer func() {
		if rec := recover(); rec != nil {
			log.Printf("[scheduler worker-%d] recovered panic channel=%d suites=%v: %v", workerID, job.ChannelID, job.Suites, rec)
		}
	}()

	for i, suite := range job.Suites {
		if ctx.Err() != nil {
			return
		}
		if !s.isJobStillAuthorized(ctx, job.Guard, suite) {
			s.releaseQueuedSuites(job.ChannelID, []string{suite})
			pending = job.Suites[i+1:]
			continue
		}
		// Reset retry attempt counter per suite so candy retries never shrink panda's retry budget.
		suiteAttempt := 0
		if i == 0 {
			suiteAttempt = job.Attempt
		}

		if suite == "candy" {
			s.markCandyAttempted(job.ChannelID, s.now().UTC())
		} else if suite == "panda" {
			s.markPandaAttempted(job.ChannelID, s.now().UTC())
		}

		guardCheck := func(checkCtx context.Context) bool {
			return s.isJobStillAuthorized(checkCtx, job.Guard, suite)
		}
		run, err := s.runner.RunChannelProbeWithGuard(ctx, job.ChannelID, suite, false, guardCheck)
		if err != nil {
			if errors.Is(err, ErrProbeInFlight) {
				if suiteAttempt < s.maxInFlightRetries && ctx.Err() == nil && s.isJobStillAuthorized(ctx, job.Guard, suite) {
					remaining := append([]string(nil), job.Suites[i:]...)
					pending = nil // ownership transferred to retry goroutine
					s.scheduleRetry(ctx, job.ChannelID, remaining, suiteAttempt+1, job.CandyFallbacks, job.PandaFallbacks, job.Guard)
					return
				}
				log.Printf("[scheduler worker-%d] probe channel=%d suite=%s dropped after %d in-flight retries",
					workerID, job.ChannelID, suite, suiteAttempt)
			} else if errors.Is(err, ErrProbeSkipped) && suite == "candy" && len(job.CandyFallbacks) > 0 && ctx.Err() == nil {
				// Primary staggered candy channel was live-skipped (0 upstream spend, e.g. cooldown); try next oldest eligible channel.
				if s.isJobStillAuthorized(ctx, job.Guard, "candy") {
					s.tryCandyFallbacks(ctx, workerID, job.CandyFallbacks, job.Guard)
				}
			} else if errors.Is(err, ErrProbeSkipped) && suite == "panda" && len(job.PandaFallbacks) > 0 && ctx.Err() == nil {
				// Primary channel was live-skipped (0 upstream spend, e.g. cooldown); only fallback if policy schedule is still valid.
				if s.isJobStillAuthorized(ctx, job.Guard, "panda") {
					s.tryPandaFallbacks(ctx, workerID, job.PandaFallbacks, job.Guard)
				}
			} else if !errors.Is(err, ErrProbeSkipped) && ctx.Err() == nil {
				log.Printf("[scheduler worker-%d] probe channel=%d suite=%s error: %v", workerID, job.ChannelID, suite, err)
			}
		} else {
			if run.ErrorMessage != "" || run.Verdict == "infra_error" {
				log.Printf("[scheduler worker-%d] probe done channel=%d suite=%s model=%s effective=%s verdict=%s http=%d ttft_ms=%d total_ms=%d score=%.1f reasoning=%d err=%q",
					workerID, job.ChannelID, suite, run.RequestedModel, run.EffectiveModel, run.Verdict, run.HTTPStatus, run.TtftMs, run.TotalMs, run.TotalScore, run.ReasoningTokens, run.ErrorMessage)
			} else {
				log.Printf("[scheduler worker-%d] probe done channel=%d suite=%s model=%s verdict=%s http=%d ttft_ms=%d total_ms=%d score=%.1f reasoning=%d",
					workerID, job.ChannelID, suite, run.RequestedModel, run.Verdict, run.HTTPStatus, run.TtftMs, run.TotalMs, run.TotalScore, run.ReasoningTokens)
			}
		}

		s.releaseQueuedSuites(job.ChannelID, []string{suite})
		pending = job.Suites[i+1:]
	}
}

func (s *Scheduler) now() time.Time {
	if s.nowFunc != nil {
		return s.nowFunc()
	}
	return time.Now()
}

// isJobStillAuthorized verifies that a queued, retrying, or fallback scheduled job still matches
// the live policy's enabled state, config fingerprint, active time window/fixed slot, and per-suite expiration.
func (s *Scheduler) isJobStillAuthorized(ctx context.Context, guard *probeScheduleGuard, suite string) bool {
	if guard == nil {
		return true
	}
	suiteExp := guard.SuiteExpiresAt[suite]
	// Fast-fail before hitting DB if already expired.
	if !suiteExp.IsZero() && s.now().UTC().After(suiteExp) {
		return false
	}
	var policy model.Sub2GroupPolicy
	if err := s.db.WithContext(ctx).First(&policy, guard.PolicyID).Error; err != nil || !policy.Enabled || strings.EqualFold(policy.Sub2Status, "removed") {
		return false
	}
	var src model.Sub2Source
	if err := s.db.WithContext(ctx).Select("enabled").First(&src, policy.SourceID).Error; err != nil || !src.Enabled {
		return false
	}
	if policyConfigFingerprint(policy) != guard.ConfigFingerprint {
		return false
	}
	if suite == "panda" && !policy.EnablePandaProbe {
		return false
	}
	// Re-read clock AFTER DB queries so latency during DB lookup can never slip past expiration or schedule window.
	nowUTC := s.now().UTC()
	if !suiteExp.IsZero() && nowUTC.After(suiteExp) {
		return false
	}
	nowLocal := nowUTC.In(s.location)
	switch policy.ScheduleMode {
	case "interval":
		return true
	case "window":
		return isWithinTimeWindow(nowLocal, policy.WindowStart, policy.WindowEnd)
	case "fixed_times":
		_, ok := matchingFixedTimeSlot(nowLocal, ParseStringSliceJSON(policy.FixedTimesJSON))
		return ok
	default:
		return false
	}
}

func (s *Scheduler) tryCandyFallbacks(ctx context.Context, workerID int, fallbacks []uint, guard *probeScheduleGuard) {
	for idx, fbID := range fallbacks {
		if ctx.Err() != nil || !s.isJobStillAuthorized(ctx, guard, "candy") {
			return
		}
		key := fmt.Sprintf("%d:candy", fbID)
		s.qMu.Lock()
		if _, exists := s.queued[key]; exists {
			s.qMu.Unlock()
			continue
		}
		s.queued[key] = struct{}{}
		s.qMu.Unlock()

		stop := s.runOneCandyFallback(ctx, workerID, fbID, fallbacks[idx+1:], guard)
		if stop {
			return
		}
	}
}

func (s *Scheduler) runOneCandyFallback(ctx context.Context, workerID int, fbID uint, remainingFallbacks []uint, guard *probeScheduleGuard) (stop bool) {
	transferred := false
	defer func() {
		if !transferred {
			s.releaseQueuedSuites(fbID, []string{"candy"})
		}
	}()

	if !s.isJobStillAuthorized(ctx, guard, "candy") {
		return true
	}
	s.markCandyAttempted(fbID, s.now().UTC())
	guardCheck := func(checkCtx context.Context) bool {
		return s.isJobStillAuthorized(checkCtx, guard, "candy")
	}
	run, err := s.runner.RunChannelProbeWithGuard(ctx, fbID, "candy", false, guardCheck)
	if err == nil {
		if run.ErrorMessage != "" || run.Verdict == "infra_error" {
			log.Printf("[scheduler worker-%d] probe done (stagger fallback) channel=%d suite=candy model=%s effective=%s verdict=%s http=%d ttft_ms=%d total_ms=%d score=%.1f reasoning=%d err=%q",
				workerID, fbID, run.RequestedModel, run.EffectiveModel, run.Verdict, run.HTTPStatus, run.TtftMs, run.TotalMs, run.TotalScore, run.ReasoningTokens, run.ErrorMessage)
		} else {
			log.Printf("[scheduler worker-%d] probe done (stagger fallback) channel=%d suite=candy model=%s verdict=%s http=%d ttft_ms=%d total_ms=%d score=%.1f reasoning=%d",
				workerID, fbID, run.RequestedModel, run.Verdict, run.HTTPStatus, run.TtftMs, run.TotalMs, run.TotalScore, run.ReasoningTokens)
		}
		return true
	}
	if errors.Is(err, ErrProbeInFlight) && ctx.Err() == nil && s.isJobStillAuthorized(ctx, guard, "candy") {
		transferred = true
		s.scheduleRetry(ctx, fbID, []string{"candy"}, 1, remainingFallbacks, nil, guard)
		return true
	}
	if !errors.Is(err, ErrProbeSkipped) {
		if ctx.Err() == nil {
			log.Printf("[scheduler worker-%d] probe (stagger fallback) channel=%d suite=candy error: %v", workerID, fbID, err)
		}
		return true
	}
	return false
}

func (s *Scheduler) tryPandaFallbacks(ctx context.Context, workerID int, fallbacks []uint, guard *probeScheduleGuard) {
	for idx, fbID := range fallbacks {
		if ctx.Err() != nil || !s.isJobStillAuthorized(ctx, guard, "panda") {
			return
		}
		// Reserve fallback panda key so concurrent ticks won't duplicate it.
		key := fmt.Sprintf("%d:panda", fbID)
		s.qMu.Lock()
		if _, exists := s.queued[key]; exists {
			s.qMu.Unlock()
			continue
		}
		s.queued[key] = struct{}{}
		s.qMu.Unlock()

		stop := s.runOnePandaFallback(ctx, workerID, fbID, fallbacks[idx+1:], guard)
		if stop {
			return
		}
	}
}

// runOnePandaFallback guarantees the reserved fallback key is always released even on panic,
// unless ownership was explicitly handed off to scheduleRetry.
func (s *Scheduler) runOnePandaFallback(ctx context.Context, workerID int, fbID uint, remainingFallbacks []uint, guard *probeScheduleGuard) (stop bool) {
	transferred := false
	defer func() {
		if !transferred {
			s.releaseQueuedSuites(fbID, []string{"panda"})
		}
	}()

	if !s.isJobStillAuthorized(ctx, guard, "panda") {
		return true
	}
	s.markPandaAttempted(fbID, s.now().UTC())
	guardCheck := func(checkCtx context.Context) bool {
		return s.isJobStillAuthorized(checkCtx, guard, "panda")
	}
	run, err := s.runner.RunChannelProbeWithGuard(ctx, fbID, "panda", false, guardCheck)
	if err == nil {
		if run.ErrorMessage != "" || run.Verdict == "infra_error" {
			log.Printf("[scheduler worker-%d] probe done (rotate fallback) channel=%d suite=panda model=%s effective=%s verdict=%s http=%d ttft_ms=%d total_ms=%d score=%.1f reasoning=%d err=%q",
				workerID, fbID, run.RequestedModel, run.EffectiveModel, run.Verdict, run.HTTPStatus, run.TtftMs, run.TotalMs, run.TotalScore, run.ReasoningTokens, run.ErrorMessage)
		} else {
			log.Printf("[scheduler worker-%d] probe done (rotate fallback) channel=%d suite=panda model=%s verdict=%s http=%d ttft_ms=%d total_ms=%d score=%.1f reasoning=%d",
				workerID, fbID, run.RequestedModel, run.Verdict, run.HTTPStatus, run.TtftMs, run.TotalMs, run.TotalScore, run.ReasoningTokens)
		}
		return true
	}
	if errors.Is(err, ErrProbeInFlight) && ctx.Err() == nil && s.isJobStillAuthorized(ctx, guard, "panda") {
		transferred = true
		s.scheduleRetry(ctx, fbID, []string{"panda"}, 1, nil, remainingFallbacks, guard)
		return true
	}
	if errors.Is(err, ErrProbeSkipped) {
		return false
	}
	if ctx.Err() == nil {
		log.Printf("[scheduler worker-%d] probe (rotate fallback) channel=%d suite=panda error: %v", workerID, fbID, err)
	}
	return true
}

func (s *Scheduler) markCandyAttempted(channelID uint, ts time.Time) {
	s.qMu.Lock()
	if prev, ok := s.candyAttemptedAt[channelID]; !ok || ts.After(prev) {
		s.candyAttemptedAt[channelID] = ts
	}
	s.qMu.Unlock()
}

func (s *Scheduler) markPandaAttempted(channelID uint, ts time.Time) {
	s.qMu.Lock()
	if prev, ok := s.pandaAttemptedAt[channelID]; !ok || ts.After(prev) {
		s.pandaAttemptedAt[channelID] = ts
	}
	s.qMu.Unlock()
}

func (s *Scheduler) scheduleRetry(ctx context.Context, channelID uint, suites []string, attempt int, candyFallbacks []uint, pandaFallbacks []uint, guard *probeScheduleGuard) {
	if s.onInFlightRetry != nil && len(suites) > 0 {
		s.onInFlightRetry(channelID, suites[0], attempt)
	}
	delay := s.retryDelay
	if delay <= 0 {
		delay = 20 * time.Second
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		timer := time.NewTimer(delay)
		defer timer.Stop()

		select {
		case <-ctx.Done():
			s.releaseQueuedSuites(channelID, suites)
			return
		case <-timer.C:
		}

		// Wait cleanly for queue capacity or shutdown cancellation instead of dropping retries when jobs is momentarily full.
		select {
		case s.jobs <- probeJob{ChannelID: channelID, Suites: suites, Attempt: attempt, CandyFallbacks: candyFallbacks, PandaFallbacks: pandaFallbacks, Guard: guard}:
		case <-ctx.Done():
			s.releaseQueuedSuites(channelID, suites)
		}
	}()
}

func (s *Scheduler) releaseQueuedSuites(channelID uint, suites []string) {
	s.qMu.Lock()
	for _, suite := range suites {
		delete(s.queued, fmt.Sprintf("%d:%s", channelID, suite))
	}
	s.qMu.Unlock()
}

// tryEnqueueSuites bundles all due suites for a single channel into ONE sequential job
// so candy and panda probes for the same upstream account never collide on the account lock.
func (s *Scheduler) tryEnqueueSuites(channelID uint, suites []string, candyFallbacks []uint, pandaFallbacks []uint, guard *probeScheduleGuard) (candyEnqueued bool, pandaEnqueued bool) {
	candyWanted := sliceContains(suites, "candy")
	pandaWanted := sliceContains(suites, "panda")
	candyEnqueued = candyWanted
	pandaEnqueued = pandaWanted

	s.qMu.Lock()
	toQueue := make([]string, 0, len(suites))
	for _, suite := range suites {
		key := fmt.Sprintf("%d:%s", channelID, suite)
		if _, exists := s.queued[key]; !exists {
			toQueue = append(toQueue, suite)
		}
	}
	if len(toQueue) == 0 {
		s.qMu.Unlock()
		return candyEnqueued, pandaEnqueued
	}

	var candyFBCopy []uint
	if sliceContains(toQueue, "candy") && len(candyFallbacks) > 0 {
		candyFBCopy = append([]uint(nil), candyFallbacks...)
	}
	var pandaFBCopy []uint
	if sliceContains(toQueue, "panda") && len(pandaFallbacks) > 0 {
		pandaFBCopy = append([]uint(nil), pandaFallbacks...)
	}

	select {
	case s.jobs <- probeJob{ChannelID: channelID, Suites: toQueue, Attempt: 0, CandyFallbacks: candyFBCopy, PandaFallbacks: pandaFBCopy, Guard: guard}:
		for _, suite := range toQueue {
			s.queued[fmt.Sprintf("%d:%s", channelID, suite)] = struct{}{}
		}
		s.qMu.Unlock()
		return candyEnqueued, pandaEnqueued
	default:
		s.qMu.Unlock()
		log.Printf("[scheduler] job queue full, deferring channel=%d suites=%v", channelID, toQueue)
		if sliceContains(toQueue, "candy") {
			candyEnqueued = false
		}
		if sliceContains(toQueue, "panda") {
			pandaEnqueued = false
		}
		return candyEnqueued, pandaEnqueued
	}
}

func (s *Scheduler) tickLoop(ctx context.Context) {
	defer s.wg.Done()
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			s.evaluateDueProbes(ctx, now)
		}
	}
}

func (s *Scheduler) maintenanceLoop(ctx context.Context) {
	defer s.wg.Done()
	syncTicker := time.NewTicker(15 * time.Minute)
	pruneTicker := time.NewTicker(6 * time.Hour)
	defer syncTicker.Stop()
	defer pruneTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-syncTicker.C:
			s.syncEnabledSources(ctx)
		case <-pruneTicker.C:
			s.pruneOldRecords(ctx)
		}
	}
}

func (s *Scheduler) evaluateDueProbes(ctx context.Context, nowUTC time.Time) {
	var sources []model.Sub2Source
	if err := s.db.WithContext(ctx).Where("enabled = ?", true).Find(&sources).Error; err != nil {
		log.Printf("[scheduler] list enabled sources failed: %v", err)
		return
	}
	if len(sources) == 0 {
		s.pruneInactiveDeferred(nil)
		return
	}
	enabledSourceIDs := make([]uint, 0, len(sources))
	for _, src := range sources {
		enabledSourceIDs = append(enabledSourceIDs, src.ID)
	}

	var policies []model.Sub2GroupPolicy
	if err := s.db.WithContext(ctx).
		Where("enabled = ? AND COALESCE(sub2_status, 'active') != ? AND source_id IN ?", true, "removed", enabledSourceIDs).
		Find(&policies).Error; err != nil {
		log.Printf("[scheduler] list group policies failed: %v", err)
		return
	}
	activePolicyIDs := make(map[uint]bool, len(policies))
	for _, p := range policies {
		activePolicyIDs[p.ID] = true
	}
	// Clear any deferred cycle leftovers for policies that were paused or disabled!
	s.pruneInactiveDeferred(activePolicyIDs)
	if len(policies) == 0 {
		return
	}

	nowLocal := nowUTC.In(s.location)

	for _, policy := range policies {
		// Merge in-memory schedule timestamps to guard against duplicate billing if a previous DB timestamp write failed.
		effectivePolicy := s.mergeInMemoryScheduleTimestamps(policy)

		var channels []model.ChannelConfig
		if err := s.db.WithContext(ctx).
			Where("source_id = ? AND sub2_group_id = ?", policy.SourceID, policy.Sub2GroupID).
			Find(&channels).Error; err != nil {
			continue
		}

		eligible := make([]model.ChannelConfig, 0, len(channels))
		for _, ch := range channels {
			if ChannelSkipReason(policy, ch) != "" {
				continue
			}
			eligible = append(eligible, ch)
		}
		if len(eligible) == 0 {
			s.clearDeferredCycle(policy.ID, "candy")
			s.clearDeferredCycle(policy.ID, "panda")
			continue
		}

		candyDue := IsCandyDueForPool(effectivePolicy, nowLocal, len(eligible))
		pandaDue := IsPandaDue(effectivePolicy, nowLocal)
		deferredCandy, deferredCandyExp := s.getValidDeferredCycle(effectivePolicy, "candy", nowUTC, nowLocal)
		deferredPanda, deferredPandaExp := s.getValidDeferredCycle(effectivePolicy, "panda", nowUTC, nowLocal)
		if !candyDue && !pandaDue && len(deferredCandy) == 0 && len(deferredPanda) == 0 {
			continue
		}

		candyTargets := make(map[uint]bool)
		var candyFallbacks []uint
		if candyDue {
			candyTargets, candyFallbacks = s.selectCandyChannels(policy, eligible)
		} else if len(deferredCandy) > 0 {
			for _, ch := range eligible {
				if deferredCandy[ch.ID] {
					candyTargets[ch.ID] = true
				}
			}
		}

		pandaTargets := make(map[uint]bool)
		var pandaFallbacks []uint
		if pandaDue {
			pandaTargets, pandaFallbacks = s.selectPandaChannels(policy, eligible)
		} else if len(deferredPanda) > 0 && policy.EnablePandaProbe {
			for _, ch := range eligible {
				if deferredPanda[ch.ID] {
					pandaTargets[ch.ID] = true
				}
			}
		}

		candySuccess := 0
		pandaSuccess := 0
		candyFailed := make(map[uint]bool)
		pandaFailed := make(map[uint]bool)

		suiteExpires := make(map[string]time.Time, 2)
		if candyDue {
			suiteExpires["candy"] = computeScheduleExpiration(policy, "candy", nowUTC, nowLocal)
		} else if len(deferredCandy) > 0 {
			suiteExpires["candy"] = deferredCandyExp
		}
		if pandaDue {
			suiteExpires["panda"] = computeScheduleExpiration(policy, "panda", nowUTC, nowLocal)
		} else if len(deferredPanda) > 0 {
			suiteExpires["panda"] = deferredPandaExp
		}

		jobGuard := &probeScheduleGuard{
			PolicyID:          policy.ID,
			ConfigFingerprint: policyConfigFingerprint(policy),
			SuiteExpiresAt:    suiteExpires,
		}

		for _, ch := range eligible {
			suites := make([]string, 0, 2)
			wantCandy := candyTargets[ch.ID]
			wantPanda := pandaTargets[ch.ID]
			if wantCandy {
				suites = append(suites, "candy")
			}
			if wantPanda {
				suites = append(suites, "panda")
			}
			if len(suites) == 0 {
				continue
			}
			var candyFB []uint
			if wantCandy && len(candyFallbacks) > 0 {
				candyFB = candyFallbacks
			}
			var pandaFB []uint
			if wantPanda && len(pandaFallbacks) > 0 {
				pandaFB = pandaFallbacks
			}
			cOK, pOK := s.tryEnqueueSuites(ch.ID, suites, candyFB, pandaFB, jobGuard)
			if wantCandy {
				if cOK {
					candySuccess++
					s.markCandyAttempted(ch.ID, nowUTC)
				} else {
					candyFailed[ch.ID] = true
				}
			}
			if wantPanda {
				if pOK {
					pandaSuccess++
					s.markPandaAttempted(ch.ID, nowUTC)
				} else {
					pandaFailed[ch.ID] = true
				}
			}
		}

		updates := map[string]any{}
		if candyDue {
			if candySuccess > 0 {
				updates["last_candy_scheduled_at"] = nowUTC
				s.recordInMemoryScheduleTimestamp(policy.ID, "candy", nowUTC)
				s.setDeferredCycle(policy, "candy", candyFailed, nowUTC, nowLocal)
			}
		} else if len(deferredCandy) > 0 {
			s.setDeferredCycle(policy, "candy", candyFailed, nowUTC, nowLocal)
		}

		if pandaDue {
			if pandaSuccess > 0 {
				updates["last_panda_scheduled_at"] = nowUTC
				s.recordInMemoryScheduleTimestamp(policy.ID, "panda", nowUTC)
				s.setDeferredCycle(policy, "panda", pandaFailed, nowUTC, nowLocal)
			}
		} else if len(deferredPanda) > 0 {
			s.setDeferredCycle(policy, "panda", pandaFailed, nowUTC, nowLocal)
		}

		if len(updates) > 0 {
			if err := s.db.WithContext(ctx).Model(&model.Sub2GroupPolicy{}).Where("id = ?", policy.ID).Updates(updates).Error; err != nil {
				log.Printf("[scheduler] update policy=%d schedule timestamps failed (in-memory dedup guard active): %v", policy.ID, err)
			}
		}
	}
}

func (s *Scheduler) mergeInMemoryScheduleTimestamps(policy model.Sub2GroupPolicy) model.Sub2GroupPolicy {
	s.qMu.Lock()
	defer s.qMu.Unlock()
	if ts, ok := s.lastScheduledMem[fmt.Sprintf("%d:candy", policy.ID)]; ok {
		if policy.LastCandyScheduledAt == nil || ts.After(*policy.LastCandyScheduledAt) {
			cp := ts
			policy.LastCandyScheduledAt = &cp
		}
	}
	if ts, ok := s.lastScheduledMem[fmt.Sprintf("%d:panda", policy.ID)]; ok {
		if policy.LastPandaScheduledAt == nil || ts.After(*policy.LastPandaScheduledAt) {
			cp := ts
			policy.LastPandaScheduledAt = &cp
		}
	}
	return policy
}

func (s *Scheduler) recordInMemoryScheduleTimestamp(policyID uint, suite string, ts time.Time) {
	key := fmt.Sprintf("%d:%s", policyID, suite)
	s.qMu.Lock()
	if prev, ok := s.lastScheduledMem[key]; !ok || ts.After(prev) {
		s.lastScheduledMem[key] = ts
	}
	s.qMu.Unlock()
}

func (s *Scheduler) pruneInactiveDeferred(activePolicyIDs map[uint]bool) {
	s.qMu.Lock()
	defer s.qMu.Unlock()
	for key := range s.deferredCycle {
		parts := strings.SplitN(key, ":", 2)
		if len(parts) != 2 {
			delete(s.deferredCycle, key)
			continue
		}
		pid, err := strconv.ParseUint(parts[0], 10, 64)
		if err != nil || !activePolicyIDs[uint(pid)] {
			delete(s.deferredCycle, key)
		}
	}
}

func policyConfigFingerprint(p model.Sub2GroupPolicy) string {
	return fmt.Sprintf("%s|%d|%s|%s|%s|%s|%t|%d|%s|%s|%s|%s|%d|%s|%t|%t|%s",
		p.ScheduleMode,
		p.IntervalMinutes,
		p.WindowStart,
		p.WindowEnd,
		p.FixedTimesJSON,
		NormalizeCandyPacingMode(p.CandyPacingMode),
		p.EnablePandaProbe,
		p.PandaIntervalMinutes,
		NormalizePandaSampleMode(p.PandaSampleMode),
		p.PandaCustomTheme,
		p.TargetModel,
		p.APIMode,
		p.MinReasoningTokens,
		p.ReasoningEffort,
		p.OnlyAPIKey,
		p.OnlySchedulable,
		p.ExcludeKeywordsJSON,
	)
}

func computeScheduleExpiration(policy model.Sub2GroupPolicy, suite string, nowUTC, nowLocal time.Time) time.Time {
	if policy.ScheduleMode == "fixed_times" {
		if slot, ok := matchingFixedTimeSlot(nowLocal, ParseStringSliceJSON(policy.FixedTimesJSON)); ok {
			return slot.Add(3 * time.Minute).UTC()
		}
		return nowUTC // no matching slot -> already expired
	}
	expiresAt := nowUTC.Add(10 * time.Minute)
	mins := policy.IntervalMinutes
	if suite == "panda" {
		mins = policy.PandaIntervalMinutes
	}
	if mins > 0 {
		if d := time.Duration(mins) * time.Minute; d < 10*time.Minute {
			expiresAt = nowUTC.Add(d)
		}
	}
	return expiresAt
}

func (s *Scheduler) getValidDeferredCycle(policy model.Sub2GroupPolicy, suite string, nowUTC, nowLocal time.Time) (map[uint]bool, time.Time) {
	key := fmt.Sprintf("%d:%s", policy.ID, suite)
	s.qMu.Lock()
	defer s.qMu.Unlock()
	entry, ok := s.deferredCycle[key]
	if !ok || entry == nil || len(entry.ChannelIDs) == 0 {
		return nil, time.Time{}
	}

	fixedSlotOK := true
	if policy.ScheduleMode == "fixed_times" {
		_, fixedSlotOK = matchingFixedTimeSlot(nowLocal, ParseStringSliceJSON(policy.FixedTimesJSON))
	}

	// Invalidate deferred leftovers if policy config changed, expired, mode invalid, panda disabled, or outside active window/slot.
	invalid := policyConfigFingerprint(policy) != entry.ConfigFingerprint ||
		policy.ScheduleMode != entry.ScheduleMode ||
		nowUTC.After(entry.ExpiresAt) ||
		(policy.ScheduleMode != "interval" && policy.ScheduleMode != "window" && policy.ScheduleMode != "fixed_times") ||
		(policy.ScheduleMode == "window" && !isWithinTimeWindow(nowLocal, policy.WindowStart, policy.WindowEnd)) ||
		!fixedSlotOK ||
		(suite == "panda" && (!policy.EnablePandaProbe || NormalizePandaSampleMode(policy.PandaSampleMode) != entry.PandaSampleMode))

	if invalid {
		delete(s.deferredCycle, key)
		return nil, time.Time{}
	}

	cp := make(map[uint]bool, len(entry.ChannelIDs))
	for k, v := range entry.ChannelIDs {
		cp[k] = v
	}
	return cp, entry.ExpiresAt
}

func (s *Scheduler) clearDeferredCycle(policyID uint, suite string) {
	key := fmt.Sprintf("%d:%s", policyID, suite)
	s.qMu.Lock()
	delete(s.deferredCycle, key)
	s.qMu.Unlock()
}

func (s *Scheduler) setDeferredCycle(policy model.Sub2GroupPolicy, suite string, ids map[uint]bool, nowUTC, nowLocal time.Time) {
	key := fmt.Sprintf("%d:%s", policy.ID, suite)
	fp := policyConfigFingerprint(policy)
	s.qMu.Lock()
	if len(ids) == 0 {
		delete(s.deferredCycle, key)
		s.qMu.Unlock()
		return
	}
	// Preserve existing expiration if draining an in-progress deferred cycle, else bound tightly to schedule window/slot.
	expiresAt := computeScheduleExpiration(policy, suite, nowUTC, nowLocal)
	if existing, ok := s.deferredCycle[key]; ok && existing != nil && existing.ConfigFingerprint == fp {
		expiresAt = existing.ExpiresAt
	}
	s.deferredCycle[key] = &deferredEntry{
		ChannelIDs:        ids,
		ConfigFingerprint: fp,
		ScheduleMode:      policy.ScheduleMode,
		PandaSampleMode:   NormalizePandaSampleMode(policy.PandaSampleMode),
		ExpiresAt:         expiresAt,
	}
	s.qMu.Unlock()
}

func (s *Scheduler) selectCandyChannels(policy model.Sub2GroupPolicy, eligible []model.ChannelConfig) (map[uint]bool, []uint) {
	targets := make(map[uint]bool, len(eligible))
	if NormalizeCandyPacingMode(policy.CandyPacingMode) == "all" || policy.ScheduleMode == "fixed_times" || len(eligible) <= 1 {
		for _, ch := range eligible {
			targets[ch.ID] = true
		}
		return targets, nil
	}

	s.qMu.Lock()
	attemptedSnap := make(map[uint]time.Time, len(eligible))
	for _, ch := range eligible {
		if ts, ok := s.candyAttemptedAt[ch.ID]; ok {
			attemptedSnap[ch.ID] = ts
		}
	}
	s.qMu.Unlock()

	effectiveTime := func(ch model.ChannelConfig) *time.Time {
		var best *time.Time
		if ch.LastCandyProbedAt != nil {
			t := *ch.LastCandyProbedAt
			best = &t
		}
		if ts, ok := attemptedSnap[ch.ID]; ok {
			if best == nil || ts.After(*best) {
				t := ts
				best = &t
			}
		}
		return best
	}

	sorted := append([]model.ChannelConfig(nil), eligible...)
	sort.Slice(sorted, func(i, j int) bool {
		ti, tj := effectiveTime(sorted[i]), effectiveTime(sorted[j])
		switch {
		case ti == nil && tj != nil:
			return true
		case ti != nil && tj == nil:
			return false
		case ti != nil && tj != nil && !ti.Equal(*tj):
			return ti.Before(*tj)
		default:
			return sorted[i].ID < sorted[j].ID
		}
	})

	targets[sorted[0].ID] = true
	fallbacks := make([]uint, 0, len(sorted)-1)
	for _, ch := range sorted[1:] {
		fallbacks = append(fallbacks, ch.ID)
	}
	return targets, fallbacks
}

func (s *Scheduler) selectPandaChannels(policy model.Sub2GroupPolicy, eligible []model.ChannelConfig) (map[uint]bool, []uint) {
	targets := make(map[uint]bool, len(eligible))
	if NormalizePandaSampleMode(policy.PandaSampleMode) == "all" {
		for _, ch := range eligible {
			targets[ch.ID] = true
		}
		return targets, nil
	}

	s.qMu.Lock()
	attemptedSnap := make(map[uint]time.Time, len(eligible))
	for _, ch := range eligible {
		if ts, ok := s.pandaAttemptedAt[ch.ID]; ok {
			attemptedSnap[ch.ID] = ts
		}
	}
	s.qMu.Unlock()

	effectiveTime := func(ch model.ChannelConfig) *time.Time {
		var best *time.Time
		if ch.LastPandaProbedAt != nil {
			t := *ch.LastPandaProbedAt
			best = &t
		}
		if ts, ok := attemptedSnap[ch.ID]; ok {
			if best == nil || ts.After(*best) {
				t := ts
				best = &t
			}
		}
		return best
	}

	sorted := append([]model.ChannelConfig(nil), eligible...)
	sort.Slice(sorted, func(i, j int) bool {
		ti, tj := effectiveTime(sorted[i]), effectiveTime(sorted[j])
		switch {
		case ti == nil && tj != nil:
			return true
		case ti != nil && tj == nil:
			return false
		case ti != nil && tj != nil && !ti.Equal(*tj):
			return ti.Before(*tj)
		default:
			return sorted[i].ID < sorted[j].ID
		}
	})

	targets[sorted[0].ID] = true
	fallbacks := make([]uint, 0, len(sorted)-1)
	for _, ch := range sorted[1:] {
		fallbacks = append(fallbacks, ch.ID)
	}
	return targets, fallbacks
}

// SyncEnabledSources triggers an immediate read-only metadata sync across all enabled sub2 sources.
func (s *Scheduler) SyncEnabledSources(ctx context.Context) {
	s.syncEnabledSources(ctx)
}

func (s *Scheduler) syncEnabledSources(ctx context.Context) {
	var sources []model.Sub2Source
	if err := s.db.WithContext(ctx).Where("enabled = ?", true).Find(&sources).Error; err != nil {
		return
	}
	for _, src := range sources {
		if _, err := s.syncSvc.SyncSource(ctx, src.ID); err != nil && ctx.Err() == nil {
			log.Printf("[scheduler] auto-sync source=%s failed: %v", src.Name, err)
		}
	}
}

func (s *Scheduler) pruneOldRecords(ctx context.Context) {
	cutoff := time.Now().UTC().AddDate(0, 0, -s.retentionDays)
	const batchSize = 500
	for {
		var ids []uint
		if err := s.db.WithContext(ctx).Model(&model.ProbeRun{}).
			Where("created_at < ?", cutoff).
			Limit(batchSize).
			Pluck("id", &ids).Error; err != nil {
			log.Printf("[scheduler] prune probe_runs query error: %v", err)
			break
		}
		if len(ids) == 0 {
			break
		}
		if err := s.db.WithContext(ctx).Where("id IN ?", ids).Delete(&model.ProbeRun{}).Error; err != nil {
			log.Printf("[scheduler] prune probe_runs delete error: %v", err)
			break
		}
		if len(ids) < batchSize {
			break
		}
	}

	if res := s.db.WithContext(ctx).Where("created_at < ?", cutoff).Delete(&model.PandaArtwork{}); res.Error != nil {
		log.Printf("[scheduler] prune panda_artworks error: %v", res.Error)
	}
	if res := s.db.WithContext(ctx).Where("created_at < ?", cutoff).Delete(&model.ProbeArtifact{}); res.Error != nil {
		log.Printf("[scheduler] prune probe_artifacts error: %v", res.Error)
	}
}

// CandyEffectivePace returns the spacing between scheduled candy probes for a group.
// In "stagger" mode with multiple eligible channels under interval/window schedules,
// probes are evenly paced across the interval (interval / eligibleCount, floored at 1m)
// so each channel still runs once per interval without bursting simultaneously.
func CandyEffectivePace(policy model.Sub2GroupPolicy, eligibleCount int) time.Duration {
	interval := time.Duration(policy.IntervalMinutes) * time.Minute
	if interval < 5*time.Minute {
		interval = 5 * time.Minute
	}
	if NormalizeCandyPacingMode(policy.CandyPacingMode) == "stagger" &&
		(policy.ScheduleMode == "interval" || policy.ScheduleMode == "window") &&
		eligibleCount > 1 {
		pace := interval / time.Duration(eligibleCount)
		if pace < time.Minute {
			pace = time.Minute
		}
		return pace
	}
	return interval
}

func IsCandyDue(policy model.Sub2GroupPolicy, nowLocal time.Time) bool {
	return IsCandyDueForPool(policy, nowLocal, 1)
}

func IsCandyDueForPool(policy model.Sub2GroupPolicy, nowLocal time.Time, eligibleCount int) bool {
	pace := CandyEffectivePace(policy, eligibleCount)

	switch policy.ScheduleMode {
	case "interval":
		if policy.LastCandyScheduledAt == nil {
			return true
		}
		return nowLocal.Sub(policy.LastCandyScheduledAt.In(nowLocal.Location())) >= pace

	case "window":
		if !isWithinTimeWindow(nowLocal, policy.WindowStart, policy.WindowEnd) {
			return false
		}
		if policy.LastCandyScheduledAt == nil {
			return true
		}
		return nowLocal.Sub(policy.LastCandyScheduledAt.In(nowLocal.Location())) >= pace

	case "fixed_times":
		slot, ok := matchingFixedTimeSlot(nowLocal, ParseStringSliceJSON(policy.FixedTimesJSON))
		if !ok {
			return false
		}
		return policy.LastCandyScheduledAt == nil || policy.LastCandyScheduledAt.In(nowLocal.Location()).Before(slot)

	default:
		return false
	}
}

func IsPandaDue(policy model.Sub2GroupPolicy, nowLocal time.Time) bool {
	if !policy.EnablePandaProbe {
		return false
	}
	interval := time.Duration(policy.PandaIntervalMinutes) * time.Minute
	if interval < 30*time.Minute {
		interval = 30 * time.Minute
	}

	switch policy.ScheduleMode {
	case "interval":
		if policy.LastPandaScheduledAt == nil {
			return true
		}
		return nowLocal.Sub(policy.LastPandaScheduledAt.In(nowLocal.Location())) >= interval

	case "window":
		if !isWithinTimeWindow(nowLocal, policy.WindowStart, policy.WindowEnd) {
			return false
		}
		if policy.LastPandaScheduledAt == nil {
			return true
		}
		return nowLocal.Sub(policy.LastPandaScheduledAt.In(nowLocal.Location())) >= interval

	case "fixed_times":
		slot, ok := matchingFixedTimeSlot(nowLocal, ParseStringSliceJSON(policy.FixedTimesJSON))
		if !ok {
			return false
		}
		if policy.LastPandaScheduledAt == nil {
			return true
		}
		lastLocal := policy.LastPandaScheduledAt.In(nowLocal.Location())
		return lastLocal.Before(slot) && nowLocal.Sub(lastLocal) >= interval

	default:
		return false
	}
}

// matchingFixedTimeSlot checks both today and yesterday slots so overnight schedules (e.g. 23:59 at 00:00:30)
// keep their full 3-minute grace window across midnight.
func matchingFixedTimeSlot(nowLocal time.Time, fixedTimes []string) (time.Time, bool) {
	yesterday := nowLocal.AddDate(0, 0, -1)
	var matched time.Time
	found := false
	for _, hhmm := range fixedTimes {
		for _, day := range []time.Time{yesterday, nowLocal} {
			slot, ok := parseDaySlot(day, hhmm)
			if !ok {
				continue
			}
			if !nowLocal.Before(slot) && nowLocal.Sub(slot) < 3*time.Minute {
				if !found || slot.After(matched) {
					matched = slot
					found = true
				}
			}
		}
	}
	return matched, found
}

// isWithinTimeWindow fails CLOSED (returns false) on invalid HH:MM strings so misconfiguration never causes 24/7 spend.
func isWithinTimeWindow(now time.Time, startHHMM, endHHMM string) bool {
	startMin, ok1 := parseHHMMMinutes(startHHMM)
	endMin, ok2 := parseHHMMMinutes(endHHMM)
	if !ok1 || !ok2 {
		return false
	}
	curMin := now.Hour()*60 + now.Minute()
	if startMin <= endMin {
		return curMin >= startMin && curMin <= endMin
	}
	return curMin >= startMin || curMin <= endMin
}

func ValidateHHMM(hhmm string) bool {
	_, ok := parseHHMMMinutes(hhmm)
	return ok
}

func parseDaySlot(day time.Time, hhmm string) (time.Time, bool) {
	mins, ok := parseHHMMMinutes(hhmm)
	if !ok {
		return time.Time{}, false
	}
	return time.Date(day.Year(), day.Month(), day.Day(), mins/60, mins%60, 0, 0, day.Location()), true
}

func parseHHMMMinutes(hhmm string) (int, bool) {
	parts := strings.Split(strings.TrimSpace(hhmm), ":")
	if len(parts) != 2 {
		return 0, false
	}
	h, err1 := strconv.Atoi(parts[0])
	m, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, false
	}
	return h*60 + m, true
}
