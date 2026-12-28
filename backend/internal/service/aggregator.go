package service

import (
	"context"
	"encoding/json"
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

type AggregatorService struct {
	db       *gorm.DB
	location *time.Location

	cacheMu          sync.RWMutex
	publicCache      []PublicVirtualLineDTO
	publicCacheUntil time.Time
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

func (a *AggregatorService) InvalidateCache() {
	a.cacheMu.Lock()
	a.publicCache = nil
	a.publicCacheUntil = time.Time{}
	a.cacheMu.Unlock()
}

func (a *AggregatorService) BuildPublicLines(ctx context.Context, includeHidden bool) ([]PublicVirtualLineDTO, error) {
	if !includeHidden {
		a.cacheMu.RLock()
		if a.publicCache != nil && time.Now().Before(a.publicCacheUntil) {
			cached := a.publicCache
			a.cacheMu.RUnlock()
			return cached, nil
		}
		a.cacheMu.RUnlock()
	}

	var lines []model.VirtualLine
	q := a.db.WithContext(ctx).Order("display_order ASC, id ASC")
	if !includeHidden {
		q = q.Where("visible_to_public = ?", true)
	}
	if err := q.Find(&lines).Error; err != nil {
		return nil, err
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

	var bindings []model.VirtualLineBinding
	if err := a.db.WithContext(ctx).Find(&bindings).Error; err != nil {
		return nil, err
	}
	var policies []model.Sub2GroupPolicy
	if err := a.db.WithContext(ctx).Order("id ASC").Find(&policies).Error; err != nil {
		return nil, err
	}
	var channels []model.ChannelConfig
	if err := a.db.WithContext(ctx).Find(&channels).Error; err != nil {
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
			// Include ONLY active probed channels with real probe results that were NOT excluded from public aggregation.
			active := make([]model.ChannelConfig, 0, len(groupChannels))
			for _, ch := range groupChannels {
				if ChannelSkipReason(policy, ch) == "" &&
					!ch.ExcludedFromPublic &&
					ch.LastProbedAt != nil &&
					ch.LastStatus != "skipped" &&
					ch.LastStatus != "pending" {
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

	if !includeHidden {
		a.cacheMu.Lock()
		a.publicCache = out
		a.publicCacheUntil = time.Now().Add(10 * time.Second)
		a.cacheMu.Unlock()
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
	// Query a generous raw window so short-window batch rollup still yields up to 30 distinct timeline buckets.
	var candyRuns []model.ProbeRun
	if err := a.db.WithContext(ctx).
		Where("channel_id IN ? AND suite = ? AND requested_model = ?", poolIDs, "candy", policy.TargetModel).
		Order("created_at DESC").
		Limit(240).
		Find(&candyRuns).Error; err != nil {
		return PublicModelSummaryDTO{}, err
	}
	var pandaRuns []model.ProbeRun
	if err := a.db.WithContext(ctx).
		Where("channel_id IN ? AND suite = ? AND requested_model = ?", poolIDs, "panda", policy.TargetModel).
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
		Where("channel_id IN ? AND suite = ? AND requested_model = ? AND verdict != ?", poolIDs, "panda", policy.TargetModel, "infra_error").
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

	// Load latest 3 artworks for active pool & current model.
	var artworks []model.PandaArtwork
	if err := a.db.WithContext(ctx).
		Where("channel_id IN ? AND model = ?", poolIDs, policy.TargetModel).
		Order("created_at DESC").
		Limit(3).
		Find(&artworks).Error; err != nil {
		return PublicModelSummaryDTO{}, err
	}
	sampleIDSet := make(map[string]struct{}, len(artworks))
	pandaSamples := make([]PublicPandaSampleDTO, 0, len(artworks))
	for idx, art := range artworks {
		sampleIDSet[art.RunUID] = struct{}{}
		tLocal := art.CreatedAt.In(a.location)
		var checks []probe.PandaCheckItem
		_ = json.Unmarshal([]byte(art.ChecksJSON), &checks)
		label := "历史样本"
		if idx == 0 {
			label = "最新样本"
		}
		pandaSamples = append(pandaSamples, PublicPandaSampleDTO{
			ID:               art.RunUID,
			Label:            label,
			CreatedAt:        art.CreatedAt.Format(time.RFC3339),
			TimeShort:        tLocal.Format("15:04"),
			FullTime:         tLocal.Format("2006/01/02 15:04:05"),
			Model:            art.Model,
			Passed:           art.Passed,
			Score:            art.Score,
			Title:            art.SceneTitle,
			Subtitle:         art.SceneSubtitle,
			RequiredProps:    art.RequiredProps,
			ReasoningTokens:  art.ReasoningTokens,
			OutputTokens:     art.OutputTokens,
			SVGElementsCount: art.SVGElementsCount,
			SanitizedSVG:     art.SanitizedSVG,
			JudgeUsed:        art.JudgeUsed,
			JudgeModel:       art.JudgeModel,
			JudgeReason:      art.JudgeReason,
			Checks:           sanitizePublicChecks(checks),
		})
	}

	candyTimeline, candyPass := rollupSuiteTimeline(candyRuns, a.location, nil, line, 30)
	pandaTimeline, pandaPass := rollupSuiteTimeline(pandaRuns, a.location, sampleIDSet, line, 30)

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
	trend := rollupTrendPoints(merged, a.location, 24)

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
		latestCandy = extractPublicCandySample(candyRuns[len(candyRuns)-1], a.location)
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
		LatestCandySample:      latestCandy,
	}, nil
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
	return &PublicCandySampleDTO{
		Seed:            snap.Candy.Seed,
		TimeLabel:       tLocal.Format("15:04"),
		FullTime:        tLocal.Format("2006/01/02 15:04:05"),
		Prompt:          snap.Candy.Prompt,
		ExpectedJSON:    snap.Candy.ExpectedJSON,
		ActualJSON:      snap.Candy.ActualJSON,
		ReasoningTokens: run.ReasoningTokens,
		Passed:          run.Verdict == "pass",
		Note:            safeNote,
	}
}

func sanitizePublicChecks(checks []probe.PandaCheckItem) []probe.PandaCheckItem {
	out := make([]probe.PandaCheckItem, 0, len(checks))
	for _, ch := range checks {
		detail := ch.Detail
		if strings.Contains(detail, "http://") || strings.Contains(detail, "https://") || strings.Contains(detail, "sk-") {
			detail = "已完成脱敏安全核验"
		}
		out = append(out, probe.PandaCheckItem{
			Label:  ch.Label,
			Passed: ch.Passed,
			Detail: detail,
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

// rollupSuiteTimeline merges runs fired within the same short batch window (3 minutes)
// into a single public timeline dot so simultaneous multi-channel bursts or fixed-time rounds
// never flood the public timeline with duplicate timestamps, while staggered runs stay distinct.
func rollupSuiteTimeline(
	runs []model.ProbeRun,
	loc *time.Location,
	sampleIDSet map[string]struct{},
	line model.VirtualLine,
	maxPoints int,
) ([]PublicSuiteCheckDTO, int) {
	if len(runs) == 0 {
		return []PublicSuiteCheckDTO{}, 0
	}

	type cluster struct {
		start time.Time
		items []model.ProbeRun
	}
	clusters := make([]cluster, 0, len(runs))
	for _, r := range runs {
		if len(clusters) == 0 || r.CreatedAt.Sub(clusters[len(clusters)-1].start) > publicRollupWindow {
			clusters = append(clusters, cluster{start: r.CreatedAt, items: []model.ProbeRun{r}})
		} else {
			last := &clusters[len(clusters)-1]
			last.items = append(last.items, r)
		}
	}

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

		// Multi-run burst inside the same batch window -> aggregate cleanly into 1 dot.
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

		summary := fmt.Sprintf("同批次 %d 个上游汇总：%d/%d 通过 · 均分 %.1f · 平均思考 %d tok",
			len(cl.items), passedCnt, len(cl.items), avgScore, avgReason)
		if validCnt == 0 {
			summary = fmt.Sprintf("同批次 %d 个上游均遭遇网络或上游异常（不归类为降智）", infraCnt)
		} else if infraCnt > 0 {
			summary = fmt.Sprintf("同批次 %d 个上游汇总：%d 通过 / %d 有效（%d 异常）· 均分 %.1f",
				len(cl.items), passedCnt, validCnt, infraCnt, avgScore)
		}

		tLocal := cl.start.In(loc)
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
	type bucket struct {
		start        time.Time
		scoreSum     float64
		reasoningSum int
		count        int
	}
	buckets := make([]bucket, 0, len(merged))
	for _, r := range merged {
		if r.Verdict == "infra_error" {
			continue
		}
		if len(buckets) == 0 || r.CreatedAt.Sub(buckets[len(buckets)-1].start) > publicRollupWindow {
			buckets = append(buckets, bucket{
				start:        r.CreatedAt,
				scoreSum:     r.TotalScore,
				reasoningSum: r.ReasoningTokens,
				count:        1,
			})
		} else {
			last := &buckets[len(buckets)-1]
			last.scoreSum += r.TotalScore
			last.reasoningSum += r.ReasoningTokens
			last.count++
		}
	}
	if maxPoints > 0 && len(buckets) > maxPoints {
		buckets = buckets[len(buckets)-maxPoints:]
	}
	trend := make([]PublicQualityTrendPoint, 0, len(buckets))
	for _, b := range buckets {
		trend = append(trend, PublicQualityTrendPoint{
			Time:            b.start.In(loc).Format("15:04"),
			Score:           roundFloat1(b.scoreSum / float64(b.count)),
			ReasoningTokens: int(float64(b.reasoningSum) / float64(b.count)),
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
		pace := CandyEffectivePace(p, poolSize)
		paceMin := int((pace + 30*time.Second) / time.Minute)
		if paceMin < 1 {
			paceMin = 1
		}
		staggerNote = fmt.Sprintf("（组内 %d 上游错峰 · 约每 %d 分钟 1 次）", poolSize, paceMin)
	}
	switch p.ScheduleMode {
	case "interval":
		if p.IntervalMinutes >= 60 && p.IntervalMinutes%60 == 0 {
			return fmt.Sprintf("每 %d 小时/上游%s", p.IntervalMinutes/60, staggerNote)
		}
		return fmt.Sprintf("每 %d 分钟/上游%s", p.IntervalMinutes, staggerNote)
	case "window":
		return fmt.Sprintf("%s–%s · 每 %d 分钟/上游%s", p.WindowStart, p.WindowEnd, p.IntervalMinutes, staggerNote)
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
