package service

import (
	"container/heap"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"log"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"sub2-hub/internal/model"
)

const (
	maxDelayedQueueSize      = 512
	regularDelayedQueueLimit = 448 // reserve 64 slots exclusively for retries (R1-M02)
	maxRetryBackoff          = 60 * time.Second
)

type SchedulerOptions struct {
	GroupSpreadWindow time.Duration
	StartGap          time.Duration
	Aggregator        *AggregatorService
}

type probeScheduleGuard struct {
	PolicyID          uint
	ConfigFingerprint string
	SuiteExpiresAt    map[string]time.Time
}

type probeJob struct {
	ChannelID      uint
	PolicyID       uint
	CycleID        string
	SuiteCycleIDs  map[string]string // per-suite CycleID so dual-suite jobs never mix Candy/Panda cycles (R1-H03)
	TriggerType    string            // "scheduled" | "fallback"
	Suites         []string
	Attempt        int
	CandyFallbacks []uint // optional fallback channel IDs in stagger mode if primary is live-skipped (0 upstream spend)
	PandaFallbacks []uint // optional fallback channel IDs in rotate mode if primary is live-skipped (0 upstream spend)
	Guard          *probeScheduleGuard
	NotBefore      time.Time
	ExpiresAt      time.Time
}

func (j probeJob) cycleIDFor(suite string) string {
	if j.SuiteCycleIDs != nil {
		if id := j.SuiteCycleIDs[suite]; id != "" {
			return id
		}
	}
	return j.CycleID
}

type delayedJobItem struct {
	job       probeJob
	notBefore time.Time
	expiresAt time.Time
	seq       uint64
}

type delayedJobHeap []*delayedJobItem

func (h delayedJobHeap) Len() int { return len(h) }
func (h delayedJobHeap) Less(i, j int) bool {
	if !h[i].notBefore.Equal(h[j].notBefore) {
		return h[i].notBefore.Before(h[j].notBefore)
	}
	// Earlier expiration wins ties so fixed_times jobs near deadline are prioritized.
	if !h[i].expiresAt.IsZero() && !h[j].expiresAt.IsZero() && !h[i].expiresAt.Equal(h[j].expiresAt) {
		return h[i].expiresAt.Before(h[j].expiresAt)
	}
	return h[i].seq < h[j].seq
}
func (h delayedJobHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *delayedJobHeap) Push(x any)   { *h = append(*h, x.(*delayedJobItem)) }
func (h *delayedJobHeap) Pop() any {
	old := *h
	n := len(old)
	item := old[n-1]
	old[n-1] = nil
	*h = old[:n-1]
	return item
}

type deferredEntry struct {
	ChannelIDs        map[uint]bool
	CycleID           string
	ConfigFingerprint string
	ScheduleMode      string
	PandaSampleMode   string
	ExpiresAt         time.Time
}

type Scheduler struct {
	db                 *gorm.DB
	runner             *ProbeRunner
	syncSvc            *SyncService
	aggregator         *AggregatorService
	location           *time.Location
	workers            int
	retentionDays      int
	retryDelay         time.Duration
	maxInFlightRetries int
	groupSpreadWindow  time.Duration
	startGap           time.Duration
	nowFunc            func() time.Time                               // defaults to time.Now; overrideable in tests for deterministic clock checks
	onInFlightRetry    func(channelID uint, suite string, attempt int) // optional test hook

	jobs              chan probeJob
	qMu               sync.Mutex
	queued            map[string]struct{}
	queuedCycle       map[string]string // maps "channelID:suite" -> cycleID for cycle-accurate dedup (P1-02)
	delayed           delayedJobHeap
	delayedSeq        uint64
	wakeDispatch      chan struct{}
	dispatcherRunning bool
	lastDispatchedPol uint
	nextStartAt       time.Time
	candyAttemptedAt  map[uint]time.Time
	pandaAttemptedAt  map[uint]time.Time
	deferredCycle     map[string]*deferredEntry
	lastScheduledMem  map[string]time.Time // in-memory dedup guard if schedule timestamp DB write fails
	wg                sync.WaitGroup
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
		queuedCycle:        make(map[string]string),
		wakeDispatch:       make(chan struct{}, 1),
		candyAttemptedAt:   make(map[uint]time.Time),
		pandaAttemptedAt:   make(map[uint]time.Time),
		deferredCycle:      make(map[string]*deferredEntry),
		lastScheduledMem:   make(map[string]time.Time),
	}
}

// Configure applies optional anti-thundering-herd pacing and aggregator cache invalidation settings.
func (s *Scheduler) Configure(opts SchedulerOptions) {
	s.qMu.Lock()
	defer s.qMu.Unlock()
	if opts.GroupSpreadWindow >= 0 {
		s.groupSpreadWindow = opts.GroupSpreadWindow
	}
	if opts.StartGap >= 0 {
		s.startGap = opts.StartGap
	}
	if opts.Aggregator != nil {
		s.aggregator = opts.Aggregator
	}
}

func (s *Scheduler) Start(ctx context.Context) {
	s.ensureDispatcher(ctx)

	for i := 0; i < s.workers; i++ {
		s.wg.Add(1)
		go s.workerLoop(ctx, i+1)
	}

	s.wg.Add(1)
	go s.tickLoop(ctx)

	s.wg.Add(1)
	go s.maintenanceLoop(ctx)
}

func (s *Scheduler) ensureDispatcher(ctx context.Context) {
	s.qMu.Lock()
	if s.dispatcherRunning {
		s.qMu.Unlock()
		return
	}
	s.dispatcherRunning = true
	s.wg.Add(1)
	s.qMu.Unlock()
	go s.dispatchLoop(ctx)
}

func (s *Scheduler) Wait() {
	s.wg.Wait()
}

func (s *Scheduler) signalDispatcher() {
	select {
	case s.wakeDispatch <- struct{}{}:
	default:
	}
}

// dispatchLoop drains delayed/staggered/retried jobs from the bounded min-heap into s.jobs
// using fair per-policy round-robin selection and enforcing the global start-gap pacer (P1-01, P1-04).
func (s *Scheduler) dispatchLoop(ctx context.Context) {
	defer func() {
		s.qMu.Lock()
		s.dispatcherRunning = false
		// Release any remaining delayed jobs on shutdown so state stays clean.
		for len(s.delayed) > 0 {
			item := heap.Pop(&s.delayed).(*delayedJobItem)
			for _, suite := range item.job.Suites {
				key := fmt.Sprintf("%d:%s", item.job.ChannelID, suite)
				delete(s.queued, key)
				delete(s.queuedCycle, key)
			}
		}
		s.qMu.Unlock()
		s.wg.Done()
	}()

	for {
		job, waitFor, ok := s.popNextReadyOrWait()
		if ok {
			if err := s.waitStartPacer(ctx); err != nil {
				s.releaseQueuedSuites(job.ChannelID, job.Suites)
				return
			}
			select {
			case s.jobs <- job:
			case <-ctx.Done():
				s.releaseQueuedSuites(job.ChannelID, job.Suites)
				return
			}
			continue
		}

		if waitFor > 0 {
			timer := time.NewTimer(waitFor)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-s.wakeDispatch:
				timer.Stop()
			case <-timer.C:
			}
		} else {
			select {
			case <-ctx.Done():
				return
			case <-s.wakeDispatch:
			}
		}
	}
}

func (s *Scheduler) popNextReadyOrWait() (probeJob, time.Duration, bool) {
	now := s.now().UTC()
	s.qMu.Lock()
	defer s.qMu.Unlock()

	// R2-H01: Prune expired suites PER-SUITE so a dual-suite job whose Candy deadline passed
	// never prematurely drops a still-valid Panda suite (and vice versa).
	// item.expiresAt remains the earliest priorityDeadline for urgent sorting.
	readyIdx := make([]int, 0)
	for i := len(s.delayed) - 1; i >= 0; i-- {
		item := s.delayed[i]
		if item.expiresAt.IsZero() || !now.After(item.expiresAt) {
			continue
		}
		remaining := make([]string, 0, len(item.job.Suites))
		expired := make([]string, 0, len(item.job.Suites))
		for _, suite := range item.job.Suites {
			var suiteExp time.Time
			if item.job.Guard != nil && len(item.job.Guard.SuiteExpiresAt) > 0 {
				suiteExp = item.job.Guard.SuiteExpiresAt[suite]
			} else {
				suiteExp = item.expiresAt
			}
			if !suiteExp.IsZero() && now.After(suiteExp) {
				expired = append(expired, suite)
			} else {
				remaining = append(remaining, suite)
			}
		}
		if len(expired) == 0 {
			continue
		}
		for _, suite := range expired {
			key := fmt.Sprintf("%d:%s", item.job.ChannelID, suite)
			delete(s.queued, key)
			delete(s.queuedCycle, key)
			if item.job.SuiteCycleIDs != nil {
				delete(item.job.SuiteCycleIDs, suite)
			}
			if suite == "candy" {
				item.job.CandyFallbacks = nil
			} else if suite == "panda" {
				item.job.PandaFallbacks = nil
			}
		}
		if len(remaining) == 0 {
			heap.Remove(&s.delayed, i)
			log.Printf("[scheduler] dropped expired delayed job channel=%d policy=%d suites=%v cycle=%s",
				item.job.ChannelID, item.job.PolicyID, expired, item.job.CycleID)
			continue
		}
		origFirstSuite := ""
		if len(item.job.Suites) > 0 {
			origFirstSuite = item.job.Suites[0]
		}
		item.job.Suites = remaining
		// R3-M01: Reset Attempt when the head suite expired so the promoted surviving suite gets its full retry budget.
		if remaining[0] != origFirstSuite {
			item.job.Attempt = 0
		}
		if item.job.SuiteCycleIDs != nil {
			item.job.CycleID = item.job.SuiteCycleIDs[remaining[0]]
		}
		newMinExp := earliestSuiteExpiry(item.job.Guard, remaining)
		item.job.ExpiresAt = newMinExp
		item.expiresAt = newMinExp
		heap.Fix(&s.delayed, i)
		log.Printf("[scheduler] pruned expired suites=%v from delayed job channel=%d policy=%d; keeping valid suites=%v",
			expired, item.job.ChannelID, item.job.PolicyID, remaining)
	}

	if len(s.delayed) == 0 {
		return probeJob{}, 0, false
	}

	for i, item := range s.delayed {
		if !item.notBefore.After(now) {
			readyIdx = append(readyIdx, i)
		}
	}
	if len(readyIdx) == 0 {
		wait := s.delayed[0].notBefore.Sub(now)
		if wait < 5*time.Millisecond {
			wait = 5 * time.Millisecond
		}
		return probeJob{}, wait, false
	}

	// R1-H02: True cross-group round-robin fairness across PolicyIDs + urgent deadline priority.
	// 1. If any ready item expires within 30s (e.g. fixed_times near 3m slot end), pick earliest expiresAt.
	// 2. Otherwise pick the ready item whose PolicyID comes next in cyclic order after lastDispatchedPol.
	bestIdx := -1
	for _, idx := range readyIdx {
		item := s.delayed[idx]
		if !item.expiresAt.IsZero() && item.expiresAt.Sub(now) <= 30*time.Second {
			if bestIdx == -1 ||
				item.expiresAt.Before(s.delayed[bestIdx].expiresAt) ||
				(item.expiresAt.Equal(s.delayed[bestIdx].expiresAt) && item.seq < s.delayed[bestIdx].seq) {
				bestIdx = idx
			}
		}
	}
	if bestIdx == -1 {
		bestIdx = readyIdx[0]
		bestDist := cyclicPolicyRank(s.delayed[bestIdx].job.PolicyID, s.lastDispatchedPol)
		for _, idx := range readyIdx[1:] {
			dist := cyclicPolicyRank(s.delayed[idx].job.PolicyID, s.lastDispatchedPol)
			if dist < bestDist || (dist == bestDist && s.delayed[idx].seq < s.delayed[bestIdx].seq) {
				bestIdx = idx
				bestDist = dist
			}
		}
	}

	chosen := heap.Remove(&s.delayed, bestIdx).(*delayedJobItem)
	if chosen.job.PolicyID > 0 {
		s.lastDispatchedPol = chosen.job.PolicyID
	}
	return chosen.job, 0, true
}

// cyclicPolicyRank returns a strict cyclic ordering rank after lastPol so policies A, B, C, D
// rotate A -> B -> C -> D -> A with zero starvation (R1-H02).
func cyclicPolicyRank(polID, lastPol uint) uint64 {
	if polID == 0 {
		return ^uint64(0)
	}
	if polID > lastPol {
		return uint64(polID - lastPol)
	}
	return uint64(1<<32) + uint64(polID)
}

func (s *Scheduler) waitStartPacer(ctx context.Context) error {
	s.qMu.Lock()
	gap := s.startGap
	if gap <= 0 {
		s.qMu.Unlock()
		return nil
	}
	now := time.Now()
	wait := time.Duration(0)
	if s.nextStartAt.After(now) {
		wait = s.nextStartAt.Sub(now)
		s.nextStartAt = s.nextStartAt.Add(gap)
	} else {
		s.nextStartAt = now.Add(gap)
	}
	s.qMu.Unlock()

	if wait <= 0 {
		return nil
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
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

	triggerType := job.TriggerType
	if triggerType == "" {
		triggerType = "scheduled"
	}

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

		s.markSuiteAttempted(suite, job.ChannelID, s.now().UTC())

		guardCheck := func(checkCtx context.Context) bool {
			return s.isJobStillAuthorized(checkCtx, job.Guard, suite)
		}
		suiteCycleID := job.cycleIDFor(suite)
		run, err := s.runner.RunChannelProbeWithMeta(ctx, job.ChannelID, suite, false, guardCheck, ProbeExecMeta{
			CycleID:     suiteCycleID,
			TriggerType: triggerType,
		})
		if err != nil {
			if errors.Is(err, ErrProbeInFlight) {
				if suiteAttempt < s.maxInFlightRetries && ctx.Err() == nil && s.isJobStillAuthorized(ctx, job.Guard, suite) {
					remaining := append([]string(nil), job.Suites[i:]...)
					pending = nil // ownership transferred to retry dispatcher
					s.scheduleRetryWithMeta(ctx, job.ChannelID, job.PolicyID, job.SuiteCycleIDs, suiteCycleID, triggerType, remaining, suiteAttempt+1, job.CandyFallbacks, job.PandaFallbacks, job.Guard)
					return
				}
				log.Printf("[scheduler worker-%d] probe channel=%d suite=%s dropped after %d in-flight retries",
					workerID, job.ChannelID, suite, suiteAttempt)
			} else if errors.Is(err, ErrProbeSkipped) && ctx.Err() == nil {
				fallbacks := job.CandyFallbacks
				if suite == "panda" {
					fallbacks = job.PandaFallbacks
				}
				if len(fallbacks) > 0 && s.isJobStillAuthorized(ctx, job.Guard, suite) {
					s.trySuiteFallbacks(ctx, workerID, suite, job.PolicyID, suiteCycleID, fallbacks, job.Guard)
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
			if suite == "panda" && s.runner.ShouldScheduleSVGReviewRetry(ctx, run) && ctx.Err() == nil && s.isJobStillAuthorized(ctx, job.Guard, "panda") {
				s.runSVGReviewRetry(ctx, workerID, job.PolicyID, suiteCycleID, run, job.Guard)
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

// trySuiteFallbacks unifies candy stagger fallback and panda rotate fallback (P2-02)
// so both suites share identical zero-spend fallback semantics and panic-safe reservation cleanup.
func (s *Scheduler) trySuiteFallbacks(ctx context.Context, workerID int, suite string, policyID uint, cycleID string, fallbacks []uint, guard *probeScheduleGuard) {
	for idx, fbID := range fallbacks {
		if ctx.Err() != nil || !s.isJobStillAuthorized(ctx, guard, suite) {
			return
		}
		key := fmt.Sprintf("%d:%s", fbID, suite)
		s.qMu.Lock()
		if _, exists := s.queued[key]; exists {
			s.qMu.Unlock()
			continue
		}
		s.queued[key] = struct{}{}
		s.queuedCycle[key] = cycleID
		s.qMu.Unlock()

		stop := s.runOneSuiteFallback(ctx, workerID, suite, policyID, cycleID, fbID, fallbacks[idx+1:], guard)
		if stop {
			return
		}
	}
}

func (s *Scheduler) runOneSuiteFallback(ctx context.Context, workerID int, suite string, policyID uint, cycleID string, fbID uint, remainingFallbacks []uint, guard *probeScheduleGuard) (stop bool) {
	transferred := false
	defer func() {
		if !transferred {
			s.releaseQueuedSuites(fbID, []string{suite})
		}
	}()

	if !s.isJobStillAuthorized(ctx, guard, suite) {
		return true
	}
	s.markSuiteAttempted(suite, fbID, s.now().UTC())
	guardCheck := func(checkCtx context.Context) bool {
		return s.isJobStillAuthorized(checkCtx, guard, suite)
	}
	run, err := s.runner.RunChannelProbeWithMeta(ctx, fbID, suite, false, guardCheck, ProbeExecMeta{
		CycleID:     cycleID,
		TriggerType: "fallback",
	})
	label := "stagger fallback"
	if suite == "panda" {
		label = "rotate fallback"
	}
	if err == nil {
		if run.ErrorMessage != "" || run.Verdict == "infra_error" {
			log.Printf("[scheduler worker-%d] probe done (%s) channel=%d suite=%s model=%s effective=%s verdict=%s http=%d ttft_ms=%d total_ms=%d score=%.1f reasoning=%d err=%q",
				workerID, label, fbID, suite, run.RequestedModel, run.EffectiveModel, run.Verdict, run.HTTPStatus, run.TtftMs, run.TotalMs, run.TotalScore, run.ReasoningTokens, run.ErrorMessage)
		} else {
			log.Printf("[scheduler worker-%d] probe done (%s) channel=%d suite=%s model=%s verdict=%s http=%d ttft_ms=%d total_ms=%d score=%.1f reasoning=%d",
				workerID, label, fbID, suite, run.RequestedModel, run.Verdict, run.HTTPStatus, run.TtftMs, run.TotalMs, run.TotalScore, run.ReasoningTokens)
		}
		if suite == "panda" && s.runner.ShouldScheduleSVGReviewRetry(ctx, run) && ctx.Err() == nil && s.isJobStillAuthorized(ctx, guard, "panda") {
			s.runSVGReviewRetry(ctx, workerID, policyID, cycleID, run, guard)
		}
		return true
	}
	if errors.Is(err, ErrProbeInFlight) && ctx.Err() == nil && s.isJobStillAuthorized(ctx, guard, suite) {
		transferred = true
		var candyFB, pandaFB []uint
		if suite == "candy" {
			candyFB = remainingFallbacks
		} else {
			pandaFB = remainingFallbacks
		}
		s.scheduleRetryWithMeta(ctx, fbID, policyID, map[string]string{suite: cycleID}, cycleID, "fallback", []string{suite}, 1, candyFB, pandaFB, guard)
		return true
	}
	if errors.Is(err, ErrProbeSkipped) {
		return false
	}
	if ctx.Err() == nil {
		log.Printf("[scheduler worker-%d] probe (%s) channel=%d suite=%s error: %v", workerID, label, fbID, suite, err)
	}
	return true
}

// runSVGReviewRetry triggers at most one alternate-channel, alternate-prompt SVG retry when a scheduled
// panda probe fell into pending_review (e.g. output_tokens <= threshold or failed verification).
func (s *Scheduler) runSVGReviewRetry(
	ctx context.Context,
	workerID int,
	policyID uint,
	cycleID string,
	firstRun *model.ProbeRun,
	guard *probeScheduleGuard,
) {
	if firstRun == nil || firstRun.AttemptNo > 1 || firstRun.ReviewGroupID == "" {
		return
	}
	// H2: Check upfront whether an alternate enabled SVG prompt exists before traversing channels.
	hasAltPrompt, altErr := s.runner.HasAlternateSVGPrompt(ctx, firstRun.PromptID)
	if altErr != nil {
		log.Printf("[scheduler worker-%d] check alternate svg prompt failed: %v", workerID, altErr)
		return
	}
	if !hasAltPrompt {
		s.runner.AppendReviewNote(ctx, firstRun.RunUID, "词库暂无其他已启用提示词，未执行换词复测")
		return
	}
	var policy model.Sub2GroupPolicy
	if err := s.db.WithContext(ctx).First(&policy, policyID).Error; err != nil {
		return
	}
	var channels []model.ChannelConfig
	if err := s.db.WithContext(ctx).
		Where("source_id = ? AND sub2_group_id = ?", policy.SourceID, policy.Sub2GroupID).
		Order("id ASC").
		Find(&channels).Error; err != nil {
		return
	}

	candidates := make([]model.ChannelConfig, 0, len(channels))
	for _, ch := range channels {
		if ch.ID == firstRun.ChannelID {
			continue
		}
		if ChannelSkipReason(policy, ch) != "" {
			continue
		}
		candidates = append(candidates, ch)
	}
	if len(candidates) == 0 {
		s.runner.AppendReviewNote(ctx, firstRun.RunUID, "同组暂无其他可用渠道，未执行换渠道复测")
		return
	}

	sort.SliceStable(candidates, func(i, j int) bool {
		hi := candidates[i].LastStatus == "healthy"
		hj := candidates[j].LastStatus == "healthy"
		if hi != hj {
			return hi
		}
		ti := candidates[i].LastPandaProbedAt
		tj := candidates[j].LastPandaProbedAt
		if ti == nil && tj != nil {
			return true
		}
		if ti != nil && tj == nil {
			return false
		}
		if ti != nil && tj != nil && !ti.Equal(*tj) {
			return ti.Before(*tj)
		}
		return candidates[i].ID < candidates[j].ID
	})

	guardCheck := func(checkCtx context.Context) bool {
		return s.isJobStillAuthorized(checkCtx, guard, "panda")
	}

	executed := false
	for _, cand := range candidates {
		if ctx.Err() != nil || !s.isJobStillAuthorized(ctx, guard, "panda") {
			return
		}
		key := fmt.Sprintf("%d:panda", cand.ID)
		s.qMu.Lock()
		if _, exists := s.queued[key]; exists {
			s.qMu.Unlock()
			continue
		}
		s.queued[key] = struct{}{}
		s.queuedCycle[key] = cycleID
		s.qMu.Unlock()

		stop := func() bool {
			defer s.releaseQueuedSuites(cand.ID, []string{"panda"})
			if !s.isJobStillAuthorized(ctx, guard, "panda") {
				return true
			}
			s.markSuiteAttempted("panda", cand.ID, s.now().UTC())
			retryRun, retryErr := s.runner.RunChannelProbeWithMeta(ctx, cand.ID, "panda", false, guardCheck, ProbeExecMeta{
				CycleID:         cycleID,
				TriggerType:     "review_retry",
				ExcludePromptID: firstRun.PromptID,
				ReviewGroupID:   firstRun.ReviewGroupID,
				AttemptNo:       2,
				ParentRunUID:    firstRun.RunUID,
			})
			if retryErr == nil {
				executed = true
				log.Printf("[scheduler worker-%d] svg review retry done group=%s orig_ch=%d retry_ch=%d orig_prompt=%d retry_prompt=%d verdict=%s output_tokens=%d",
					workerID, firstRun.ReviewGroupID, firstRun.ChannelID, cand.ID, firstRun.PromptID, retryRun.PromptID, retryRun.Verdict, retryRun.OutputTokens)
				return true
			}
			if errors.Is(retryErr, ErrProbeSkipped) || errors.Is(retryErr, ErrProbeInFlight) {
				return false
			}
			executed = true
			if ctx.Err() == nil {
				log.Printf("[scheduler worker-%d] svg review retry group=%s retry_ch=%d error: %v",
					workerID, firstRun.ReviewGroupID, cand.ID, retryErr)
			}
			return true
		}()
		if stop {
			break
		}
	}

	if !executed && ctx.Err() == nil {
		s.runner.AppendReviewNote(ctx, firstRun.RunUID, "同组备用渠道当前繁忙或冷却跳过，未执行换渠道复测")
	}
}

func (s *Scheduler) markSuiteAttempted(suite string, channelID uint, ts time.Time) {
	s.qMu.Lock()
	if suite == "candy" {
		if prev, ok := s.candyAttemptedAt[channelID]; !ok || ts.After(prev) {
			s.candyAttemptedAt[channelID] = ts
		}
	} else if suite == "panda" {
		if prev, ok := s.pandaAttemptedAt[channelID]; !ok || ts.After(prev) {
			s.pandaAttemptedAt[channelID] = ts
		}
	}
	s.qMu.Unlock()
}

func (s *Scheduler) scheduleRetry(ctx context.Context, channelID uint, suites []string, attempt int, candyFallbacks []uint, pandaFallbacks []uint, guard *probeScheduleGuard) {
	var polID uint
	if guard != nil {
		polID = guard.PolicyID
	}
	s.scheduleRetryWithMeta(ctx, channelID, polID, nil, "", "scheduled", suites, attempt, candyFallbacks, pandaFallbacks, guard)
}

// scheduleRetryWithMeta pushes in-flight retries into the unified bounded delayed heap
// with bounded jittered backoff and dedicated retry headroom instead of spawning unbounded goroutines (P1-04, R1-M02).
func (s *Scheduler) scheduleRetryWithMeta(ctx context.Context, channelID uint, policyID uint, suiteCycleIDs map[string]string, cycleID string, triggerType string, suites []string, attempt int, candyFallbacks []uint, pandaFallbacks []uint, guard *probeScheduleGuard) {
	if s.onInFlightRetry != nil && len(suites) > 0 {
		s.onInFlightRetry(channelID, suites[0], attempt)
	}
	baseDelay := s.retryDelay
	if baseDelay <= 0 {
		baseDelay = 20 * time.Second
	}
	// Gentle bounded backoff + deterministic micro-jitter so colliding retries desynchronize.
	delay := baseDelay
	if attempt > 2 && baseDelay >= time.Second {
		mult := attempt - 1
		if mult > 3 {
			mult = 3
		}
		delay = time.Duration(mult) * baseDelay
		if delay > maxRetryBackoff {
			delay = maxRetryBackoff
		}
	}
	if baseDelay >= time.Second {
		jitterRange := baseDelay / 5
		if jitterRange > 4*time.Second {
			jitterRange = 4 * time.Second
		}
		if jitterRange > 0 {
			delay += stablePhaseOffset(uint(attempt), channelID, strings.Join(suites, ","), jitterRange)
		}
	}

	s.ensureDispatcher(ctx)

	now := s.now().UTC()
	// R1-H02: Use the EARLIEST non-zero suite expiration so urgent deadline priority is accurate.
	minExp := earliestSuiteExpiry(guard, suites)
	if triggerType == "" {
		triggerType = "scheduled"
	}

	job := probeJob{
		ChannelID:      channelID,
		PolicyID:       policyID,
		CycleID:        cycleID,
		SuiteCycleIDs:  suiteCycleIDs,
		TriggerType:    triggerType,
		Suites:         suites,
		Attempt:        attempt,
		CandyFallbacks: candyFallbacks,
		PandaFallbacks: pandaFallbacks,
		Guard:          guard,
		NotBefore:      now.Add(delay),
		ExpiresAt:      minExp,
	}

	s.qMu.Lock()
	if len(s.delayed) >= maxDelayedQueueSize {
		for _, suite := range suites {
			key := fmt.Sprintf("%d:%s", channelID, suite)
			delete(s.queued, key)
			delete(s.queuedCycle, key)
		}
		s.qMu.Unlock()
		log.Printf("[scheduler] delayed retry queue full (%d), dropping retry channel=%d policy=%d suites=%v cycle=%s",
			maxDelayedQueueSize, channelID, policyID, suites, cycleID)
		return
	}
	s.delayedSeq++
	heap.Push(&s.delayed, &delayedJobItem{
		job:       job,
		notBefore: job.NotBefore,
		expiresAt: job.ExpiresAt,
		seq:       s.delayedSeq,
	})
	s.qMu.Unlock()
	s.signalDispatcher()
}

func earliestSuiteExpiry(guard *probeScheduleGuard, suites []string) time.Time {
	if guard == nil {
		return time.Time{}
	}
	var minExp time.Time
	for _, su := range suites {
		if se := guard.SuiteExpiresAt[su]; !se.IsZero() && (minExp.IsZero() || se.Before(minExp)) {
			minExp = se
		}
	}
	return minExp
}

func (s *Scheduler) releaseQueuedSuites(channelID uint, suites []string) {
	s.qMu.Lock()
	for _, suite := range suites {
		key := fmt.Sprintf("%d:%s", channelID, suite)
		delete(s.queued, key)
		delete(s.queuedCycle, key)
	}
	s.qMu.Unlock()
}

// tryEnqueueSuites keeps legacy signature compatibility for direct tests, forwarding with immediate dispatch.
func (s *Scheduler) tryEnqueueSuites(channelID uint, suites []string, candyFallbacks []uint, pandaFallbacks []uint, guard *probeScheduleGuard) (candyEnqueued bool, pandaEnqueued bool) {
	var polID uint
	if guard != nil {
		polID = guard.PolicyID
	}
	return s.tryEnqueueSuitesScheduled(context.Background(), channelID, polID, nil, suites, candyFallbacks, pandaFallbacks, guard, time.Time{})
}

// tryEnqueueSuitesScheduled bundles all due suites for a single channel into ONE sequential job
// with per-suite CycleID deduplication (P1-02, R1-H03) and optional delayed staggering (P1-01).
func (s *Scheduler) tryEnqueueSuitesScheduled(
	ctx context.Context,
	channelID uint,
	policyID uint,
	suiteCycleIDs map[string]string,
	suites []string,
	candyFallbacks []uint,
	pandaFallbacks []uint,
	guard *probeScheduleGuard,
	notBefore time.Time,
) (candyEnqueued bool, pandaEnqueued bool) {
	candyWanted := sliceContains(suites, "candy")
	pandaWanted := sliceContains(suites, "panda")

	cycleFor := func(su string) string {
		if suiteCycleIDs != nil {
			return suiteCycleIDs[su]
		}
		return ""
	}

	s.qMu.Lock()
	toQueue := make([]string, 0, len(suites))
	sameCycle := make(map[string]bool, len(suites))
	for _, suite := range suites {
		key := fmt.Sprintf("%d:%s", channelID, suite)
		cid := cycleFor(suite)
		if _, exists := s.queued[key]; !exists {
			toQueue = append(toQueue, suite)
		} else if cid != "" && s.queuedCycle[key] == cid {
			// Already queued as part of THIS exact suite cycle.
			sameCycle[suite] = true
		}
		// Otherwise an OLD cycle is still queued/running for this channel+suite:
		// do NOT mark the new cycle as enqueued (P1-02)!
	}

	if len(toQueue) == 0 {
		s.qMu.Unlock()
		return candyWanted && sameCycle["candy"], pandaWanted && sameCycle["panda"]
	}

	var candyFBCopy []uint
	if sliceContains(toQueue, "candy") && len(candyFallbacks) > 0 {
		candyFBCopy = append([]uint(nil), candyFallbacks...)
	}
	var pandaFBCopy []uint
	if sliceContains(toQueue, "panda") && len(pandaFallbacks) > 0 {
		pandaFBCopy = append([]uint(nil), pandaFallbacks...)
	}

	minExp := earliestSuiteExpiry(guard, toQueue)
	primaryCycle := cycleFor(toQueue[0])
	cycleCopy := make(map[string]string, len(toQueue))
	for _, su := range toQueue {
		if cid := cycleFor(su); cid != "" {
			cycleCopy[su] = cid
		}
	}

	job := probeJob{
		ChannelID:      channelID,
		PolicyID:       policyID,
		CycleID:        primaryCycle,
		SuiteCycleIDs:  cycleCopy,
		TriggerType:    "scheduled",
		Suites:         toQueue,
		Attempt:        0,
		CandyFallbacks: candyFBCopy,
		PandaFallbacks: pandaFBCopy,
		Guard:          guard,
		NotBefore:      notBefore,
		ExpiresAt:      minExp,
	}

	now := s.now().UTC()
	useDelayed := !notBefore.IsZero() && notBefore.After(now)
	if useDelayed {
		// R1-M02: Cap regular new jobs at regularDelayedQueueLimit so 64 slots stay reserved for retries.
		if len(s.delayed) >= regularDelayedQueueLimit {
			s.qMu.Unlock()
			log.Printf("[scheduler] delayed queue at regular cap (%d), deferring channel=%d suites=%v", regularDelayedQueueLimit, channelID, toQueue)
			return candyWanted && sameCycle["candy"], pandaWanted && sameCycle["panda"]
		}
		for _, suite := range toQueue {
			key := fmt.Sprintf("%d:%s", channelID, suite)
			s.queued[key] = struct{}{}
			s.queuedCycle[key] = cycleFor(suite)
		}
		s.delayedSeq++
		heap.Push(&s.delayed, &delayedJobItem{
			job:       job,
			notBefore: notBefore,
			expiresAt: minExp,
			seq:       s.delayedSeq,
		})
		needStart := !s.dispatcherRunning
		s.qMu.Unlock()
		if needStart {
			s.ensureDispatcher(ctx)
		}
		s.signalDispatcher()
		return candyWanted && (sameCycle["candy"] || sliceContains(toQueue, "candy")),
			pandaWanted && (sameCycle["panda"] || sliceContains(toQueue, "panda"))
	}

	select {
	case s.jobs <- job:
		for _, suite := range toQueue {
			key := fmt.Sprintf("%d:%s", channelID, suite)
			s.queued[key] = struct{}{}
			s.queuedCycle[key] = cycleFor(suite)
		}
		s.qMu.Unlock()
		return candyWanted && (sameCycle["candy"] || sliceContains(toQueue, "candy")),
			pandaWanted && (sameCycle["panda"] || sliceContains(toQueue, "panda"))
	default:
		s.qMu.Unlock()
		log.Printf("[scheduler] job queue full, deferring channel=%d suites=%v", channelID, toQueue)
		return candyWanted && sameCycle["candy"], pandaWanted && sameCycle["panda"]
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
		Order("id ASC").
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

	// P1-13: Batch-load all channels for enabled sources in a single query instead of N+1 per-policy queries.
	var allChannels []model.ChannelConfig
	if err := s.db.WithContext(ctx).
		Where("source_id IN ?", enabledSourceIDs).
		Order("id ASC").
		Find(&allChannels).Error; err != nil {
		log.Printf("[scheduler] batch load channels failed: %v", err)
		return
	}
	channelsByGroup := make(map[string][]model.ChannelConfig, len(policies))
	for _, ch := range allChannels {
		k := fmt.Sprintf("%d:%d", ch.SourceID, ch.Sub2GroupID)
		channelsByGroup[k] = append(channelsByGroup[k], ch)
	}

	nowLocal := nowUTC.In(s.location)
	s.qMu.Lock()
	spreadWindow := s.groupSpreadWindow
	s.qMu.Unlock()

	totalEnqueued := 0
	totalDeferred := 0

	for _, policy := range policies {
		// Merge in-memory schedule timestamps to guard against duplicate billing if a previous DB timestamp write failed.
		effectivePolicy := s.mergeInMemoryScheduleTimestamps(policy)
		channels := channelsByGroup[fmt.Sprintf("%d:%d", policy.SourceID, policy.Sub2GroupID)]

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
		deferredCandy, deferredCandyExp, deferredCandyCycle := s.getValidDeferredCycle(effectivePolicy, "candy", nowUTC, nowLocal)
		deferredPanda, deferredPandaExp, deferredPandaCycle := s.getValidDeferredCycle(effectivePolicy, "panda", nowUTC, nowLocal)
		if !candyDue && !pandaDue && len(deferredCandy) == 0 && len(deferredPanda) == 0 {
			continue
		}

		candyCycleID := deferredCandyCycle
		if candyDue {
			candyCycleID = fmt.Sprintf("p%d-c-%d", policy.ID, nowUTC.Unix())
		}
		pandaCycleID := deferredPandaCycle
		if pandaDue {
			pandaCycleID = fmt.Sprintf("p%d-p-%d", policy.ID, nowUTC.Unix())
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

		// P1-01 / R1-H02: Compute unified remaining budget (bounded by BOTH suite expiration AND window_end)
		// and apply it consistently to both cross-group phase delay and intra-batch channel spacing.
		totalBudget := effectiveRemainingBudget(policy, suiteExpires, nowUTC, nowLocal)
		groupDelay := computeBoundedGroupDelay(policy, len(eligible), spreadWindow, suiteExpires, totalBudget)

		// Collect targeted channels so multi-channel batches can also be smoothly spaced within the group.
		batchIdx := 0
		targetCount := 0
		for _, ch := range eligible {
			if candyTargets[ch.ID] || pandaTargets[ch.ID] {
				targetCount++
			}
		}
		var intraStep time.Duration
		if spreadWindow > 0 && targetCount > 1 {
			intraBudget := totalBudget - groupDelay
			if intraBudget > 0 {
				intraStep = intraBudget / time.Duration(targetCount-1)
				if intraStep > 2*time.Second {
					intraStep = 2 * time.Second
				}
			}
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
			suiteCycles := make(map[string]string, len(suites))
			if wantCandy && candyCycleID != "" {
				suiteCycles["candy"] = candyCycleID
			}
			if wantPanda && pandaCycleID != "" {
				suiteCycles["panda"] = pandaCycleID
			}

			var notBefore time.Time
			totalDelay := groupDelay + time.Duration(batchIdx)*intraStep
			if totalDelay > 0 {
				notBefore = nowUTC.Add(totalDelay)
			}
			batchIdx++

			cOK, pOK := s.tryEnqueueSuitesScheduled(ctx, ch.ID, policy.ID, suiteCycles, suites, candyFB, pandaFB, jobGuard, notBefore)
			if wantCandy {
				if cOK {
					candySuccess++
					totalEnqueued++
					s.markSuiteAttempted("candy", ch.ID, nowUTC)
				} else {
					candyFailed[ch.ID] = true
					totalDeferred++
				}
			}
			if wantPanda {
				if pOK {
					pandaSuccess++
					totalEnqueued++
					s.markSuiteAttempted("panda", ch.ID, nowUTC)
				} else {
					pandaFailed[ch.ID] = true
					totalDeferred++
				}
			}
		}

		updates := map[string]any{}
		if candyDue {
			if candySuccess > 0 {
				updates["last_candy_scheduled_at"] = nowUTC
				s.recordInMemoryScheduleTimestamp(policy.ID, "candy", nowUTC)
				s.setDeferredCycle(policy, "candy", candyCycleID, candyFailed, nowUTC, nowLocal)
			}
		} else if len(deferredCandy) > 0 {
			s.setDeferredCycle(policy, "candy", deferredCandyCycle, candyFailed, nowUTC, nowLocal)
		}

		if pandaDue {
			if pandaSuccess > 0 {
				updates["last_panda_scheduled_at"] = nowUTC
				s.recordInMemoryScheduleTimestamp(policy.ID, "panda", nowUTC)
				s.setDeferredCycle(policy, "panda", pandaCycleID, pandaFailed, nowUTC, nowLocal)
			}
		} else if len(deferredPanda) > 0 {
			s.setDeferredCycle(policy, "panda", deferredPandaCycle, pandaFailed, nowUTC, nowLocal)
		}

		if len(updates) > 0 {
			if err := s.db.WithContext(ctx).Model(&model.Sub2GroupPolicy{}).Where("id = ?", policy.ID).Updates(updates).Error; err != nil {
				log.Printf("[scheduler] update policy=%d schedule timestamps failed (in-memory dedup guard active): %v", policy.ID, err)
			}
		}
	}

	if totalEnqueued > 0 || totalDeferred > 0 {
		s.qMu.Lock()
		delayedDepth := len(s.delayed)
		s.qMu.Unlock()
		log.Printf("[scheduler] tick summary: policies=%d enqueued=%d deferred=%d jobs_depth=%d delayed_depth=%d",
			len(policies), totalEnqueued, totalDeferred, len(s.jobs), delayedDepth)
	}
}

func stablePhaseOffset(sourceID uint, policyID uint, suite string, window time.Duration) time.Duration {
	if window <= 0 {
		return 0
	}
	h := fnv.New64a()
	_, _ = fmt.Fprintf(h, "%d:%d:%s", sourceID, policyID, suite)
	secs := int64(window / time.Millisecond)
	if secs <= 1 {
		return 0
	}
	return time.Duration(h.Sum64()%uint64(secs)) * time.Millisecond
}

func minRemainingBudget(suiteExpires map[string]time.Time, nowUTC time.Time) time.Duration {
	var minRem time.Duration
	for _, exp := range suiteExpires {
		if exp.IsZero() {
			continue
		}
		rem := exp.Sub(nowUTC)
		if rem < 0 {
			rem = 0
		}
		if minRem == 0 || rem < minRem {
			minRem = rem
		}
	}
	return minRem
}

// effectiveRemainingBudget returns the usable scheduling delay budget bounded by BOTH
// the earliest suite deadline and window_end (minus a 30s execution safety margin, R1-H02).
func effectiveRemainingBudget(policy model.Sub2GroupPolicy, suiteExpires map[string]time.Time, nowUTC, nowLocal time.Time) time.Duration {
	budget := minRemainingBudget(suiteExpires, nowUTC)
	if policy.ScheduleMode == "window" {
		if endMin, ok := parseHHMMMinutes(policy.WindowEnd); ok {
			curMin := nowLocal.Hour()*60 + nowLocal.Minute()
			var secsUntilEnd time.Duration
			if endMin >= curMin {
				secsUntilEnd = time.Duration((endMin-curMin)*60+(59-nowLocal.Second())) * time.Second
			} else {
				// Overnight window wrapping past midnight: remaining time today + minutes until endMin tomorrow.
				secsUntilEnd = time.Duration((24*60-curMin+endMin)*60+(59-nowLocal.Second())) * time.Second
			}
			if budget == 0 || secsUntilEnd < budget {
				budget = secsUntilEnd
			}
		}
	}
	if budget <= 30*time.Second {
		return 0
	}
	return budget - 30*time.Second
}

func computeBoundedGroupDelay(
	policy model.Sub2GroupPolicy,
	eligibleCount int,
	spreadWindow time.Duration,
	suiteExpires map[string]time.Time,
	usableBudget time.Duration,
) time.Duration {
	if spreadWindow <= 0 || usableBudget < time.Second {
		return 0
	}
	effectiveWindow := spreadWindow

	// Never exceed half of the group's Candy effective pace so cycles don't overlap.
	pace := CandyEffectivePace(policy, eligibleCount)
	if halfPace := pace / 2; halfPace < effectiveWindow {
		effectiveWindow = halfPace
	}
	if usableBudget < effectiveWindow {
		effectiveWindow = usableBudget
	}
	if effectiveWindow < time.Second {
		return 0
	}
	suiteKey := "candy"
	if _, ok := suiteExpires["candy"]; !ok {
		suiteKey = "panda"
	}
	return stablePhaseOffset(policy.SourceID, policy.ID, suiteKey, effectiveWindow)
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

func (s *Scheduler) getValidDeferredCycle(policy model.Sub2GroupPolicy, suite string, nowUTC, nowLocal time.Time) (map[uint]bool, time.Time, string) {
	key := fmt.Sprintf("%d:%s", policy.ID, suite)
	s.qMu.Lock()
	defer s.qMu.Unlock()
	entry, ok := s.deferredCycle[key]
	if !ok || entry == nil || len(entry.ChannelIDs) == 0 {
		return nil, time.Time{}, ""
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
		return nil, time.Time{}, ""
	}

	cp := make(map[uint]bool, len(entry.ChannelIDs))
	for k, v := range entry.ChannelIDs {
		cp[k] = v
	}
	return cp, entry.ExpiresAt, entry.CycleID
}

func (s *Scheduler) clearDeferredCycle(policyID uint, suite string) {
	key := fmt.Sprintf("%d:%s", policyID, suite)
	s.qMu.Lock()
	delete(s.deferredCycle, key)
	s.qMu.Unlock()
}

func (s *Scheduler) setDeferredCycle(policy model.Sub2GroupPolicy, suite string, cycleID string, ids map[uint]bool, nowUTC, nowLocal time.Time) {
	key := fmt.Sprintf("%d:%s", policy.ID, suite)
	fp := policyConfigFingerprint(policy)
	s.qMu.Lock()
	if len(ids) == 0 {
		delete(s.deferredCycle, key)
		s.qMu.Unlock()
		return
	}
	// Preserve existing expiration ONLY when draining the exact same cycleID & fingerprint (P1-02).
	expiresAt := computeScheduleExpiration(policy, suite, nowUTC, nowLocal)
	if existing, ok := s.deferredCycle[key]; ok && existing != nil && existing.ConfigFingerprint == fp && existing.CycleID == cycleID {
		expiresAt = existing.ExpiresAt
	}
	s.deferredCycle[key] = &deferredEntry{
		ChannelIDs:        ids,
		CycleID:           cycleID,
		ConfigFingerprint: fp,
		ScheduleMode:      policy.ScheduleMode,
		PandaSampleMode:   NormalizePandaSampleMode(policy.PandaSampleMode),
		ExpiresAt:         expiresAt,
	}
	s.qMu.Unlock()
}

// selectOldestRotatedChannel picks the channel that has gone longest without probing/attempting,
// returning the primary target and ordered fallback list (shared by Candy stagger and Panda rotate, P2-02).
func (s *Scheduler) selectOldestRotatedChannel(
	eligible []model.ChannelConfig,
	attemptedMap map[uint]time.Time,
	lastProbedFn func(model.ChannelConfig) *time.Time,
) (map[uint]bool, []uint) {
	targets := make(map[uint]bool, 1)
	s.qMu.Lock()
	attemptedSnap := make(map[uint]time.Time, len(eligible))
	for _, ch := range eligible {
		if ts, ok := attemptedMap[ch.ID]; ok {
			attemptedSnap[ch.ID] = ts
		}
	}
	s.qMu.Unlock()

	effectiveTime := func(ch model.ChannelConfig) *time.Time {
		var best *time.Time
		if lp := lastProbedFn(ch); lp != nil {
			t := *lp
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

func (s *Scheduler) selectCandyChannels(policy model.Sub2GroupPolicy, eligible []model.ChannelConfig) (map[uint]bool, []uint) {
	if NormalizeCandyPacingMode(policy.CandyPacingMode) == "all" || policy.ScheduleMode == "fixed_times" || len(eligible) <= 1 {
		targets := make(map[uint]bool, len(eligible))
		for _, ch := range eligible {
			targets[ch.ID] = true
		}
		return targets, nil
	}
	return s.selectOldestRotatedChannel(eligible, s.candyAttemptedAt, func(ch model.ChannelConfig) *time.Time {
		return ch.LastCandyProbedAt
	})
}

func (s *Scheduler) selectPandaChannels(policy model.Sub2GroupPolicy, eligible []model.ChannelConfig) (map[uint]bool, []uint) {
	if NormalizePandaSampleMode(policy.PandaSampleMode) == "all" || len(eligible) <= 1 {
		targets := make(map[uint]bool, len(eligible))
		for _, ch := range eligible {
			targets[ch.ID] = true
		}
		return targets, nil
	}
	return s.selectOldestRotatedChannel(eligible, s.pandaAttemptedAt, func(ch model.ChannelConfig) *time.Time {
		return ch.LastPandaProbedAt
	})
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
	anySynced := false
	for _, src := range sources {
		if ctx.Err() != nil {
			return
		}
		if _, err := s.syncSvc.SyncSource(ctx, src.ID); err != nil {
			if ctx.Err() == nil {
				log.Printf("[scheduler] auto-sync source=%s failed: %v", src.Name, err)
			}
		} else {
			anySynced = true
		}
	}
	// P1-10: Invalidate public cache after automatic metadata sync so disabled/removed channels disappear immediately.
	if anySynced && s.aggregator != nil {
		s.aggregator.InvalidateCache()
	}
}

func (s *Scheduler) pruneOldRecords(ctx context.Context) {
	cutoff := time.Now().UTC().AddDate(0, 0, -s.retentionDays)
	s.pruneTableBatched(ctx, &model.ProbeRun{}, "probe_runs", cutoff)
	s.pruneTableBatched(ctx, &model.PandaArtwork{}, "panda_artworks", cutoff)
	s.pruneTableBatched(ctx, &model.ProbeArtifact{}, "probe_artifacts", cutoff)
}

// pruneTableBatched deletes expired rows in bounded batches of 500 with cancellation checks (P2-09).
func (s *Scheduler) pruneTableBatched(ctx context.Context, modelPtr any, label string, cutoff time.Time) {
	const batchSize = 500
	for {
		if ctx.Err() != nil {
			return
		}
		var ids []uint
		if err := s.db.WithContext(ctx).Model(modelPtr).
			Where("created_at < ?", cutoff).
			Limit(batchSize).
			Pluck("id", &ids).Error; err != nil {
			log.Printf("[scheduler] prune %s query error: %v", label, err)
			return
		}
		if len(ids) == 0 {
			return
		}
		if err := s.db.WithContext(ctx).Where("id IN ?", ids).Delete(modelPtr).Error; err != nil {
			log.Printf("[scheduler] prune %s delete error: %v", label, err)
			return
		}
		if len(ids) < batchSize {
			return
		}
	}
}

// CandyEffectivePace returns the spacing between scheduled candy probes for a group.
// In "stagger" mode with multiple eligible channels under interval/window schedules,
// probes are evenly paced across the interval (interval / eligibleCount, floored at 1m)
// so channels rotate smoothly without bursting simultaneously.
func CandyEffectivePace(policy model.Sub2GroupPolicy, eligibleCount int) time.Duration {
	pace, _, _ := CandyScheduleStats(policy, eligibleCount)
	return pace
}

// CandyScheduleStats returns effective per-tick pace, actual estimated full-cycle coverage minutes
// accounting for the 1m floor and exact 30s tick ceiling, and whether the 1m floor clamped the pace (P1-05, R1-M10).
func CandyScheduleStats(policy model.Sub2GroupPolicy, eligibleCount int) (pace time.Duration, estimatedCycleMinutes int, clamped bool) {
	interval := time.Duration(policy.IntervalMinutes) * time.Minute
	if interval < 5*time.Minute {
		interval = 5 * time.Minute
	}
	if NormalizeCandyPacingMode(policy.CandyPacingMode) == "stagger" &&
		(policy.ScheduleMode == "interval" || policy.ScheduleMode == "window") &&
		eligibleCount > 1 {
		n := time.Duration(eligibleCount)
		pace = interval / n
		if pace < time.Minute {
			pace = time.Minute
			clamped = true
		}
		// Exact ceiling to the 30s scan tick granularity (no underestimation of fractional seconds).
		const tick = 30 * time.Second
		effectiveTick := ((pace + tick - 1) / tick) * tick
		totalDur := effectiveTick * n
		estimatedCycleMinutes = int((totalDur + time.Minute - 1) / time.Minute)
		if estimatedCycleMinutes < int(interval/time.Minute) {
			estimatedCycleMinutes = int(interval / time.Minute)
		}
		return pace, estimatedCycleMinutes, clamped
	}
	return interval, int(interval / time.Minute), false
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
