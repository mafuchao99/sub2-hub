package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"sub2-hub/internal/model"
	"sub2-hub/internal/probe"
)

type PublicSuiteCheckDTO struct {
	ID              string  `json:"id"`
	TimeLabel       string  `json:"timeLabel"`
	FullTime        string  `json:"fullTime"`
	Status          string  `json:"status"`
	Score           float64 `json:"score"`
	ReasoningTokens int     `json:"reasoningTokens"`
	Summary         string  `json:"summary"`
	SampleID        string  `json:"sampleId,omitempty"`
}

type PublicPandaSampleDTO struct {
	ID               string                 `json:"id"`
	Label            string                 `json:"label"`
	CreatedAt        string                 `json:"createdAt"`
	TimeShort        string                 `json:"timeShort"`
	FullTime         string                 `json:"fullTime"`
	Model            string                 `json:"model"`
	Passed           bool                   `json:"passed"`
	Score            float64                `json:"score"`
	Title            string                 `json:"title"`
	Subtitle         string                 `json:"subtitle"`
	RequiredProps    string                 `json:"requiredProps"`
	ReasoningTokens  int                    `json:"reasoningTokens"`
	OutputTokens     int                    `json:"outputTokens"`
	SVGElementsCount int                    `json:"svgElementsCount"`
	SanitizedSVG     string                 `json:"sanitizedSvg"`
	JudgeUsed        bool                   `json:"judgeUsed"`
	JudgeModel       string                 `json:"judgeModel,omitempty"`
	JudgeReason      string                 `json:"judgeReason,omitempty"`
	StatusReason     string                 `json:"statusReason,omitempty"`
	Checks           []probe.PandaCheckItem `json:"checks"`
}

type PublicCandySampleDTO struct {
	Seed            string         `json:"seed"`
	TimeLabel       string         `json:"timeLabel"`
	FullTime        string         `json:"fullTime"`
	Prompt          string         `json:"prompt"`
	ExpectedJSON    map[string]int `json:"expectedJson"`
	ActualJSON      map[string]int `json:"actualJson"`
	ReasoningTokens int            `json:"reasoningTokens"`
	Passed          bool           `json:"passed"`
	Note            string         `json:"note"`
}

type PublicQualityTrendPoint struct {
	Time            string  `json:"time"`
	Score           float64 `json:"score"`
	ReasoningTokens int     `json:"reasoningTokens"`
}

type PublicBreakdownDTO struct {
	Meta  float64 `json:"meta"`
	Logic float64 `json:"logic"`
	Panda float64 `json:"panda"`
	Tool  float64 `json:"tool"`
}

type PublicModelSummaryDTO struct {
	Model                  string                    `json:"model"`
	APIMode                string                    `json:"apiMode"`
	ReasoningEffort        string                    `json:"reasoningEffort"`
	Status                 string                    `json:"status"`
	Score                  float64                   `json:"score"`
	RecentAvgScore         float64                   `json:"recentAvgScore"`
	Breakdown              PublicBreakdownDTO        `json:"breakdown"`
	ReasoningIntegrityRate float64                   `json:"reasoningIntegrityRate"`
	ModelConsistencyRate   float64                   `json:"modelConsistencyRate"`
	LogicPassRate          float64                   `json:"logicPassRate"`
	PandaPassRate          float64                   `json:"pandaPassRate"`
	AvgReasoningTokens     int                       `json:"avgReasoningTokens"`
	ScheduleSummary        string                    `json:"scheduleSummary"`
	PandaScheduleSummary   string                    `json:"pandaScheduleSummary"`
	LastCheckedAt          string                    `json:"lastCheckedAt"`
	LastCheckedFullTime    string                    `json:"lastCheckedFullTime"`
	QualityTrend24         []PublicQualityTrendPoint `json:"qualityTrend24"`
	CandyPassCount         int                       `json:"candyPassCount"`
	CandyTotalCount        int                       `json:"candyTotalCount"`
	CandyTimeline60        []PublicSuiteCheckDTO     `json:"candyTimeline60"`
	PandaPassCount         int                       `json:"pandaPassCount"`
	PandaTotalCount        int                       `json:"pandaTotalCount"`
	PandaFailCount         int                       `json:"pandaFailCount"`
	PandaTimeline60        []PublicSuiteCheckDTO     `json:"pandaTimeline60"`
	PandaSamples           []PublicPandaSampleDTO    `json:"pandaSamples"`
	PandaSamplesWindow     string                    `json:"pandaSamplesWindow,omitempty"`
	LatestCandySample      *PublicCandySampleDTO     `json:"latestCandySample,omitempty"`
}

type PublicVirtualLineDTO struct {
	ID                     uint                    `json:"id"`
	Slug                   string                  `json:"slug"`
	Name                   string                  `json:"name"`
	Tagline                string                  `json:"tagline"`
	Description            string                  `json:"description"`
	Badge                  string                  `json:"badge"`
	Status                 string                  `json:"status"`
	OverallScore           float64                 `json:"overallScore"`
	HealthyWeightRatio     float64                 `json:"healthyWeightRatio"`
	ReasoningIntegrityRate float64                 `json:"reasoningIntegrityRate"`
	ModelConsistencyRate   float64                 `json:"modelConsistencyRate"`
	LastCheckedAt          string                  `json:"lastCheckedAt"`
	Models                 []PublicModelSummaryDTO `json:"models"`
}

// ErrPublicCacheContended is returned when concurrent visibility/exclusion invalidations outlast
// all rebuild retries so BuildPublicLines fails closed instead of returning a known-stale snapshot (R2-H05).
var ErrPublicCacheContended = errors.New("public line summary temporarily unavailable due to concurrent visibility changes")

// ErrPublicArtworkNotFound is returned when a requested public artwork does not exist or is not visible on the line.
var ErrPublicArtworkNotFound = errors.New("public artwork not found")

const (
	publicArtworkWindow         = 24 * time.Hour
	publicArtworkMaxCount       = 24
	publicArtworkFallbackCount  = 3
	publicArtworkInlineSVGCount = 3
)

var publicApprovedReviewStatuses = []string{"auto_approved", "approved"}

type publicRebuildCall struct {
	visVersion uint64
	metVersion uint64
	done       chan struct{}
	res        []PublicVirtualLineDTO
	err        error
}

type AggregatorService struct {
	db       *gorm.DB
	location *time.Location

	cacheMu           sync.Mutex
	visibilityVersion uint64 // bumped on visibility, exclusion, policy, source, or sync changes (strict isolation)
	metricsVersion    uint64 // bumped on routine probe metric completions
	publicCache       []PublicVirtualLineDTO
	publicCacheUntil  time.Time
	inflight          *publicRebuildCall
	onBuildStart      func() // optional test hook invoked before DB queries in uncached rebuild
	onAfterLinesQuery func() // optional test hook invoked after VirtualLine SQL query (TEST-14)
}

func NewAggregatorService(db *gorm.DB, location *time.Location) *AggregatorService {
	if location == nil {
		location = time.UTC
	}
	return &AggregatorService{
		db:       db,
		location: location,
	}
}

// InvalidateCache invalidates public cache with strict visibility isolation (line hide, channel exclude,
// model switch, source edit/delete, sync). Any in-flight build started earlier is forbidden from serving
// its snapshot to callers once this returns (R1-H04, R2-H05).
func (a *AggregatorService) InvalidateCache() {
	a.cacheMu.Lock()
	a.visibilityVersion++
	a.metricsVersion++
	a.publicCache = nil
	a.publicCacheUntil = time.Time{}
	a.inflight = nil
	a.cacheMu.Unlock()
}

// InvalidateMetricsCache invalidates cached public metrics after a routine probe run without tripping
// the strict visibility isolation barrier (R2-H05).
func (a *AggregatorService) InvalidateMetricsCache() {
	a.cacheMu.Lock()
	a.metricsVersion++
	a.publicCache = nil
	a.publicCacheUntil = time.Time{}
	a.inflight = nil
	a.cacheMu.Unlock()
}

func (a *AggregatorService) BuildPublicLines(ctx context.Context, includeHidden bool) ([]PublicVirtualLineDTO, error) {
	if includeHidden {
		return a.buildPublicLinesUncached(ctx, true)
	}

	// P1-10 / R1-H04 / R2-H05: Two-tier version-isolated singleflight rebuild.
	// - visibilityVersion mismatch is NEVER returned (fail-closed with ErrPublicCacheContended after 3 attempts).
	// - metricsVersion-only mismatch retries once, then safely serves the visibility-verified snapshot without caching it.
	for attempt := 0; attempt < 3; attempt++ {
		a.cacheMu.Lock()
		if a.publicCache != nil && time.Now().Before(a.publicCacheUntil) {
			cached := a.publicCache
			a.cacheMu.Unlock()
			return cached, nil
		}
		curVisVer := a.visibilityVersion
		curMetVer := a.metricsVersion
		if call := a.inflight; call != nil && call.visVersion == curVisVer && call.metVersion == curMetVer {
			a.cacheMu.Unlock()
			select {
			case <-call.done:
				if call.err != nil {
					return nil, call.err
				}
				a.cacheMu.Lock()
				visFresh := a.visibilityVersion == call.visVersion
				metFresh := a.metricsVersion == call.metVersion
				a.cacheMu.Unlock()
				if visFresh && (metFresh || attempt >= 1) {
					return call.res, nil
				}
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}

		call := &publicRebuildCall{visVersion: curVisVer, metVersion: curMetVer, done: make(chan struct{})}
		a.inflight = call
		hook := a.onBuildStart
		a.cacheMu.Unlock()

		var (
			res []PublicVirtualLineDTO
			err error
		)
		func() {
			defer func() {
				if rec := recover(); rec != nil {
					err = fmt.Errorf("public lines rebuild panic: %v", rec)
				}
				a.cacheMu.Lock()
				if err == nil && a.visibilityVersion == curVisVer && a.metricsVersion == curMetVer {
					a.publicCache = res
					a.publicCacheUntil = time.Now().Add(10 * time.Second)
				}
				call.res = res
				call.err = err
				if a.inflight == call {
					a.inflight = nil
				}
				close(call.done)
				a.cacheMu.Unlock()
			}()
			if hook != nil {
				hook()
			}
			buildCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
			defer cancel()
			res, err = a.buildPublicLinesUncached(buildCtx, false)
		}()

		if ctx.Err() != nil && err != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			return nil, err
		}
		a.cacheMu.Lock()
		visFresh := a.visibilityVersion == curVisVer
		metFresh := a.metricsVersion == curMetVer
		a.cacheMu.Unlock()
		if visFresh && (metFresh || attempt >= 1) {
			return res, nil
		}
	}
	return nil, ErrPublicCacheContended
}

func (a *AggregatorService) buildPublicLinesUncached(ctx context.Context, includeHidden bool) ([]PublicVirtualLineDTO, error) {
	var lines []model.VirtualLine
	q := a.db.WithContext(ctx).Order("display_order ASC, id ASC")
	if !includeHidden {
		q = q.Where("visible_to_public = ?", true)
	}
	if err := q.Find(&lines).Error; err != nil {
		return nil, err
	}
	a.cacheMu.Lock()
	afterHook := a.onAfterLinesQuery
	a.cacheMu.Unlock()
	if !includeHidden && afterHook != nil {
		afterHook()
	}
	if len(lines) == 0 {
		return []PublicVirtualLineDTO{}, nil
	}

	var sources []model.Sub2Source
	if err := a.db.WithContext(ctx).Where("enabled = ?", true).Find(&sources).Error; err != nil {
		return nil, err
	}
	enabledSources := make(map[uint]bool, len(sources))
	for _, s := range sources {
		enabledSources[s.ID] = true
	}

	// Deterministic ordering for bindings ensures stable multi-model line display (P1-24).
	lineIDs := make([]uint, 0, len(lines))
	for _, l := range lines {
		lineIDs = append(lineIDs, l.ID)
	}
	var bindings []model.VirtualLineBinding
	if err := a.db.WithContext(ctx).
		Where("virtual_line_id IN ? AND include_in_public = ?", lineIDs, true).
		Order("id ASC").
		Find(&bindings).Error; err != nil {
		return nil, err
	}
	var policies []model.Sub2GroupPolicy
	if err := a.db.WithContext(ctx).Order("id ASC").Find(&policies).Error; err != nil {
		return nil, err
	}
	var channels []model.ChannelConfig
	if err := a.db.WithContext(ctx).Order("id ASC").Find(&channels).Error; err != nil {
		return nil, err
	}

	policyByID := make(map[uint]model.Sub2GroupPolicy, len(policies))
	policyByGroup := make(map[int64]model.Sub2GroupPolicy, len(policies))
	ambiguousGroups := make(map[int64]bool)
	for _, p := range policies {
		policyByID[p.ID] = p
		// Assign deterministic lowest-ID owner across ALL sources (even disabled ones) so disabling source A
		// NEVER silently flips a legacy binding (PolicyID==0) over to source B's same sub2_group_id!
		if prev, exists := policyByGroup[p.Sub2GroupID]; exists && prev.SourceID != p.SourceID {
			if !ambiguousGroups[p.Sub2GroupID] {
				ambiguousGroups[p.Sub2GroupID] = true
				log.Printf("[aggregator] warning: sub2_group_id=%d exists across multiple sources (legacy owner policy=%d source=%d, skipped policy=%d source=%d)",
					p.Sub2GroupID, prev.ID, prev.SourceID, p.ID, p.SourceID)
			}
			continue
		}
		policyByGroup[p.Sub2GroupID] = p
	}
	channelsByGroupKey := make(map[string][]model.ChannelConfig)
	for _, ch := range channels {
		if enabledSources[ch.SourceID] {
			k := fmt.Sprintf("%d:%d", ch.SourceID, ch.Sub2GroupID)
			channelsByGroupKey[k] = append(channelsByGroupKey[k], ch)
		}
	}
	bindingsByLine := make(map[uint][]model.VirtualLineBinding)
	for _, b := range bindings {
		if b.IncludeInPublic {
			bindingsByLine[b.VirtualLineID] = append(bindingsByLine[b.VirtualLineID], b)
		}
	}

	out := make([]PublicVirtualLineDTO, 0, len(lines))
	for _, line := range lines {
		lineBindings := bindingsByLine[line.ID]
		modelsDTO := make([]PublicModelSummaryDTO, 0, len(lineBindings))

		totalActiveW := 0
		totalHealthyW := 0

		for _, b := range lineBindings {
			var (
				policy model.Sub2GroupPolicy
				ok     bool
			)
			if b.PolicyID > 0 {
				policy, ok = policyByID[b.PolicyID]
			} else {
				policy, ok = policyByGroup[b.Sub2GroupID]
			}
			if !ok || !enabledSources[policy.SourceID] || strings.EqualFold(policy.Sub2Status, "removed") {
				continue
			}
			groupChannels := channelsByGroupKey[fmt.Sprintf("%d:%d", policy.SourceID, policy.Sub2GroupID)]
			// Include ONLY active probed channels with verified probe results matching the live TargetModel
			// that were NOT excluded from public aggregation (P0-05, R2-H02).
			active := make([]model.ChannelConfig, 0, len(groupChannels))
			for _, ch := range groupChannels {
				if ChannelSkipReason(policy, ch) == "" &&
					!ch.ExcludedFromPublic &&
					ch.LastProbedAt != nil &&
					ch.LastStatus != "skipped" &&
					ch.LastStatus != "pending" &&
					(policy.TargetModel == "" || ch.LastProbedModel == policy.TargetModel) {
					active = append(active, ch)
				}
			}
			if len(active) == 0 {
				continue
			}

			groupTotalW := 0
			groupHealthyW := 0
			healthy := make([]model.ChannelConfig, 0, len(active))
			for _, ch := range active {
				w := ch.Weight
				if w <= 0 {
					w = 1
				}
				groupTotalW += w
				if ch.LastStatus == "healthy" {
					groupHealthyW += w
					healthy = append(healthy, ch)
				}
			}
			totalActiveW += groupTotalW
			totalHealthyW += groupHealthyW

			healthyRatio := 0.0
			if groupTotalW > 0 {
				healthyRatio = float64(groupHealthyW) / float64(groupTotalW)
			}

			pool := active
			if healthyRatio >= line.HealthyWeightThreshold && len(healthy) > 0 {
				pool = healthy
			}

			modelDTO, err := a.buildGroupModelSummary(ctx, policy, pool, healthyRatio, line)
			if err != nil {
				return nil, err
			}
			modelsDTO = append(modelsDTO, modelDTO)
		}

		healthyWeightRatio := 0.0
		if totalActiveW > 0 {
			healthyWeightRatio = float64(totalHealthyW) / float64(totalActiveW)
		}

		overallScore := 0.0
		reasoningRate := 0.0
		consistencyRate := 0.0
		latestCheck := ""

		if len(modelsDTO) > 0 {
			for _, m := range modelsDTO {
				overallScore += m.Score
				reasoningRate += m.ReasoningIntegrityRate
				consistencyRate += m.ModelConsistencyRate
				if m.LastCheckedAt != "" && (latestCheck == "" || m.LastCheckedAt > latestCheck) {
					latestCheck = m.LastCheckedAt
				}
			}
			n := float64(len(modelsDTO))
			overallScore = roundFloat1(overallScore / n)
			reasoningRate = roundFloat1(reasoningRate / n)
			consistencyRate = roundFloat1(consistencyRate / n)
		}

		out = append(out, PublicVirtualLineDTO{
			ID:                     line.ID,
			Slug:                   line.Slug,
			Name:                   line.Name,
			Tagline:                line.Tagline,
			Description:            line.Description,
			Badge:                  line.Badge,
			Status:                 resolveLineStatus(healthyWeightRatio, overallScore, line.HealthyWeightThreshold, line.HealthyScoreThreshold),
			OverallScore:           overallScore,
			HealthyWeightRatio:     roundFloat2(healthyWeightRatio),
			ReasoningIntegrityRate: reasoningRate,
			ModelConsistencyRate:   consistencyRate,
			LastCheckedAt:          latestCheck,
			Models:                 modelsDTO,
		})
	}

	return out, nil
}

func (a *AggregatorService) buildGroupModelSummary(
	ctx context.Context,
	policy model.Sub2GroupPolicy,
	pool []model.ChannelConfig,
	healthyRatio float64,
	line model.VirtualLine,
) (PublicModelSummaryDTO, error) {
	poolIDs := make([]uint, 0, len(pool))
	poolWeight := 0.0
	for _, ch := range pool {
		poolIDs = append(poolIDs, ch.ID)
		w := float64(ch.Weight)
		if w <= 0 {
			w = 1
		}
		poolWeight += w
	}
	if poolWeight == 0 {
		poolWeight = 1
	}

	weighted := func(fn func(model.ChannelConfig) float64) float64 {
		sum := 0.0
		for _, ch := range pool {
			w := float64(ch.Weight)
			if w <= 0 {
				w = 1
			}
			sum += fn(ch) * w
		}
		return roundFloat1(sum / poolWeight)
	}

	score := weighted(func(c model.ChannelConfig) float64 { return c.LastScore })
	meta := weighted(func(c model.ChannelConfig) float64 { return c.LastMetaScore })
	logic := weighted(func(c model.ChannelConfig) float64 { return c.LastLogicScore })
	avgReasoning := int(weighted(func(c model.ChannelConfig) float64 { return float64(c.AvgReasoningTokens) }))
	modelMatch := weighted(func(c model.ChannelConfig) float64 { return c.ModelMatchRate })

	// Filter strictly by requested_model = policy.TargetModel so changing target model never mixes old results!
	// P1-11: Project only columns needed for timeline/trend computation (skip heavy snapshot_json/error_message on 240 rows).
	var candyRuns []model.ProbeRun
	if err := a.db.WithContext(ctx).
		Select("id", "run_uid", "channel_id", "suite", "cycle_id", "trigger_type", "verdict", "total_score", "reasoning_tokens", "red_flags_json", "created_at").
		Where("channel_id IN ? AND suite = ? AND requested_model = ?", poolIDs, "candy", policy.TargetModel).
		Order("created_at DESC").
		Limit(360).
		Find(&candyRuns).Error; err != nil {
		return PublicModelSummaryDTO{}, err
	}
	var pandaRuns []model.ProbeRun
	if err := a.db.WithContext(ctx).
		Select("id", "run_uid", "channel_id", "suite", "cycle_id", "trigger_type", "verdict", "total_score", "panda_score", "reasoning_tokens", "red_flags_json", "snapshot_json", "created_at").
		Where("channel_id IN ? AND suite = ? AND requested_model = ? AND review_status IN ?", poolIDs, "panda", policy.TargetModel, publicApprovedReviewStatuses).
		Order("created_at DESC").
		Limit(120).
		Find(&pandaRuns).Error; err != nil {
		return PublicModelSummaryDTO{}, err
	}

	// Fetch the single latest valid Panda score per channel via MAX(id) GROUP BY channel_id
	// so every channel with a valid historical sample is included regardless of channel count or infra_error bursts.
	var validPandaScores []struct {
		ChannelID  uint
		PandaScore float64
	}
	latestIDSubquery := a.db.WithContext(ctx).
		Model(&model.ProbeRun{}).
		Select("MAX(id)").
		Where("channel_id IN ? AND suite = ? AND requested_model = ? AND verdict != ? AND review_status IN ?", poolIDs, "panda", policy.TargetModel, "infra_error", publicApprovedReviewStatuses).
		Group("channel_id")

	if err := a.db.WithContext(ctx).
		Model(&model.ProbeRun{}).
		Select("channel_id, panda_score").
		Where("id IN (?)", latestIDSubquery).
		Find(&validPandaScores).Error; err != nil {
		return PublicModelSummaryDTO{}, err
	}

	latestValidPandaByCh := make(map[uint]float64, len(validPandaScores))
	for _, r := range validPandaScores {
		latestValidPandaByCh[r.ChannelID] = r.PandaScore
	}
	panda := 0.0
	if len(latestValidPandaByCh) > 0 {
		pandaSum := 0.0
		pandaWeight := 0.0
		for _, ch := range pool {
			if sc, ok := latestValidPandaByCh[ch.ID]; ok {
				w := float64(ch.Weight)
				if w <= 0 {
					w = 1
				}
				pandaSum += sc * w
				pandaWeight += w
			}
		}
		if pandaWeight > 0 {
			panda = roundFloat1(pandaSum / pandaWeight)
		}
	}

	reverseRuns(candyRuns)
	reverseRuns(pandaRuns)

	// Load approved artworks from the last 24h (capped for payload safety); fall back to latest 3 when 24h has fewer.
	cutoff24h := time.Now().UTC().Add(-publicArtworkWindow)
	var artworks []model.PandaArtwork
	if err := a.db.WithContext(ctx).
		Where("channel_id IN ? AND model = ? AND review_status IN ? AND created_at >= ?", poolIDs, policy.TargetModel, publicApprovedReviewStatuses, cutoff24h).
		Order("created_at DESC").
		Limit(publicArtworkMaxCount).
		Find(&artworks).Error; err != nil {
		return PublicModelSummaryDTO{}, err
	}
	pandaSamplesWindow := "24h"
	if len(artworks) < publicArtworkFallbackCount {
		var fallbackArtworks []model.PandaArtwork
		if err := a.db.WithContext(ctx).
			Where("channel_id IN ? AND model = ? AND review_status IN ?", poolIDs, policy.TargetModel, publicApprovedReviewStatuses).
			Order("created_at DESC").
			Limit(publicArtworkFallbackCount).
			Find(&fallbackArtworks).Error; err != nil {
			return PublicModelSummaryDTO{}, err
		}
		if len(fallbackArtworks) > len(artworks) {
			artworks = fallbackArtworks
			pandaSamplesWindow = "recent"
		}
	}

	sampleIDSet := make(map[string]struct{}, len(artworks)+len(pandaRuns))
	pandaSamples := make([]PublicPandaSampleDTO, 0, len(artworks))
	for idx, art := range artworks {
		sampleIDSet[art.RunUID] = struct{}{}
		label := "历史样本"
		if idx == 0 {
			label = "最新样本"
		}
		pandaSamples = append(pandaSamples, buildPublicPandaSampleDTO(art, a.location, label, idx < publicArtworkInlineSVGCount))
	}

	// Also mark all approved pandaRuns that have persisted approved artworks so clicking any historical SVG timeline dot can open the modal.
	if len(pandaRuns) > 0 {
		runUIDs := make([]string, 0, len(pandaRuns))
		for _, r := range pandaRuns {
			if _, ok := sampleIDSet[r.RunUID]; !ok && r.RunUID != "" {
				runUIDs = append(runUIDs, r.RunUID)
			}
		}
		if len(runUIDs) > 0 {
			var existingUIDs []string
			if err := a.db.WithContext(ctx).
				Model(&model.PandaArtwork{}).
				Where("run_uid IN ? AND channel_id IN ? AND model = ? AND review_status IN ?", runUIDs, poolIDs, policy.TargetModel, publicApprovedReviewStatuses).
				Pluck("run_uid", &existingUIDs).Error; err != nil {
				return PublicModelSummaryDTO{}, err
			}
			for _, uid := range existingUIDs {
				sampleIDSet[uid] = struct{}{}
			}
		}
	}

	var candyRoundWindow time.Duration
	if NormalizeCandyPacingMode(policy.CandyPacingMode) == "stagger" &&
		(policy.ScheduleMode == "interval" || policy.ScheduleMode == "window") {
		_, estCycleMin, _ := CandyScheduleStats(policy, len(pool))
		if estCycleMin < 5 {
			estCycleMin = 5
		}
		// Include a small 2m execution/jitter grace; distinct-channel check still starts a new round immediately when any channel cycles back.
		candyRoundWindow = time.Duration(estCycleMin)*time.Minute + 2*time.Minute
	}

	candyTimeline, candyPass := rollupSuiteTimelineWithWindow(candyRuns, a.location, nil, line, 30, candyRoundWindow)
	pandaTimeline, pandaPass := rollupSuiteTimelineWithWindow(pandaRuns, a.location, sampleIDSet, line, 30, 0)

	merged := make([]model.ProbeRun, 0, len(candyRuns)+len(pandaRuns))
	merged = append(merged, candyRuns...)
	merged = append(merged, pandaRuns...)
	sort.Slice(merged, func(i, j int) bool {
		return merged[i].CreatedAt.Before(merged[j].CreatedAt)
	})
	reasoningValidCount := 0
	reasoningOKCount := 0
	for _, r := range merged {
		if r.Verdict == "infra_error" {
			continue
		}
		reasoningValidCount++
		flags := ParseStringSliceJSON(r.RedFlagsJSON)
		if !sliceContains(flags, "reasoning_tokens_zero") && !sliceContains(flags, "reasoning_tokens_low") {
			reasoningOKCount++
		}
	}
	trend := rollupTrendPointsWithWindow(merged, a.location, 24, candyRoundWindow)

	recentAvg := score
	if len(trend) > 0 {
		start := len(trend) - 5
		if start < 0 {
			start = 0
		}
		sum := 0.0
		for _, pt := range trend[start:] {
			sum += pt.Score
		}
		recentAvg = roundFloat1(sum / float64(len(trend[start:])))
	}

	reasoningIntegrityRate := 0.0
	if reasoningValidCount > 0 {
		reasoningIntegrityRate = roundFloat1(float64(reasoningOKCount) / float64(reasoningValidCount) * 100)
	}

	var latestCandy *PublicCandySampleDTO
	if len(candyRuns) > 0 {
		latestRun := candyRuns[len(candyRuns)-1]
		// P1-11: Load heavy snapshot_json only for the single latest candy run.
		if latestRun.SnapshotJSON == "" && latestRun.ID > 0 {
			var snapRow struct{ SnapshotJSON string }
			if err := a.db.WithContext(ctx).Model(&model.ProbeRun{}).
				Select("snapshot_json").
				Where("id = ?", latestRun.ID).
				First(&snapRow).Error; err == nil {
				latestRun.SnapshotJSON = snapRow.SnapshotJSON
			}
		}
		latestCandy = extractPublicCandySample(latestRun, a.location)
	}

	candyRate := 0.0
	if len(candyTimeline) > 0 {
		candyRate = roundFloat1(float64(candyPass) / float64(len(candyTimeline)) * 100)
	}
	pandaRate := 0.0
	if len(pandaTimeline) > 0 {
		pandaRate = roundFloat1(float64(pandaPass) / float64(len(pandaTimeline)) * 100)
	}

	lastCheckedAt := ""
	lastCheckedFull := "-"
	if len(merged) > 0 {
		ts := merged[len(merged)-1].CreatedAt
		lastCheckedAt = ts.Format(time.RFC3339)
		lastCheckedFull = ts.In(a.location).Format("2006/01/02 15:04:05")
	}

	return PublicModelSummaryDTO{
		Model:                  policy.TargetModel,
		APIMode:                policy.APIMode,
		ReasoningEffort:        policy.ReasoningEffort,
		Status:                 resolveLineStatus(healthyRatio, score, line.HealthyWeightThreshold, line.HealthyScoreThreshold),
		Score:                  score,
		RecentAvgScore:         recentAvg,
		Breakdown:              PublicBreakdownDTO{Meta: meta, Logic: logic, Panda: panda, Tool: 0},
		ReasoningIntegrityRate: reasoningIntegrityRate,
		ModelConsistencyRate:   modelMatch,
		LogicPassRate:          candyRate,
		PandaPassRate:          pandaRate,
		AvgReasoningTokens:     avgReasoning,
		ScheduleSummary:        formatScheduleDesc(policy, len(pool)),
		PandaScheduleSummary:   formatPandaScheduleDesc(policy),
		LastCheckedAt:          lastCheckedAt,
		LastCheckedFullTime:    lastCheckedFull,
		QualityTrend24:         trend,
		CandyPassCount:         candyPass,
		CandyTotalCount:        len(candyTimeline),
		CandyTimeline60:        candyTimeline,
		PandaPassCount:         pandaPass,
		PandaTotalCount:        len(pandaTimeline),
		PandaFailCount:         len(pandaTimeline) - pandaPass,
		PandaTimeline60:        pandaTimeline,
		PandaSamples:           pandaSamples,
		PandaSamplesWindow:     pandaSamplesWindow,
		LatestCandySample:      latestCandy,
	}, nil
}

func buildPublicPandaSampleDTO(
	art model.PandaArtwork,
	loc *time.Location,
	label string,
	inlineSVG bool,
) PublicPandaSampleDTO {
	tLocal := art.CreatedAt.In(loc)
	var checks []probe.PandaCheckItem
	_ = json.Unmarshal([]byte(art.ChecksJSON), &checks)
	safeJudgeReason := sanitizePublicText(art.JudgeReason)
	safeSVG := ""
	if inlineSVG {
		safeSVG = art.SanitizedSVG
		if probe.ContainsKnownSecret(safeSVG) {
			safeSVG = probe.ScrubSecrets(safeSVG)
		}
	}
	return PublicPandaSampleDTO{
		ID:               art.RunUID,
		Label:            label,
		CreatedAt:        art.CreatedAt.Format(time.RFC3339),
		TimeShort:        tLocal.Format("15:04"),
		FullTime:         tLocal.Format("2006/01/02 15:04:05"),
		Model:            art.Model,
		Passed:           art.Passed,
		Score:            art.Score,
		Title:            sanitizePublicText(art.SceneTitle),
		Subtitle:         sanitizePublicText(art.SceneSubtitle),
		RequiredProps:    sanitizePublicText(art.RequiredProps),
		ReasoningTokens:  art.ReasoningTokens,
		OutputTokens:     art.OutputTokens,
		SVGElementsCount: art.SVGElementsCount,
		SanitizedSVG:     safeSVG,
		JudgeUsed:        art.JudgeUsed,
		JudgeModel:       art.JudgeModel,
		JudgeReason:      safeJudgeReason,
		StatusReason:     deriveArtworkStatusReason(art, checks),
		Checks:           sanitizePublicChecks(checks),
	}
}

// GetPublicArtwork loads a single sanitized artwork by public line slug and run_uid, enforcing the
// exact same public line visibility, source enablement, channel exclusion, and target-model rules as BuildPublicLines.
func (a *AggregatorService) GetPublicArtwork(ctx context.Context, slug, runUID string) (*PublicPandaSampleDTO, error) {
	cleanSlug := strings.TrimSpace(slug)
	cleanUID := strings.TrimSpace(runUID)
	if cleanSlug == "" || cleanUID == "" {
		return nil, ErrPublicArtworkNotFound
	}

	var line model.VirtualLine
	if err := a.db.WithContext(ctx).
		Where("slug = ? AND visible_to_public = ?", cleanSlug, true).
		First(&line).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrPublicArtworkNotFound
		}
		return nil, err
	}

	var sources []model.Sub2Source
	if err := a.db.WithContext(ctx).Where("enabled = ?", true).Find(&sources).Error; err != nil {
		return nil, err
	}
	enabledSources := make(map[uint]bool, len(sources))
	for _, s := range sources {
		enabledSources[s.ID] = true
	}

	var bindings []model.VirtualLineBinding
	if err := a.db.WithContext(ctx).
		Where("virtual_line_id = ? AND include_in_public = ?", line.ID, true).
		Order("id ASC").
		Find(&bindings).Error; err != nil {
		return nil, err
	}
	if len(bindings) == 0 {
		return nil, ErrPublicArtworkNotFound
	}

	var policies []model.Sub2GroupPolicy
	if err := a.db.WithContext(ctx).Order("id ASC").Find(&policies).Error; err != nil {
		return nil, err
	}
	var channels []model.ChannelConfig
	if err := a.db.WithContext(ctx).Order("id ASC").Find(&channels).Error; err != nil {
		return nil, err
	}

	policyByID := make(map[uint]model.Sub2GroupPolicy, len(policies))
	policyByGroup := make(map[int64]model.Sub2GroupPolicy, len(policies))
	for _, p := range policies {
		policyByID[p.ID] = p
		if prev, exists := policyByGroup[p.Sub2GroupID]; exists && prev.SourceID != p.SourceID {
			continue
		}
		policyByGroup[p.Sub2GroupID] = p
	}
	channelsByGroupKey := make(map[string][]model.ChannelConfig)
	for _, ch := range channels {
		if enabledSources[ch.SourceID] {
			k := fmt.Sprintf("%d:%d", ch.SourceID, ch.Sub2GroupID)
			channelsByGroupKey[k] = append(channelsByGroupKey[k], ch)
		}
	}

	// Collect allowed (channelID -> allowed targetModels) across the line's active public pools.
	allowedModelsByCh := make(map[uint]map[string]bool)
	for _, b := range bindings {
		var (
			policy model.Sub2GroupPolicy
			ok     bool
		)
		if b.PolicyID > 0 {
			policy, ok = policyByID[b.PolicyID]
		} else {
			policy, ok = policyByGroup[b.Sub2GroupID]
		}
		if !ok || !enabledSources[policy.SourceID] || strings.EqualFold(policy.Sub2Status, "removed") {
			continue
		}
		groupChannels := channelsByGroupKey[fmt.Sprintf("%d:%d", policy.SourceID, policy.Sub2GroupID)]
		active := make([]model.ChannelConfig, 0, len(groupChannels))
		for _, ch := range groupChannels {
			if ChannelSkipReason(policy, ch) == "" &&
				!ch.ExcludedFromPublic &&
				ch.LastProbedAt != nil &&
				ch.LastStatus != "skipped" &&
				ch.LastStatus != "pending" &&
				(policy.TargetModel == "" || ch.LastProbedModel == policy.TargetModel) {
				active = append(active, ch)
			}
		}
		if len(active) == 0 {
			continue
		}

		groupTotalW := 0
		groupHealthyW := 0
		healthy := make([]model.ChannelConfig, 0, len(active))
		for _, ch := range active {
			w := ch.Weight
			if w <= 0 {
				w = 1
			}
			groupTotalW += w
			if ch.LastStatus == "healthy" {
				groupHealthyW += w
				healthy = append(healthy, ch)
			}
		}
		healthyRatio := 0.0
		if groupTotalW > 0 {
			healthyRatio = float64(groupHealthyW) / float64(groupTotalW)
		}
		pool := active
		if healthyRatio >= line.HealthyWeightThreshold && len(healthy) > 0 {
			pool = healthy
		}
		for _, ch := range pool {
			if allowedModelsByCh[ch.ID] == nil {
				allowedModelsByCh[ch.ID] = make(map[string]bool)
			}
			allowedModelsByCh[ch.ID][policy.TargetModel] = true
		}
	}

	if len(allowedModelsByCh) == 0 {
		return nil, ErrPublicArtworkNotFound
	}

	var art model.PandaArtwork
	if err := a.db.WithContext(ctx).
		Where("run_uid = ? AND review_status IN ?", cleanUID, publicApprovedReviewStatuses).
		First(&art).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrPublicArtworkNotFound
		}
		return nil, err
	}

	allowedModels, chAllowed := allowedModelsByCh[art.ChannelID]
	if !chAllowed || (!allowedModels[art.Model] && !allowedModels[""]) {
		return nil, ErrPublicArtworkNotFound
	}

	dto := buildPublicPandaSampleDTO(art, a.location, "历史样本", true)
	return &dto, nil
}

// extractPublicCandySample strictly uses predefined safe copy (NEVER leaks raw upstream HTTP errors or URLs).
func extractPublicCandySample(run model.ProbeRun, loc *time.Location) *PublicCandySampleDTO {
	var snap struct {
		Candy struct {
			Seed         string         `json:"seed"`
			Prompt       string         `json:"prompt"`
			ExpectedJSON map[string]int `json:"expected_json"`
			ActualJSON   map[string]int `json:"actual_json"`
		} `json:"candy"`
	}
	if err := json.Unmarshal([]byte(run.SnapshotJSON), &snap); err != nil || snap.Candy.Seed == "" {
		return nil
	}
	tLocal := run.CreatedAt.In(loc)
	safeNote := "动态约束推理核验通过，四轮推导与程序标准答案精确一致。"
	if run.Verdict == "infra_error" {
		safeNote = "本次抽检遭遇临时网络波动，未计入模型降智判定。"
	} else if run.Verdict != "pass" {
		safeNote = "本次抽检存在逻辑偏差或思考深度不足，系统持续追踪观测中。"
	}
	// R1-B02: Whitelist public ActualJSON strictly to ExpectedJSON keys so unexpected upstream keys can never leak secrets.
	var safeActual map[string]int
	if len(snap.Candy.ActualJSON) > 0 {
		safeActual = make(map[string]int, len(snap.Candy.ExpectedJSON))
		for k := range snap.Candy.ExpectedJSON {
			if v, ok := snap.Candy.ActualJSON[k]; ok {
				safeActual[k] = v
			}
		}
	}
	return &PublicCandySampleDTO{
		Seed:            snap.Candy.Seed,
		TimeLabel:       tLocal.Format("15:04"),
		FullTime:        tLocal.Format("2006/01/02 15:04:05"),
		Prompt:          snap.Candy.Prompt,
		ExpectedJSON:    snap.Candy.ExpectedJSON,
		ActualJSON:      safeActual,
		ReasoningTokens: run.ReasoningTokens,
		Passed:          run.Verdict == "pass",
		Note:            safeNote,
	}
}

func sanitizePublicText(raw string) string {
	s := probe.ScrubSecrets(strings.TrimSpace(raw))
	if strings.Contains(s, "http://") || strings.Contains(s, "https://") {
		return "已完成脱敏安全核验"
	}
	return s
}

// deriveArtworkStatusReason inspects actual verification check outcomes so a visually-passed
// artwork that failed meta/reasoning is accurately explained rather than blamed on the vision judge (R1-M08).
func deriveArtworkStatusReason(art model.PandaArtwork, checks []probe.PandaCheckItem) string {
	if art.Passed {
		if art.JudgeUsed {
			return fmt.Sprintf("视觉裁判通过 (%.1f分)", art.Score)
		}
		return fmt.Sprintf("%d 个矢量组件通过（未启视觉裁判）", art.SVGElementsCount)
	}
	judgeFailed := false
	metaFailed := false
	infraFailed := false
	for _, c := range checks {
		if c.Passed {
			continue
		}
		switch {
		case strings.Contains(c.Label, "独立视觉裁判核验"):
			judgeFailed = true
		case strings.Contains(c.Label, "视觉裁判") || strings.Contains(c.Label, "渲染"):
			infraFailed = true
		case strings.Contains(c.Label, "思考链") || strings.Contains(c.Label, "指纹"):
			metaFailed = true
		}
	}
	switch {
	case judgeFailed:
		return fmt.Sprintf("视觉裁判未通过 (%.1f分)", art.Score)
	case infraFailed:
		return "视觉裁判暂不可用或已跳过"
	case metaFailed:
		return fmt.Sprintf("思考链或模型指纹未达标 (%.1f分)", art.Score)
	case art.JudgeUsed:
		return fmt.Sprintf("综合评分未达满血标准 (%.1f分)", art.Score)
	default:
		return "结构或综合核验未通过"
	}
}

func sanitizePublicChecks(checks []probe.PandaCheckItem) []probe.PandaCheckItem {
	out := make([]probe.PandaCheckItem, 0, len(checks))
	for _, ch := range checks {
		out = append(out, probe.PandaCheckItem{
			Label:  ch.Label,
			Passed: ch.Passed,
			Detail: sanitizePublicText(ch.Detail),
		})
	}
	return out
}

func summarizePublicRun(r model.ProbeRun) string {
	if r.Suite == "candy" {
		switch r.Verdict {
		case "pass":
			return "动态随机糖果约束题 4 轮推导精确命中 · 思考链完整"
		case "infra_error":
			return "本次探测遭遇临时网络波动（不计入降智）"
		default:
			return "动态糖果推理出现偏差或思考深度不足"
		}
	}
	var snap struct {
		Panda struct {
			JudgeUsed bool `json:"judge_used"`
		} `json:"panda"`
	}
	_ = json.Unmarshal([]byte(r.SnapshotJSON), &snap)
	switch r.Verdict {
	case "pass":
		if snap.Panda.JudgeUsed {
			return "动态 SVG 结构与独立视觉裁判双重通过"
		}
		return "动态 SVG 结构与思考链核验通过（未启用视觉裁判）"
	case "infra_error":
		return "本次创作探测遭遇网络或裁判超时"
	default:
		return "动态 SVG 创作未达结构或视觉评分标准"
	}
}

func verdictToDotStatus(verdict string) string {
	switch verdict {
	case "pass":
		return "pass"
	case "infra_error":
		return "error"
	default:
		return "fail"
	}
}

func resolveLineStatus(healthyRatio, score, weightThreshold, scoreThreshold float64) string {
	if healthyRatio >= weightThreshold && score >= scoreThreshold {
		return "healthy"
	}
	if healthyRatio >= 0.4 && score >= 65 {
		return "degraded"
	}
	return "unhealthy"
}

const publicRollupWindow = 3 * time.Minute

type runCluster struct {
	start         time.Time
	end           time.Time
	suite         string
	cycleID       string
	cycleIDs      map[string]bool
	channelIDs    map[uint]bool
	triggerType   string
	staggerMerged bool
	items         []model.ProbeRun
}

// clusterProbeRuns groups runs by exact CycleID (even when interleaved by manual spot-checks, R1-H03),
// keeps manual runs isolated, and falls back to the 3-minute window for legacy CycleID=="" rows.
func clusterProbeRuns(runs []model.ProbeRun) []runCluster {
	return clusterProbeRunsWithWindow(runs, 0)
}

// clusterProbeRunsWithWindow extends clusterProbeRuns so that when candyRoundWindow > 0 (stagger mode),
// scheduled candy runs from distinct upstream channels within one scheduling round merge into a single
// cluster, while keeping manual spot-checks isolated.
func clusterProbeRunsWithWindow(runs []model.ProbeRun, candyRoundWindow time.Duration) []runCluster {
	clusters := make([]runCluster, 0, len(runs))
	byCycleIdx := make(map[string]int)
	activeCandyRoundIdx := -1

	newCluster := func(r model.ProbeRun) runCluster {
		cl := runCluster{
			start:       r.CreatedAt,
			end:         r.CreatedAt,
			suite:       r.Suite,
			cycleID:     r.CycleID,
			triggerType: r.TriggerType,
			items:       []model.ProbeRun{r},
		}
		if r.CycleID != "" {
			cl.cycleIDs = map[string]bool{r.CycleID: true}
		}
		if r.ChannelID > 0 {
			cl.channelIDs = map[uint]bool{r.ChannelID: true}
		}
		return cl
	}

	appendToCluster := func(idx int, r model.ProbeRun, staggerMerge bool) {
		cl := &clusters[idx]
		cl.items = append(cl.items, r)
		if r.CreatedAt.After(cl.end) {
			cl.end = r.CreatedAt
		}
		if staggerMerge {
			cl.staggerMerged = true
		}
		if r.CycleID != "" {
			if cl.cycleIDs == nil {
				cl.cycleIDs = make(map[string]bool)
			}
			cl.cycleIDs[r.CycleID] = true
			byCycleIdx[r.CycleID] = idx
		}
		if r.ChannelID > 0 {
			if cl.channelIDs == nil {
				cl.channelIDs = make(map[uint]bool)
			}
			cl.channelIDs[r.ChannelID] = true
		}
	}

	for _, r := range runs {
		if r.TriggerType == "manual" {
			clusters = append(clusters, newCluster(r))
			continue
		}

		// In stagger mode, merge scheduled candy runs from distinct channels within one full interval round.
		if candyRoundWindow > 0 && r.Suite == "candy" {
			if r.CycleID != "" {
				if idx, ok := byCycleIdx[r.CycleID]; ok {
					appendToCluster(idx, r, clusters[idx].staggerMerged)
					continue
				}
			}
			if activeCandyRoundIdx >= 0 {
				cl := &clusters[activeCandyRoundIdx]
				sameRoundWindow := r.CreatedAt.Sub(cl.start) < candyRoundWindow
				distinctChannel := r.ChannelID == 0 || !cl.channelIDs[r.ChannelID]
				if sameRoundWindow && distinctChannel {
					appendToCluster(activeCandyRoundIdx, r, true)
					continue
				}
			}
			idx := len(clusters)
			clusters = append(clusters, newCluster(r))
			activeCandyRoundIdx = idx
			if r.CycleID != "" {
				byCycleIdx[r.CycleID] = idx
			}
			continue
		}

		if r.CycleID != "" {
			if idx, ok := byCycleIdx[r.CycleID]; ok {
				appendToCluster(idx, r, false)
				continue
			}
			idx := len(clusters)
			clusters = append(clusters, newCluster(r))
			byCycleIdx[r.CycleID] = idx
			continue
		}
		// Legacy historical run without CycleID: merge into last non-manual legacy cluster within 3m.
		mergedLegacy := false
		for i := len(clusters) - 1; i >= 0; i-- {
			cl := &clusters[i]
			if cl.triggerType == "manual" || cl.cycleID != "" || cl.suite != r.Suite {
				continue
			}
			if r.CreatedAt.Sub(cl.start) <= publicRollupWindow {
				appendToCluster(i, r, false)
				mergedLegacy = true
			}
			break
		}
		if !mergedLegacy {
			clusters = append(clusters, newCluster(r))
		}
	}
	sort.SliceStable(clusters, func(i, j int) bool {
		return clusters[i].start.Before(clusters[j].start)
	})
	return clusters
}

// rollupSuiteTimeline merges runs belonging to the same scheduled CycleID (or legacy 3-minute window)
// into a single public timeline dot while keeping staggered runs and manual runs distinct.
func rollupSuiteTimeline(
	runs []model.ProbeRun,
	loc *time.Location,
	sampleIDSet map[string]struct{},
	line model.VirtualLine,
	maxPoints int,
) ([]PublicSuiteCheckDTO, int) {
	return rollupSuiteTimelineWithWindow(runs, loc, sampleIDSet, line, maxPoints, 0)
}

func rollupSuiteTimelineWithWindow(
	runs []model.ProbeRun,
	loc *time.Location,
	sampleIDSet map[string]struct{},
	line model.VirtualLine,
	maxPoints int,
	candyRoundWindow time.Duration,
) ([]PublicSuiteCheckDTO, int) {
	if len(runs) == 0 {
		return []PublicSuiteCheckDTO{}, 0
	}

	clusters := clusterProbeRunsWithWindow(runs, candyRoundWindow)

	if maxPoints > 0 && len(clusters) > maxPoints {
		clusters = clusters[len(clusters)-maxPoints:]
	}

	weightThreshold := line.HealthyWeightThreshold
	if weightThreshold <= 0 || weightThreshold > 1 {
		weightThreshold = 0.70
	}
	scoreThreshold := line.HealthyScoreThreshold
	if scoreThreshold <= 0 {
		scoreThreshold = 85
	}

	out := make([]PublicSuiteCheckDTO, 0, len(clusters))
	passCount := 0
	for _, cl := range clusters {
		if len(cl.items) == 1 {
			r := cl.items[0]
			st := verdictToDotStatus(r.Verdict)
			if st == "pass" {
				passCount++
			}
			tLocal := r.CreatedAt.In(loc)
			sampleID := ""
			if sampleIDSet != nil {
				if _, ok := sampleIDSet[r.RunUID]; ok {
					sampleID = r.RunUID
				}
			}
			out = append(out, PublicSuiteCheckDTO{
				ID:              r.RunUID,
				TimeLabel:       tLocal.Format("15:04"),
				FullTime:        tLocal.Format("2006/01/02 15:04:05"),
				Status:          st,
				Score:           r.TotalScore,
				ReasoningTokens: r.ReasoningTokens,
				Summary:         summarizePublicRun(r),
				SampleID:        sampleID,
			})
			continue
		}

		// Multi-run batch or staggered round -> aggregate cleanly into 1 dot.
		var (
			validCnt     int
			passedCnt    int
			infraCnt     int
			scoreSum     float64
			reasoningSum int
			sampleID     string
		)
		latest := cl.items[len(cl.items)-1]
		for _, r := range cl.items {
			if sampleIDSet != nil {
				if _, ok := sampleIDSet[r.RunUID]; ok {
					sampleID = r.RunUID
				}
			}
			if r.Verdict == "infra_error" {
				infraCnt++
				continue
			}
			validCnt++
			if r.Verdict == "pass" {
				passedCnt++
			}
			scoreSum += r.TotalScore
			reasoningSum += r.ReasoningTokens
		}

		st := "error"
		avgScore := 0.0
		avgReason := 0
		if validCnt > 0 {
			avgScore = roundFloat1(scoreSum / float64(validCnt))
			avgReason = int(float64(reasoningSum) / float64(validCnt))
			passRatio := float64(passedCnt) / float64(validCnt)
			if passRatio >= weightThreshold && avgScore >= scoreThreshold {
				st = "pass"
				passCount++
			} else {
				st = "fail"
			}
		}

		// P0-06: Strictly desensitized public rollup copy — NEVER expose exact upstream channel counts.
		tLocal := cl.start.In(loc)
		endLocal := cl.end.In(loc)
		isStaggerRound := cl.staggerMerged && cl.end.Sub(cl.start) > publicRollupWindow
		var summary string
		if isStaggerRound {
			spanLabel := fmt.Sprintf("%s–%s", tLocal.Format("15:04"), endLocal.Format("15:04"))
			if validCnt == 0 {
				summary = fmt.Sprintf("本轮错峰抽检（%s）遭遇临时网络波动（不计入降智）", spanLabel)
			} else if infraCnt > 0 {
				summary = fmt.Sprintf("本轮错峰多节点汇总（%s）· 有效通过率 %.0f%% · 均分 %.1f（含部分网络波动）",
					spanLabel, float64(passedCnt)/float64(validCnt)*100, avgScore)
			} else {
				summary = fmt.Sprintf("本轮错峰多节点汇总（%s）· 通过率 %.0f%% · 均分 %.1f · 平均思考 %d tok",
					spanLabel, float64(passedCnt)/float64(validCnt)*100, avgScore, avgReason)
			}
		} else {
			if validCnt == 0 {
				summary = "同批次并发抽检遭遇临时网络波动（不计入降智）"
			} else if infraCnt > 0 {
				summary = fmt.Sprintf("同批次多节点并发汇总 · 有效通过率 %.0f%% · 均分 %.1f（含部分网络波动）",
					float64(passedCnt)/float64(validCnt)*100, avgScore)
			} else {
				summary = fmt.Sprintf("同批次多节点并发汇总 · 通过率 %.0f%% · 均分 %.1f · 平均思考 %d tok",
					float64(passedCnt)/float64(validCnt)*100, avgScore, avgReason)
			}
		}

		out = append(out, PublicSuiteCheckDTO{
			ID:              latest.RunUID,
			TimeLabel:       tLocal.Format("15:04"),
			FullTime:        tLocal.Format("2006/01/02 15:04:05"),
			Status:          st,
			Score:           avgScore,
			ReasoningTokens: avgReason,
			Summary:         summary,
			SampleID:        sampleID,
		})
	}
	return out, passCount
}

func rollupTrendPoints(merged []model.ProbeRun, loc *time.Location, maxPoints int) []PublicQualityTrendPoint {
	return rollupTrendPointsWithWindow(merged, loc, maxPoints, 0)
}

func rollupTrendPointsWithWindow(merged []model.ProbeRun, loc *time.Location, maxPoints int, candyRoundWindow time.Duration) []PublicQualityTrendPoint {
	valid := make([]model.ProbeRun, 0, len(merged))
	for _, r := range merged {
		if r.Verdict == "infra_error" {
			continue
		}
		valid = append(valid, r)
	}
	if len(valid) == 0 {
		return []PublicQualityTrendPoint{}
	}
	// R1-H03: Reuse the exact same CycleID & stagger-round clustering for trend points as for timelines.
	clusters := clusterProbeRunsWithWindow(valid, candyRoundWindow)
	if maxPoints > 0 && len(clusters) > maxPoints {
		clusters = clusters[len(clusters)-maxPoints:]
	}
	trend := make([]PublicQualityTrendPoint, 0, len(clusters))
	for _, cl := range clusters {
		scoreSum := 0.0
		reasoningSum := 0
		for _, r := range cl.items {
			scoreSum += r.TotalScore
			reasoningSum += r.ReasoningTokens
		}
		n := float64(len(cl.items))
		trend = append(trend, PublicQualityTrendPoint{
			Time:            cl.start.In(loc).Format("15:04"),
			Score:           roundFloat1(scoreSum / n),
			ReasoningTokens: int(float64(reasoningSum) / n),
		})
	}
	return trend
}

func formatScheduleDesc(p model.Sub2GroupPolicy, poolSize int) string {
	if !p.Enabled {
		return "自动定时探测已暂停（保留历史与手动抽检）"
	}
	staggerNote := ""
	if NormalizeCandyPacingMode(p.CandyPacingMode) == "stagger" &&
		(p.ScheduleMode == "interval" || p.ScheduleMode == "window") &&
		poolSize > 1 {
		// P0-06: Do not disclose exact upstream channel counts on public pages.
		staggerNote = "（组内多节点均匀错峰）"
	}
	switch p.ScheduleMode {
	case "interval":
		if p.IntervalMinutes >= 60 && p.IntervalMinutes%60 == 0 {
			return fmt.Sprintf("每 %d 小时/轮%s", p.IntervalMinutes/60, staggerNote)
		}
		return fmt.Sprintf("每 %d 分钟/轮%s", p.IntervalMinutes, staggerNote)
	case "window":
		return fmt.Sprintf("%s–%s · 每 %d 分钟/轮%s", p.WindowStart, p.WindowEnd, p.IntervalMinutes, staggerNote)
	default:
		return fmt.Sprintf("每日定时 %s 自动执行", strings.Join(ParseStringSliceJSON(p.FixedTimesJSON), " / "))
	}
}

func formatPandaScheduleDesc(p model.Sub2GroupPolicy) string {
	if !p.Enabled {
		return "自动定时探测已暂停（保留历史作品样本）"
	}
	if !p.EnablePandaProbe {
		return "已暂停 SVG 创作核验"
	}
	cadence := fmt.Sprintf("每 %d 分钟", p.PandaIntervalMinutes)
	if p.PandaIntervalMinutes >= 60 && p.PandaIntervalMinutes%60 == 0 {
		cadence = fmt.Sprintf("每 %d 小时", p.PandaIntervalMinutes/60)
	}
	if p.ScheduleMode == "fixed_times" {
		return fmt.Sprintf("按定时点（最短间隔 %s）生成动态 SVG 创作样本", cadence)
	}
	return fmt.Sprintf("%s生成动态 SVG 创作样本", cadence)
}

func reverseRuns(runs []model.ProbeRun) {
	for i, j := 0, len(runs)-1; i < j; i, j = i+1, j-1 {
		runs[i], runs[j] = runs[j], runs[i]
	}
}

func roundFloat2(v float64) float64 {
	return float64(int(v*100+0.5)) / 100
}
