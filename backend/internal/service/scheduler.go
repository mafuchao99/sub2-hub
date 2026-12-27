package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"sub2-hub/internal/model"
)

type probeJob struct {
	ChannelID uint
	Suite     string
	Key       string
}

type Scheduler struct {
	db            *gorm.DB
	runner        *ProbeRunner
	syncSvc       *SyncService
	location      *time.Location
	workers       int
	retentionDays int

	jobs   chan probeJob
	qMu    sync.Mutex
	queued map[string]struct{}
	wg     sync.WaitGroup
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
		db:            db,
		runner:        runner,
		syncSvc:       syncSvc,
		location:      location,
		workers:       workers,
		retentionDays: retentionDays,
		jobs:          make(chan probeJob, 256),
		queued:        make(map[string]struct{}),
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
	defer s.releaseQueued(job.Key)
	defer func() {
		if rec := recover(); rec != nil {
			log.Printf("[scheduler worker-%d] recovered panic channel=%d suite=%s: %v", workerID, job.ChannelID, job.Suite, rec)
		}
	}()

	run, err := s.runner.RunChannelProbe(ctx, job.ChannelID, job.Suite, false)
	if err != nil {
		if !errors.Is(err, ErrProbeInFlight) && !errors.Is(err, ErrProbeSkipped) && ctx.Err() == nil {
			log.Printf("[scheduler worker-%d] probe channel=%d suite=%s error: %v", workerID, job.ChannelID, job.Suite, err)
		}
		return
	}
	log.Printf("[scheduler worker-%d] probe done channel=%d suite=%s model=%s verdict=%s score=%.1f reasoning=%d",
		workerID, job.ChannelID, job.Suite, run.RequestedModel, run.Verdict, run.TotalScore, run.ReasoningTokens)
}

func (s *Scheduler) releaseQueued(key string) {
	s.qMu.Lock()
	delete(s.queued, key)
	s.qMu.Unlock()
}

func (s *Scheduler) tryEnqueue(channelID uint, suite string) bool {
	key := fmt.Sprintf("%d:%s", channelID, suite)
	s.qMu.Lock()
	if _, exists := s.queued[key]; exists {
		s.qMu.Unlock()
		return true // already queued for execution
	}
	select {
	case s.jobs <- probeJob{ChannelID: channelID, Suite: suite, Key: key}:
		s.queued[key] = struct{}{}
		s.qMu.Unlock()
		return true
	default:
		s.qMu.Unlock()
		log.Printf("[scheduler] job queue full, deferring channel=%d suite=%s", channelID, suite)
		return false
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
		return
	}
	enabledSourceIDs := make([]uint, 0, len(sources))
	for _, src := range sources {
		enabledSourceIDs = append(enabledSourceIDs, src.ID)
	}

	var policies []model.Sub2GroupPolicy
	if err := s.db.WithContext(ctx).
		Where("enabled = ? AND source_id IN ?", true, enabledSourceIDs).
		Find(&policies).Error; err != nil {
		log.Printf("[scheduler] list group policies failed: %v", err)
		return
	}
	if len(policies) == 0 {
		return
	}

	nowLocal := nowUTC.In(s.location)

	for _, policy := range policies {
		candyDue := IsCandyDue(policy, nowLocal)
		pandaDue := IsPandaDue(policy, nowLocal)
		if !candyDue && !pandaDue {
			continue
		}

		var channels []model.ChannelConfig
		if err := s.db.WithContext(ctx).
			Where("source_id = ? AND sub2_group_id = ?", policy.SourceID, policy.Sub2GroupID).
			Find(&channels).Error; err != nil {
			continue
		}

		eligibleCount := 0
		allCandyEnqueued := true
		allPandaEnqueued := true

		for _, ch := range channels {
			if ChannelSkipReason(policy, ch) != "" {
				continue
			}
			eligibleCount++
			if candyDue && !s.tryEnqueue(ch.ID, "candy") {
				allCandyEnqueued = false
			}
			if pandaDue && !s.tryEnqueue(ch.ID, "panda") {
				allPandaEnqueued = false
			}
		}

		// Only advance group schedule timestamp if ALL eligible channels were queued cleanly!
		if eligibleCount == 0 {
			continue
		}
		updates := map[string]any{}
		if candyDue && allCandyEnqueued {
			updates["last_candy_scheduled_at"] = nowUTC
		}
		if pandaDue && allPandaEnqueued {
			updates["last_panda_scheduled_at"] = nowUTC
		}
		if len(updates) > 0 {
			_ = s.db.WithContext(ctx).Model(&model.Sub2GroupPolicy{}).Where("id = ?", policy.ID).Updates(updates).Error
		}
	}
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
}

func IsCandyDue(policy model.Sub2GroupPolicy, nowLocal time.Time) bool {
	interval := time.Duration(policy.IntervalMinutes) * time.Minute
	if interval < 5*time.Minute {
		interval = 5 * time.Minute
	}

	switch policy.ScheduleMode {
	case "interval":
		if policy.LastCandyScheduledAt == nil {
			return true
		}
		return nowLocal.Sub(policy.LastCandyScheduledAt.In(nowLocal.Location())) >= interval

	case "window":
		if !isWithinTimeWindow(nowLocal, policy.WindowStart, policy.WindowEnd) {
			return false
		}
		if policy.LastCandyScheduledAt == nil {
			return true
		}
		return nowLocal.Sub(policy.LastCandyScheduledAt.In(nowLocal.Location())) >= interval

	case "fixed_times":
		times := ParseStringSliceJSON(policy.FixedTimesJSON)
		for _, hhmm := range times {
			slot, ok := parseTodaySlot(nowLocal, hhmm)
			if !ok {
				continue
			}
			if !nowLocal.Before(slot) && nowLocal.Sub(slot) < 3*time.Minute {
				if policy.LastCandyScheduledAt == nil || policy.LastCandyScheduledAt.In(nowLocal.Location()).Before(slot) {
					return true
				}
			}
		}
		return false

	default:
		return false
	}
}

func IsPandaDue(policy model.Sub2GroupPolicy, nowLocal time.Time) bool {
	if !policy.EnablePandaProbe {
		return false
	}
	if policy.ScheduleMode == "window" && !isWithinTimeWindow(nowLocal, policy.WindowStart, policy.WindowEnd) {
		return false
	}
	interval := time.Duration(policy.PandaIntervalMinutes) * time.Minute
	if interval < 30*time.Minute {
		interval = 30 * time.Minute
	}
	if policy.LastPandaScheduledAt == nil {
		return true
	}
	return nowLocal.Sub(policy.LastPandaScheduledAt.In(nowLocal.Location())) >= interval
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

func parseTodaySlot(now time.Time, hhmm string) (time.Time, bool) {
	mins, ok := parseHHMMMinutes(hhmm)
	if !ok {
		return time.Time{}, false
	}
	return time.Date(now.Year(), now.Month(), now.Day(), mins/60, mins%60, 0, 0, now.Location()), true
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
