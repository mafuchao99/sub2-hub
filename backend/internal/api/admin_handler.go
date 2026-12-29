package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"sub2-hub/internal/config"
	"sub2-hub/internal/crypto"
	"sub2-hub/internal/db"
	"sub2-hub/internal/model"
	"sub2-hub/internal/probe"
	"sub2-hub/internal/service"
	"sub2-hub/internal/sub2"
)

type manualProbeJob struct {
	JobID           string     `json:"jobId"`
	ChannelID       uint       `json:"channelId"`
	Suite           string     `json:"suite"`
	SVGPromptID     uint       `json:"svgPromptId,omitempty"`
	SVGPromptTitle  string     `json:"svgPromptTitle,omitempty"`
	Status          string     `json:"status"` // "running" | "done" | "error"
	HTTPStatus      int        `json:"httpStatus,omitempty"`
	RunUID          string     `json:"runUid,omitempty"`
	Verdict         string     `json:"verdict,omitempty"`
	TotalScore      float64    `json:"totalScore,omitempty"`
	ReasoningTokens int        `json:"reasoningTokens,omitempty"`
	ResponseModel   string     `json:"responseModel,omitempty"`
	ErrorMessage    string     `json:"errorMessage,omitempty"`
	StartedAt       time.Time  `json:"startedAt"`
	FinishedAt      *time.Time `json:"finishedAt,omitempty"`
}

type AdminHandler struct {
	cfg        *config.Config
	db         *gorm.DB
	cipher     *crypto.Cipher
	reader     sub2.Reader
	syncSvc    *service.SyncService
	runner     *service.ProbeRunner
	aggregator *service.AggregatorService

	appCtx    context.Context
	bgWG      *sync.WaitGroup
	bgMu      sync.Mutex
	bgClosing bool

	jobsMu            sync.Mutex
	manualJobs        map[string]*manualProbeJob
	activeByChanSuite map[string]string // "channelID:suite" -> jobID
	activeByAccount   map[string]string // "sourceID:sub2AccountID" -> jobID
	activeJobCount    int
}

func NewAdminHandler(
	cfg *config.Config,
	db *gorm.DB,
	cipher *crypto.Cipher,
	reader sub2.Reader,
	syncSvc *service.SyncService,
	runner *service.ProbeRunner,
	aggregator *service.AggregatorService,
) *AdminHandler {
	return &AdminHandler{
		cfg:               cfg,
		db:                db,
		cipher:            cipher,
		reader:            reader,
		syncSvc:           syncSvc,
		runner:            runner,
		aggregator:        aggregator,
		appCtx:            context.Background(),
		manualJobs:        make(map[string]*manualProbeJob),
		activeByChanSuite: make(map[string]string),
		activeByAccount:   make(map[string]string),
	}
}

// SetLifecycle binds async manual probe goroutines to the server's shutdown context & WaitGroup (P1-20).
func (h *AdminHandler) SetLifecycle(ctx context.Context, wg *sync.WaitGroup) {
	h.bgMu.Lock()
	if ctx != nil {
		h.appCtx = ctx
	}
	h.bgWG = wg
	h.bgClosing = false
	h.bgMu.Unlock()
}

// StopBackgroundAdmission atomically prevents any new async manual probe from calling bgWG.Add(1)
// so main.go can safely run bgWG.Wait() concurrently with srv.Shutdown without a WaitGroup race (R2-M05).
func (h *AdminHandler) StopBackgroundAdmission() {
	h.bgMu.Lock()
	h.bgClosing = true
	h.bgMu.Unlock()
}

// PingOwnDB verifies connectivity to sub2-hub's own database for /readyz (P1-22).
func (h *AdminHandler) PingOwnDB(ctx context.Context) error {
	if h.db == nil {
		return errors.New("database handle is nil")
	}
	sqlDB, err := h.db.DB()
	if err != nil {
		return err
	}
	return sqlDB.PingContext(ctx)
}

func (h *AdminHandler) GetOverview(c *gin.Context) {
	ctx := c.Request.Context()

	var sources []model.Sub2Source
	if err := h.db.WithContext(ctx).Order("id ASC").Find(&sources).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	sourceDTOs := make([]gin.H, 0, len(sources))
	sourceNameByID := make(map[uint]string, len(sources))
	for _, s := range sources {
		sourceNameByID[s.ID] = s.Name
		dsnMasked := ""
		if dsn, err := h.cipher.Decrypt(s.ReadonlyPGDSNEnc); err == nil && dsn != "" {
			dsnMasked = maskPGDSN(dsn)
		}
		sourceDTOs = append(sourceDTOs, gin.H{
			"id":                  s.ID,
			"name":                s.Name,
			"baseUrl":             s.BaseURL,
			"readonlyPgDsnMasked": dsnMasked,
			"readonlyPgConnected": s.ReadonlyPGDSNEnc != "" && s.LastSyncError == "",
			"enabled":             s.Enabled,
			"syncedGroups":        s.SyncedGroups,
			"syncedAccounts":      s.SyncedAccounts,
			"lastSyncError":       s.LastSyncError,
			"lastSyncedAt":        s.LastSyncedAt,
		})
	}

	var policies []model.Sub2GroupPolicy
	if err := h.db.WithContext(ctx).Order("sub2_group_id ASC, id ASC").Find(&policies).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	var channels []model.ChannelConfig
	if err := h.db.WithContext(ctx).Order("sub2_group_id ASC, sub2_account_id ASC").Find(&channels).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	channelsByGroup := make(map[string][]gin.H)
	eligibleCountByGroup := make(map[string]int)
	policyMap := make(map[string]model.Sub2GroupPolicy, len(policies))
	for _, p := range policies {
		policyMap[fmt.Sprintf("%d:%d", p.SourceID, p.Sub2GroupID)] = p
	}
	for _, ch := range channels {
		// Hide soft-deleted / removed accounts from active management lists while preserving historical probe_runs.
		if strings.EqualFold(ch.Sub2Status, "removed") {
			continue
		}
		gk := fmt.Sprintf("%d:%d", ch.SourceID, ch.Sub2GroupID)
		p, ok := policyMap[gk]
		if !ok || strings.EqualFold(p.Sub2Status, "removed") {
			continue
		}
		chSub2Status := strings.ToLower(strings.TrimSpace(ch.Sub2Status))
		if chSub2Status == "" {
			chSub2Status = "active"
		}
		skipReason := service.ChannelSkipReason(p, ch)
		if skipReason == "" {
			eligibleCountByGroup[gk]++
		}
		channelsByGroup[gk] = append(channelsByGroup[gk], gin.H{
			"id":                 ch.ID,
			"sub2AccountId":      ch.Sub2AccountID,
			"groupId":            ch.Sub2GroupID,
			"name":               ch.Name,
			"accountType":        ch.AccountType,
			"baseUrl":            ch.BaseURLDisplay,
			"proxyLabel":         ch.ProxyLabel,
			"modelMappingHint":   ch.ModelMappingHint,
			"sub2Status":         chSub2Status,
			"sub2Schedulable":    ch.Sub2Schedulable,
			"weight":             ch.Weight,
			"probeEnabled":       ch.ProbeEnabled,
			"excludedFromPublic": ch.ExcludedFromPublic,
			"skipReason":         skipReason,
			"lastStatus":         ch.LastStatus,
			"lastScore":          ch.LastScore,
			"breakdown": gin.H{
				"meta":  ch.LastMetaScore,
				"logic": ch.LastLogicScore,
				"panda": ch.LastPandaScore,
				"tool":  ch.LastToolScore,
			},
			"avgReasoningTokens": ch.AvgReasoningTokens,
			"avgTtftMs":          ch.AvgTtftMs,
			"modelMatchRate":     ch.ModelMatchRate,
			"lastProbedAt":       ch.LastProbedAt,
			"redFlags":           service.ParseStringSliceJSON(ch.RedFlagsJSON),
		})
	}

	groupDTOs := make([]gin.H, 0, len(policies))
	for _, p := range policies {
		// Hide groups deleted from sub2api so they never clutter management or enterprise line aggregation.
		if strings.EqualFold(p.Sub2Status, "removed") {
			continue
		}
		gk := fmt.Sprintf("%d:%d", p.SourceID, p.Sub2GroupID)
		chs := channelsByGroup[gk]
		if chs == nil {
			chs = []gin.H{}
		}
		pSub2Status := strings.ToLower(strings.TrimSpace(p.Sub2Status))
		if pSub2Status == "" {
			pSub2Status = "active"
		}
		effPace, estCycleMin, paceClamped := service.CandyScheduleStats(p, eligibleCountByGroup[gk])
		groupDTOs = append(groupDTOs, gin.H{
			"id":           p.ID,
			"sourceId":     p.SourceID,
			"sourceName":   sourceNameByID[p.SourceID],
			"sub2GroupId":  p.Sub2GroupID,
			"groupName":    p.GroupName,
			"displayAlias": p.DisplayAlias,
			"platform":     p.Platform,
			"sub2Status":   pSub2Status,
			"enabled":      p.Enabled,
			"probeConfig": gin.H{
				"targetModel":           p.TargetModel,
				"apiMode":               p.APIMode,
				"reasoningEffort":       p.ReasoningEffort,
				"minReasoningTokens":    p.MinReasoningTokens,
				"scheduleMode":          p.ScheduleMode,
				"intervalMinutes":       p.IntervalMinutes,
				"windowStart":           p.WindowStart,
				"windowEnd":             p.WindowEnd,
				"fixedTimes":            service.ParseStringSliceJSON(p.FixedTimesJSON),
				"candyPacingMode":       service.NormalizeCandyPacingMode(p.CandyPacingMode),
				"effectivePaceSeconds":  int(effPace.Seconds()),
				"estimatedCycleMinutes": estCycleMin,
				"paceClamped":           paceClamped,
				"enablePandaProbe":      p.EnablePandaProbe,
				"pandaIntervalMinutes":  p.PandaIntervalMinutes,
				"pandaSampleMode":       service.NormalizePandaSampleMode(p.PandaSampleMode),
				"pandaCustomTheme":      p.PandaCustomTheme,
				"filterRules": gin.H{
					"onlyApiKey":       p.OnlyAPIKey,
					"onlySchedulable":  p.OnlySchedulable,
					"newChannelPolicy": p.NewChannelPolicy,
					"excludeKeywords":  service.ParseStringSliceJSON(p.ExcludeKeywordsJSON),
				},
			},
			"channels": chs,
		})
	}

	// Resolve lowest-ID legacy owner per sub2_group_id identically to aggregator.go so admin UI and public summary never disagree.
	legacyOwnerByGroup := make(map[int64]uint, len(policies))
	for _, p := range policies {
		if prevID, exists := legacyOwnerByGroup[p.Sub2GroupID]; !exists || p.ID < prevID {
			legacyOwnerByGroup[p.Sub2GroupID] = p.ID
		}
	}

	var vlines []model.VirtualLine
	if err := h.db.WithContext(ctx).Order("display_order ASC, id ASC").Find(&vlines).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load virtual lines"})
		return
	}
	var bindings []model.VirtualLineBinding
	if err := h.db.WithContext(ctx).Order("id ASC").Find(&bindings).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load virtual line bindings"})
		return
	}
	bindingsByLine := make(map[uint][]gin.H)
	for _, b := range bindings {
		resolvedPolicyID := b.PolicyID
		if resolvedPolicyID == 0 {
			resolvedPolicyID = legacyOwnerByGroup[b.Sub2GroupID]
		}
		bindingsByLine[b.VirtualLineID] = append(bindingsByLine[b.VirtualLineID], gin.H{
			"policyId":        resolvedPolicyID,
			"sub2GroupId":     b.Sub2GroupID,
			"weight":          b.Weight,
			"includeInPublic": b.IncludeInPublic,
		})
	}
	vlineDTOs := make([]gin.H, 0, len(vlines))
	for _, l := range vlines {
		bs := bindingsByLine[l.ID]
		if bs == nil {
			bs = []gin.H{}
		}
		vlineDTOs = append(vlineDTOs, gin.H{
			"id":                     l.ID,
			"slug":                   l.Slug,
			"name":                   l.Name,
			"tagline":                l.Tagline,
			"description":            l.Description,
			"badge":                  l.Badge,
			"visibleToPublic":        l.VisibleToPublic,
			"healthyWeightThreshold": l.HealthyWeightThreshold,
			"healthyScoreThreshold":  l.HealthyScoreThreshold,
			"newapiRouteLineId":      l.NewAPIRouteLineID,
			"bindings":               bs,
		})
	}

	publicSummaries, pubErr := h.aggregator.BuildPublicLines(ctx, true)
	if pubErr != nil {
		log.Printf("[admin overview] build public summaries error: %v", pubErr)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to build public summaries"})
		return
	}

	// Query candy and panda runs separately so high-frequency candy runs never push low-frequency panda SVG runs out of view.
	var candyRuns []model.ProbeRun
	if err := h.db.WithContext(ctx).Where("suite = ?", "candy").Order("created_at DESC").Limit(60).Find(&candyRuns).Error; err != nil {
		log.Printf("[admin overview] query candy runs error: %v", err)
	}
	var pandaRuns []model.ProbeRun
	if err := h.db.WithContext(ctx).Where("suite = ?", "panda").Order("created_at DESC").Limit(50).Find(&pandaRuns).Error; err != nil {
		log.Printf("[admin overview] query panda runs error: %v", err)
	}
	runs := make([]model.ProbeRun, 0, len(candyRuns)+len(pandaRuns))
	runs = append(runs, candyRuns...)
	runs = append(runs, pandaRuns...)
	sort.Slice(runs, func(i, j int) bool {
		return runs[i].CreatedAt.After(runs[j].CreatedAt)
	})

	pandaRunUIDs := make([]string, 0, len(pandaRuns))
	for _, r := range pandaRuns {
		pandaRunUIDs = append(pandaRunUIDs, r.RunUID)
	}
	artworkUIDSet := make(map[string]bool, len(pandaRunUIDs))
	artworkLookupOK := true
	if len(pandaRunUIDs) > 0 {
		var uids []string
		if err := h.db.WithContext(ctx).Model(&model.PandaArtwork{}).
			Where("run_uid IN ?", pandaRunUIDs).
			Pluck("run_uid", &uids).Error; err != nil {
			log.Printf("[admin overview] query panda artwork uids failed: %v", err)
			artworkLookupOK = false
		} else {
			for _, uid := range uids {
				artworkUIDSet[uid] = true
			}
		}
		var captureUIDs []string
		if err := h.db.WithContext(ctx).Model(&model.ProbeArtifact{}).
			Where("run_uid IN ?", pandaRunUIDs).
			Pluck("run_uid", &captureUIDs).Error; err != nil {
			log.Printf("[admin overview] query probe artifact uids failed: %v", err)
		} else {
			for _, uid := range captureUIDs {
				artworkUIDSet[uid] = true
			}
		}
	}

	runDTOs := make([]gin.H, 0, len(runs))
	for _, r := range runs {
		var snapshot any
		_ = json.Unmarshal([]byte(r.SnapshotJSON), &snapshot)
		dto := gin.H{
			"id":              r.RunUID,
			"channelId":       r.ChannelID,
			"sub2AccountId":   r.Sub2AccountID,
			"channelName":     r.ChannelName,
			"sub2GroupId":     r.Sub2GroupID,
			"groupName":       r.GroupName,
			"baseUrl":         r.BaseURLDisplay,
			"suite":           r.Suite,
			"model":           r.RequestedModel,
			"effectiveModel":  r.EffectiveModel,
			"responseModel":   r.ResponseModel,
			"apiMode":         r.APIMode,
			"reasoningEffort": r.ReasoningEffort,
			"verdict":         r.Verdict,
			"totalScore":      r.TotalScore,
			"breakdown": gin.H{
				"meta":  r.MetaScore,
				"logic": r.LogicScore,
				"panda": r.PandaScore,
				"tool":  r.ToolScore,
			},
			"reasoningTokens": r.ReasoningTokens,
			"inputTokens":     r.InputTokens,
			"outputTokens":    r.OutputTokens,
			"ttftMs":          r.TtftMs,
			"firstTokenMs":    r.FirstTokenMs,
			"totalMs":         r.TotalMs,
			"httpStatus":      r.HTTPStatus,
			"redFlags":        service.ParseStringSliceJSON(r.RedFlagsJSON),
			"errorMessage":    r.ErrorMessage,
			"promptId":        r.PromptID,
			"promptTitle":     r.PromptTitle,
			"reviewGroupId":   r.ReviewGroupID,
			"attemptNo":       r.AttemptNo,
			"parentRunUid":    r.ParentRunUID,
			"reviewStatus":    r.ReviewStatus,
			"reviewReason":    r.ReviewReason,
			"reviewedAt":      r.ReviewedAt,
			"snapshot":        snapshot,
			"createdAt":       r.CreatedAt,
		}
		if r.Suite == "panda" && artworkLookupOK {
			dto["hasArtwork"] = artworkUIDSet[r.RunUID]
		}
		runDTOs = append(runDTOs, dto)
	}

	judgeDTO, judgeErr := h.getVisionJudgeDTO(ctx)
	if judgeErr != nil {
		log.Printf("[admin overview] load vision judge config failed: %v", judgeErr)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load vision judge configuration"})
		return
	}
	svgPromptsDTO, promptsErr := h.getSVGPromptsDTO(ctx)
	if promptsErr != nil {
		log.Printf("[admin overview] load svg prompts failed: %v", promptsErr)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load svg prompts configuration"})
		return
	}
	pendingSvgReviewCount, pendingErr := h.countPendingSVGReviewGroups(ctx)
	if pendingErr != nil {
		log.Printf("[admin overview] count pending svg reviews failed: %v", pendingErr)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load pending svg review count"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"sources":               sourceDTOs,
		"groups":                groupDTOs,
		"virtualLines":          vlineDTOs,
		"publicSummaries":       publicSummaries,
		"probeRuns":             runDTOs,
		"visionJudge":           judgeDTO,
		"svgPrompts":            svgPromptsDTO,
		"pendingSvgReviewCount": pendingSvgReviewCount,
	})
}

func (h *AdminHandler) UpsertSource(c *gin.Context) {
	var req struct {
		ID            uint   `json:"id"`
		Name          string `json:"name" binding:"required"`
		BaseURL       string `json:"baseUrl"`
		ReadonlyPGDSN string `json:"readonlyPgDsn"`
		Enabled       *bool  `json:"enabled"`
		CreateOnly    bool   `json:"createOnly"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	reqName := strings.TrimSpace(req.Name)
	if reqName == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "source name is required"})
		return
	}
	newDSN := strings.TrimSpace(req.ReadonlyPGDSN)
	// R2-M04: Enforce createOnly contract strictly on the backend (reject existing ID or empty DSN).
	if req.CreateOnly {
		if req.ID > 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "createOnly cannot be combined with an existing source id"})
			return
		}
		if newDSN == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "readonlyPgDsn is required when creating a new source"})
			return
		}
	}

	var src model.Sub2Source
	if req.ID > 0 {
		if err := h.db.WithContext(c.Request.Context()).First(&src, req.ID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				c.JSON(http.StatusNotFound, gin.H{"error": "source not found"})
				return
			}
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to query source"})
			return
		}
	} else {
		findErr := h.db.WithContext(c.Request.Context()).Where("name = ?", reqName).First(&src).Error
		if findErr != nil && !errors.Is(findErr, gorm.ErrRecordNotFound) {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to query source by name"})
			return
		}
		// R1-H06 / R2-M04: Explicit createOnly mode rejects duplicate names with 409 instead of silently overwriting.
		if req.CreateOnly && findErr == nil && src.ID > 0 {
			c.JSON(http.StatusConflict, gin.H{"error": fmt.Sprintf("source %q already exists", reqName)})
			return
		}
	}

	// R1-H06: Share per-source lock with SyncService when modifying an existing source to prevent DSN/sync races.
	if src.ID > 0 && h.syncSvc != nil {
		unlock := h.syncSvc.LockSource(src.ID)
		defer unlock()
		// Re-read after acquiring lock to ensure we compare against latest stored DSN.
		if err := h.db.WithContext(c.Request.Context()).First(&src, src.ID).Error; err != nil {
			c.JSON(http.StatusNotFound, gin.H{"error": "source not found"})
			return
		}
	}

	var oldDSN string
	if src.ID > 0 && src.ReadonlyPGDSNEnc != "" {
		oldDSN, _ = h.cipher.Decrypt(src.ReadonlyPGDSNEnc)
	}

	src.Name = reqName
	src.BaseURL = strings.TrimSpace(req.BaseURL)
	if req.Enabled != nil {
		src.Enabled = *req.Enabled
	} else if src.ID == 0 {
		src.Enabled = true
	}
	if newDSN != "" {
		enc, err := h.cipher.Encrypt(newDSN)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "encrypt dsn failed"})
			return
		}
		src.ReadonlyPGDSNEnc = enc
	}

	var saveErr error
	if req.CreateOnly {
		saveErr = h.db.WithContext(c.Request.Context()).Create(&src).Error
	} else {
		saveErr = h.db.WithContext(c.Request.Context()).Save(&src).Error
	}
	if saveErr != nil {
		if req.CreateOnly && isUniqueConstraintErr(saveErr) {
			c.JSON(http.StatusConflict, gin.H{"error": fmt.Sprintf("source %q already exists", reqName)})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": saveErr.Error()})
		return
	}
	// P1-14: Evict old readonly pool ONLY after the updated source record is durably saved.
	if newDSN != "" && oldDSN != "" && oldDSN != newDSN {
		h.reader.EvictDSN(oldDSN)
	}
	h.aggregator.InvalidateCache()
	c.JSON(http.StatusOK, gin.H{"id": src.ID, "name": src.Name})
}

func (h *AdminHandler) TestSource(c *gin.Context) {
	id, err := parseUintParam(c, "id")
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid source id"})
		return
	}
	var src model.Sub2Source
	if err := h.db.WithContext(c.Request.Context()).First(&src, id).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "source not found"})
		return
	}
	dsn, err := h.cipher.Decrypt(src.ReadonlyPGDSNEnc)
	if err != nil || strings.TrimSpace(dsn) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "readonly postgres DSN not configured"})
		return
	}
	if err := h.reader.Ping(c.Request.Context(), dsn); err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"ok": false, "error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func (h *AdminHandler) SyncSource(c *gin.Context) {
	id, err := parseUintParam(c, "id")
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid source id"})
		return
	}
	res, err := h.syncSvc.SyncSource(c.Request.Context(), id)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
		return
	}
	h.aggregator.InvalidateCache()
	c.JSON(http.StatusOK, res)
}

func (h *AdminHandler) UpdateGroupPolicy(c *gin.Context) {
	id, err := parseUintParam(c, "id")
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid group policy id"})
		return
	}
	var policy model.Sub2GroupPolicy
	if err := h.db.WithContext(c.Request.Context()).First(&policy, id).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "group policy not found"})
		return
	}

	var req struct {
		DisplayAlias         *string  `json:"displayAlias"`
		TargetModel          *string  `json:"targetModel"`
		APIMode              *string  `json:"apiMode"`
		ReasoningEffort      *string  `json:"reasoningEffort"`
		MinReasoningTokens   *int     `json:"minReasoningTokens"`
		ScheduleMode         *string  `json:"scheduleMode"`
		IntervalMinutes      *int     `json:"intervalMinutes"`
		WindowStart          *string  `json:"windowStart"`
		WindowEnd            *string  `json:"windowEnd"`
		FixedTimes           []string `json:"fixedTimes"`
		CandyPacingMode      *string  `json:"candyPacingMode"`
		EnablePandaProbe     *bool    `json:"enablePandaProbe"`
		PandaIntervalMinutes *int     `json:"pandaIntervalMinutes"`
		PandaSampleMode      *string  `json:"pandaSampleMode"`
		PandaCustomTheme     *string  `json:"pandaCustomTheme"`
		Enabled              *bool    `json:"enabled"`
		FilterRules          *struct {
			OnlyAPIKey       *bool    `json:"onlyApiKey"`
			OnlySchedulable  *bool    `json:"onlySchedulable"`
			NewChannelPolicy *string  `json:"newChannelPolicy"`
			ExcludeKeywords  []string `json:"excludeKeywords"`
		} `json:"filterRules"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	updates := map[string]any{}
	if req.DisplayAlias != nil && strings.TrimSpace(*req.DisplayAlias) != "" {
		updates["display_alias"] = strings.TrimSpace(*req.DisplayAlias)
	}
	if req.TargetModel != nil && strings.TrimSpace(*req.TargetModel) != "" {
		updates["target_model"] = strings.TrimSpace(*req.TargetModel)
	}
	if req.APIMode != nil {
		m := strings.TrimSpace(*req.APIMode)
		if m != "responses" && m != "chat_completions" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid apiMode (expected responses or chat_completions)"})
			return
		}
		updates["api_mode"] = m
	}
	if req.ReasoningEffort != nil {
		eff := strings.TrimSpace(*req.ReasoningEffort)
		if eff != "none" && eff != "low" && eff != "medium" && eff != "high" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid reasoningEffort (expected none, low, medium, or high)"})
			return
		}
		updates["reasoning_effort"] = eff
	}
	if req.MinReasoningTokens != nil {
		// Cap at 1500 so it remains strictly achievable within Candy's 2048 max_output_tokens budget.
		if *req.MinReasoningTokens < 0 || *req.MinReasoningTokens > 1500 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "minReasoningTokens must be between 0 and 1500"})
			return
		}
		updates["min_reasoning_tokens"] = *req.MinReasoningTokens
	}
	if req.ScheduleMode != nil {
		sm := strings.TrimSpace(*req.ScheduleMode)
		if sm != "interval" && sm != "window" && sm != "fixed_times" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid scheduleMode (expected interval, window, or fixed_times)"})
			return
		}
		updates["schedule_mode"] = sm
	}
	if req.IntervalMinutes != nil {
		if *req.IntervalMinutes < 5 || *req.IntervalMinutes > 1440 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "intervalMinutes must be between 5 and 1440"})
			return
		}
		updates["interval_minutes"] = *req.IntervalMinutes
	}
	if req.WindowStart != nil {
		ws := strings.TrimSpace(*req.WindowStart)
		if !service.ValidateHHMM(ws) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid windowStart format (expected HH:MM)"})
			return
		}
		updates["window_start"] = ws
	}
	if req.WindowEnd != nil {
		we := strings.TrimSpace(*req.WindowEnd)
		if !service.ValidateHHMM(we) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid windowEnd format (expected HH:MM)"})
			return
		}
		updates["window_end"] = we
	}
	if req.FixedTimes != nil {
		for _, t := range req.FixedTimes {
			if !service.ValidateHHMM(t) {
				c.JSON(http.StatusBadRequest, gin.H{"error": "invalid fixedTimes entry: " + t})
				return
			}
		}
		updates["fixed_times_json"] = service.MarshalStringSliceJSON(req.FixedTimes)
	}
	if req.CandyPacingMode != nil {
		mode := strings.ToLower(strings.TrimSpace(*req.CandyPacingMode))
		if mode != "stagger" && mode != "all" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid candyPacingMode (expected stagger or all)"})
			return
		}
		updates["candy_pacing_mode"] = mode
	}
	if req.EnablePandaProbe != nil {
		updates["enable_panda_probe"] = *req.EnablePandaProbe
	}
	if req.PandaIntervalMinutes != nil {
		if *req.PandaIntervalMinutes < 30 || *req.PandaIntervalMinutes > 10080 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "pandaIntervalMinutes must be between 30 and 10080"})
			return
		}
		updates["panda_interval_minutes"] = *req.PandaIntervalMinutes
	}
	if req.PandaSampleMode != nil {
		mode := strings.ToLower(strings.TrimSpace(*req.PandaSampleMode))
		if mode != "rotate" && mode != "all" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid pandaSampleMode (expected rotate or all)"})
			return
		}
		updates["panda_sample_mode"] = mode
	}
	if req.PandaCustomTheme != nil {
		updates["panda_custom_theme"] = strings.TrimSpace(*req.PandaCustomTheme)
	}
	if req.Enabled != nil {
		updates["enabled"] = *req.Enabled
	}
	if req.FilterRules != nil {
		if req.FilterRules.OnlyAPIKey != nil {
			updates["only_api_key"] = *req.FilterRules.OnlyAPIKey
		}
		if req.FilterRules.OnlySchedulable != nil {
			updates["only_schedulable"] = *req.FilterRules.OnlySchedulable
		}
		if req.FilterRules.NewChannelPolicy != nil {
			ncp := strings.TrimSpace(*req.FilterRules.NewChannelPolicy)
			if ncp != "manual" && ncp != "auto" {
				c.JSON(http.StatusBadRequest, gin.H{"error": "invalid newChannelPolicy (expected manual or auto)"})
				return
			}
			updates["new_channel_policy"] = ncp
		}
		if req.FilterRules.ExcludeKeywords != nil {
			updates["exclude_keywords_json"] = service.MarshalStringSliceJSON(req.FilterRules.ExcludeKeywords)
		}
	}

	// Targeted Updates ONLY on user-editable fields so scheduler timestamps are never overwritten!
	// P0-05: When target_model changes, atomically reset stale rolling channel metrics in the same transaction
	// so old model scores never contaminate public display before the new model has been probed.
	if len(updates) > 0 {
		newModel, modelChanged := updates["target_model"].(string)
		modelChanged = modelChanged && newModel != policy.TargetModel

		if err := h.db.WithContext(c.Request.Context()).Transaction(func(tx *gorm.DB) error {
			if err := tx.Model(&policy).Updates(updates).Error; err != nil {
				return err
			}
			if modelChanged {
				if err := tx.Model(&model.ChannelConfig{}).
					Where("source_id = ? AND sub2_group_id = ? AND last_status != ?", policy.SourceID, policy.Sub2GroupID, "skipped").
					Updates(map[string]any{
						"last_status":          "pending",
						"last_score":           0,
						"last_meta_score":      0,
						"last_logic_score":     0,
						"last_panda_score":     0,
						"avg_reasoning_tokens": 0,
						"avg_ttft_ms":          0,
						"model_match_rate":     0,
						"red_flags_json":       "[]",
						"last_probed_model":    newModel,
						"last_probed_at":       nil,
						"last_candy_probed_at": nil,
						"last_panda_probed_at": nil,
					}).Error; err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		h.aggregator.InvalidateCache()
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "id": policy.ID})
}

func (h *AdminHandler) UpdateChannel(c *gin.Context) {
	id, err := parseUintParam(c, "id")
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid channel id"})
		return
	}
	var ch model.ChannelConfig
	if err := h.db.WithContext(c.Request.Context()).First(&ch, id).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "channel not found"})
		return
	}

	var req struct {
		ProbeEnabled       *bool `json:"probeEnabled"`
		ExcludedFromPublic *bool `json:"excludedFromPublic"`
		Weight             *int  `json:"weight"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	updates := map[string]any{}
	if req.ProbeEnabled != nil {
		updates["probe_enabled"] = *req.ProbeEnabled
		if *req.ProbeEnabled && ch.LastStatus == "skipped" {
			updates["last_status"] = "pending"
		}
	}
	if req.ExcludedFromPublic != nil {
		updates["excluded_from_public"] = *req.ExcludedFromPublic
	}
	if req.Weight != nil && *req.Weight >= 1 && *req.Weight <= 1000 {
		updates["weight"] = *req.Weight
	}
	if len(updates) == 0 {
		c.JSON(http.StatusOK, gin.H{"ok": true})
		return
	}
	if err := h.db.WithContext(c.Request.Context()).Model(&ch).Updates(updates).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	h.aggregator.InvalidateCache()
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func (h *AdminHandler) TriggerChannelProbe(c *gin.Context) {
	id, err := parseUintParam(c, "id")
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid channel id"})
		return
	}
	var req struct {
		Suite       string `json:"suite"`
		Force       bool   `json:"force"`
		Async       bool   `json:"async"`
		SVGPromptID uint   `json:"svgPromptId"`
	}
	// P0-03: Reject malformed non-empty JSON bodies with 400 while preserving empty-body default ("candy").
	if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid probe request payload: " + err.Error()})
		return
	}
	suite := strings.TrimSpace(req.Suite)
	if suite == "" {
		suite = "candy"
	}
	if suite != "candy" && suite != "panda" {
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("unsupported probe suite %q", suite)})
		return
	}
	svgPromptTitle := ""
	if req.SVGPromptID > 0 {
		if suite != "panda" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "svgPromptId is only supported for panda suite"})
			return
		}
		var prompt model.SVGPrompt
		if err := h.db.WithContext(c.Request.Context()).First(&prompt, req.SVGPromptID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("指定的 SVG 提示词 #%d 不存在", req.SVGPromptID)})
				return
			}
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load svg prompt"})
			return
		}
		if !prompt.Enabled {
			c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("指定的 SVG 提示词 #%d 已停用", req.SVGPromptID)})
			return
		}
		svgPromptTitle = strings.TrimSpace(prompt.Title)
	}

	if req.Async {
		if h.appCtx.Err() != nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "server is shutting down"})
			return
		}
		var ch model.ChannelConfig
		if err := h.db.WithContext(c.Request.Context()).First(&ch, id).Error; err != nil {
			c.JSON(http.StatusNotFound, gin.H{"error": "channel not found"})
			return
		}

		chanSuiteKey := fmt.Sprintf("%d:%s", id, suite)
		accountKey := fmt.Sprintf("%d:%d", ch.SourceID, ch.Sub2AccountID)
		queueLimit := h.cfg.ManualProbeQueueLimit
		if queueLimit < 1 {
			queueLimit = 16
		}
		now := time.Now().UTC()

		// P0-04: Atomic submission-stage deduplication & bounded queue admission.
		h.jobsMu.Lock()
		h.pruneManualJobsLocked(now)
		if existingID, ok := h.activeByChanSuite[chanSuiteKey]; ok {
			if existing, exists := h.manualJobs[existingID]; exists && existing.Status == "running" {
				snap := *existing
				h.jobsMu.Unlock()
				c.JSON(http.StatusAccepted, gin.H{
					"jobId":          snap.JobID,
					"status":         snap.Status,
					"channelId":      snap.ChannelID,
					"suite":          snap.Suite,
					"svgPromptId":    snap.SVGPromptID,
					"svgPromptTitle": snap.SVGPromptTitle,
					"startedAt":      snap.StartedAt,
					"deduplicated":   true,
				})
				return
			}
		}
		if _, busy := h.activeByAccount[accountKey]; busy {
			h.jobsMu.Unlock()
			c.JSON(http.StatusConflict, gin.H{"error": service.ErrProbeInFlight.Error()})
			return
		}
		if h.activeJobCount >= queueLimit {
			h.jobsMu.Unlock()
			c.JSON(http.StatusTooManyRequests, gin.H{"error": fmt.Sprintf("manual probe queue full (limit=%d); please wait for active probes to finish", queueLimit)})
			return
		}

		jobID := newManualJobID()
		job := &manualProbeJob{
			JobID:          jobID,
			ChannelID:      id,
			Suite:          suite,
			SVGPromptID:    req.SVGPromptID,
			SVGPromptTitle: svgPromptTitle,
			Status:         "running",
			StartedAt:      now,
		}
		h.manualJobs[jobID] = job
		h.activeByChanSuite[chanSuiteKey] = jobID
		h.activeByAccount[accountKey] = jobID
		h.activeJobCount++
		h.jobsMu.Unlock()

		// P1-20 / R2-M05: Atomically verify shutdown gate and call bgWG.Add(1) under bgMu so
		// StopBackgroundAdmission() + bgWG.Wait() in main.go can NEVER race with bgWG.Add(1).
		h.bgMu.Lock()
		if h.bgClosing || h.appCtx.Err() != nil {
			h.bgMu.Unlock()
			h.jobsMu.Lock()
			delete(h.manualJobs, jobID)
			h.releaseActiveManualJobLocked(jobID, chanSuiteKey, accountKey)
			h.jobsMu.Unlock()
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "server is shutting down"})
			return
		}
		bgCtx := h.appCtx
		bgWG := h.bgWG
		if bgWG != nil {
			bgWG.Add(1)
		}
		h.bgMu.Unlock()

		go func() {
			if bgWG != nil {
				defer bgWG.Done()
			}
			defer func() {
				if rec := recover(); rec != nil {
					log.Printf("[admin manual probe] recovered panic job=%s channel=%d suite=%s: %v", jobID, id, suite, rec)
					doneAt := time.Now().UTC()
					h.jobsMu.Lock()
					if j, ok := h.manualJobs[jobID]; ok {
						j.Status = "error"
						j.HTTPStatus = http.StatusInternalServerError
						j.ErrorMessage = "internal panic during manual probe"
						j.FinishedAt = &doneAt
					}
					h.releaseActiveManualJobLocked(jobID, chanSuiteKey, accountKey)
					h.jobsMu.Unlock()
				}
			}()

			run, runErr := h.runner.RunChannelProbeWithMeta(bgCtx, id, suite, req.Force, nil, service.ProbeExecMeta{
				TriggerType: "manual",
				SVGPromptID: req.SVGPromptID,
			})
			doneAt := time.Now().UTC()
			h.jobsMu.Lock()
			defer h.jobsMu.Unlock()
			defer h.releaseActiveManualJobLocked(jobID, chanSuiteKey, accountKey)

			j, ok := h.manualJobs[jobID]
			if !ok {
				return
			}
			j.FinishedAt = &doneAt
			if runErr != nil {
				j.Status = "error"
				j.ErrorMessage = runErr.Error()
				switch {
				case errors.Is(runErr, service.ErrProbeInFlight):
					j.HTTPStatus = http.StatusConflict
				case errors.Is(runErr, service.ErrProbeSkipped):
					j.HTTPStatus = http.StatusBadRequest
				default:
					j.HTTPStatus = http.StatusBadGateway
				}
				return
			}
			j.Status = "done"
			j.HTTPStatus = http.StatusOK
			j.RunUID = run.RunUID
			j.Verdict = run.Verdict
			j.TotalScore = run.TotalScore
			j.ReasoningTokens = run.ReasoningTokens
			j.ResponseModel = run.ResponseModel
			j.ErrorMessage = run.ErrorMessage
		}()

		c.JSON(http.StatusAccepted, gin.H{
			"jobId":          jobID,
			"status":         "running",
			"channelId":      id,
			"suite":          suite,
			"svgPromptId":    req.SVGPromptID,
			"svgPromptTitle": svgPromptTitle,
			"startedAt":      now,
		})
		return
	}

	// R1-M01: Enforce the same bounded manual queue & account concurrency admission for synchronous probes.
	if h.appCtx.Err() != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "server is shutting down"})
		return
	}
	var ch model.ChannelConfig
	if err := h.db.WithContext(c.Request.Context()).First(&ch, id).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "channel not found"})
		return
	}
	chanSuiteKey := fmt.Sprintf("%d:%s", id, suite)
	accountKey := fmt.Sprintf("%d:%d", ch.SourceID, ch.Sub2AccountID)
	queueLimit := h.cfg.ManualProbeQueueLimit
	if queueLimit < 1 {
		queueLimit = 16
	}
	syncJobID := newManualJobID()
	h.jobsMu.Lock()
	if _, busy := h.activeByAccount[accountKey]; busy {
		h.jobsMu.Unlock()
		c.JSON(http.StatusConflict, gin.H{"error": service.ErrProbeInFlight.Error()})
		return
	}
	if h.activeJobCount >= queueLimit {
		h.jobsMu.Unlock()
		c.JSON(http.StatusTooManyRequests, gin.H{"error": fmt.Sprintf("manual probe queue full (limit=%d); please wait for active probes to finish", queueLimit)})
		return
	}
	h.activeByChanSuite[chanSuiteKey] = syncJobID
	h.activeByAccount[accountKey] = syncJobID
	h.activeJobCount++
	h.jobsMu.Unlock()
	defer func() {
		h.jobsMu.Lock()
		h.releaseActiveManualJobLocked(syncJobID, chanSuiteKey, accountKey)
		h.jobsMu.Unlock()
	}()

	run, err := h.runner.RunChannelProbeWithMeta(c.Request.Context(), id, suite, req.Force, nil, service.ProbeExecMeta{
		TriggerType: "manual",
		SVGPromptID: req.SVGPromptID,
	})
	if err != nil {
		if errors.Is(err, service.ErrProbeInFlight) {
			c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
			return
		}
		if errors.Is(err, service.ErrProbeSkipped) {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"runUid":          run.RunUID,
		"suite":           run.Suite,
		"verdict":         run.Verdict,
		"totalScore":      run.TotalScore,
		"reasoningTokens": run.ReasoningTokens,
		"responseModel":   run.ResponseModel,
		"errorMessage":    run.ErrorMessage,
	})
}

func (h *AdminHandler) GetProbeJob(c *gin.Context) {
	jobID := strings.TrimSpace(c.Param("jobId"))
	if jobID == "" || len(jobID) > 64 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid job id"})
		return
	}
	h.jobsMu.Lock()
	job, ok := h.manualJobs[jobID]
	var snap manualProbeJob
	if ok {
		snap = *job
	}
	h.jobsMu.Unlock()
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "probe job not found or expired"})
		return
	}
	elapsed := time.Since(snap.StartedAt)
	if snap.FinishedAt != nil {
		elapsed = snap.FinishedAt.Sub(snap.StartedAt)
	}
	c.JSON(http.StatusOK, gin.H{
		"jobId":           snap.JobID,
		"channelId":       snap.ChannelID,
		"suite":           snap.Suite,
		"svgPromptId":     snap.SVGPromptID,
		"svgPromptTitle":  snap.SVGPromptTitle,
		"status":          snap.Status,
		"httpStatus":      snap.HTTPStatus,
		"runUid":          snap.RunUID,
		"verdict":         snap.Verdict,
		"totalScore":      snap.TotalScore,
		"reasoningTokens": snap.ReasoningTokens,
		"responseModel":   snap.ResponseModel,
		"errorMessage":    snap.ErrorMessage,
		"startedAt":       snap.StartedAt,
		"finishedAt":      snap.FinishedAt,
		"elapsedMs":       elapsed.Milliseconds(),
	})
}

func (h *AdminHandler) releaseActiveManualJobLocked(jobID, chanSuiteKey, accountKey string) {
	if h.activeByChanSuite[chanSuiteKey] == jobID {
		delete(h.activeByChanSuite, chanSuiteKey)
	}
	if h.activeByAccount[accountKey] == jobID {
		delete(h.activeByAccount, accountKey)
	}
	if h.activeJobCount > 0 {
		h.activeJobCount--
	}
}

func (h *AdminHandler) pruneManualJobsLocked(now time.Time) {
	for id, j := range h.manualJobs {
		if j.FinishedAt != nil && now.Sub(*j.FinishedAt) > 15*time.Minute {
			delete(h.manualJobs, id)
		}
	}
	// Hard cap completed job history in memory at 256 entries.
	if len(h.manualJobs) > 256 {
		for id, j := range h.manualJobs {
			if j.FinishedAt != nil {
				delete(h.manualJobs, id)
				if len(h.manualJobs) <= 256 {
					break
				}
			}
		}
	}
}

func newManualJobID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return "mj_" + hex.EncodeToString(b)
}

func (h *AdminHandler) UpsertVirtualLine(c *gin.Context) {
	var req struct {
		ID                     uint     `json:"id"`
		Slug                   string   `json:"slug" binding:"required"`
		Name                   string   `json:"name" binding:"required"`
		Tagline                string   `json:"tagline"`
		Description            string   `json:"description"`
		Badge                  string   `json:"badge"`
		VisibleToPublic        *bool    `json:"visibleToPublic"`
		HealthyWeightThreshold *float64 `json:"healthyWeightThreshold"`
		HealthyScoreThreshold  *float64 `json:"healthyScoreThreshold"`
		PolicyIDs              []uint   `json:"policyIds"`
		Sub2GroupIDs           []int64  `json:"sub2GroupIds"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	// Resolve target policies BEFORE transaction to validate existence and reject ambiguous multi-source sub2GroupIds.
	var resolvedPolicies []model.Sub2GroupPolicy
	updateBindings := req.PolicyIDs != nil || req.Sub2GroupIDs != nil
	if req.PolicyIDs != nil {
		seen := make(map[uint]bool, len(req.PolicyIDs))
		seenGroupID := make(map[int64]bool, len(req.PolicyIDs))
		for _, pid := range req.PolicyIDs {
			if pid == 0 || seen[pid] {
				continue
			}
			seen[pid] = true
			var p model.Sub2GroupPolicy
			if err := h.db.WithContext(c.Request.Context()).First(&p, pid).Error; err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("group policy %d not found", pid)})
				return
			}
			if seenGroupID[p.Sub2GroupID] {
				c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("cannot bind two policies with the same sub2GroupId %d to one virtual line", p.Sub2GroupID)})
				return
			}
			seenGroupID[p.Sub2GroupID] = true
			resolvedPolicies = append(resolvedPolicies, p)
		}
	} else if req.Sub2GroupIDs != nil {
		seen := make(map[int64]bool, len(req.Sub2GroupIDs))
		for _, gid := range req.Sub2GroupIDs {
			if seen[gid] {
				continue
			}
			seen[gid] = true
			var matches []model.Sub2GroupPolicy
			if err := h.db.WithContext(c.Request.Context()).Where("sub2_group_id = ?", gid).Order("id ASC").Find(&matches).Error; err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to resolve sub2 group"})
				return
			}
			if len(matches) > 1 {
				c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("ambiguous sub2GroupId %d across multiple sources; specify policyIds instead", gid)})
				return
			}
			if len(matches) == 1 {
				resolvedPolicies = append(resolvedPolicies, matches[0])
			} else {
				resolvedPolicies = append(resolvedPolicies, model.Sub2GroupPolicy{Sub2GroupID: gid})
			}
		}
	}

	var line model.VirtualLine
	if req.ID > 0 {
		if err := h.db.WithContext(c.Request.Context()).First(&line, req.ID).Error; err != nil {
			c.JSON(http.StatusNotFound, gin.H{"error": "virtual line not found"})
			return
		}
	}
	line.Slug = strings.TrimSpace(req.Slug)
	line.Name = strings.TrimSpace(req.Name)
	line.Tagline = strings.TrimSpace(req.Tagline)
	line.Description = strings.TrimSpace(req.Description)
	line.Badge = strings.TrimSpace(req.Badge)
	if req.VisibleToPublic != nil {
		line.VisibleToPublic = *req.VisibleToPublic
	} else if line.ID == 0 {
		line.VisibleToPublic = true
	}
	if req.HealthyWeightThreshold != nil && *req.HealthyWeightThreshold > 0 && *req.HealthyWeightThreshold <= 1 {
		line.HealthyWeightThreshold = *req.HealthyWeightThreshold
	} else if line.HealthyWeightThreshold == 0 {
		line.HealthyWeightThreshold = 0.70
	}
	if req.HealthyScoreThreshold != nil && *req.HealthyScoreThreshold > 0 && *req.HealthyScoreThreshold <= 100 {
		line.HealthyScoreThreshold = *req.HealthyScoreThreshold
	} else if line.HealthyScoreThreshold == 0 {
		line.HealthyScoreThreshold = 85
	}

	err := h.db.WithContext(c.Request.Context()).Transaction(func(tx *gorm.DB) error {
		if err := tx.Save(&line).Error; err != nil {
			return err
		}
		if updateBindings {
			if err := tx.Where("virtual_line_id = ?", line.ID).Delete(&model.VirtualLineBinding{}).Error; err != nil {
				return err
			}
			for _, p := range resolvedPolicies {
				b := model.VirtualLineBinding{
					VirtualLineID:   line.ID,
					PolicyID:        p.ID,
					Sub2GroupID:     p.Sub2GroupID,
					Weight:          100,
					IncludeInPublic: true,
				}
				if err := tx.Create(&b).Error; err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	h.aggregator.InvalidateCache()
	c.JSON(http.StatusOK, gin.H{"ok": true, "id": line.ID})
}

func (h *AdminHandler) PatchVirtualLine(c *gin.Context) {
	id, err := parseUintParam(c, "id")
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid line id"})
		return
	}
	var line model.VirtualLine
	if err := h.db.WithContext(c.Request.Context()).First(&line, id).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "virtual line not found"})
		return
	}

	var req struct {
		VisibleToPublic *bool   `json:"visibleToPublic"`
		Name            *string `json:"name"`
		Badge           *string `json:"badge"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	updates := map[string]any{}
	if req.VisibleToPublic != nil {
		updates["visible_to_public"] = *req.VisibleToPublic
	}
	if req.Name != nil && strings.TrimSpace(*req.Name) != "" {
		updates["name"] = strings.TrimSpace(*req.Name)
	}
	if req.Badge != nil {
		updates["badge"] = strings.TrimSpace(*req.Badge)
	}
	if len(updates) > 0 {
		if err := h.db.WithContext(c.Request.Context()).Model(&line).Updates(updates).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		h.aggregator.InvalidateCache()
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func (h *AdminHandler) GetVisionJudge(c *gin.Context) {
	dto, err := h.getVisionJudgeDTO(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load vision judge configuration"})
		return
	}
	c.JSON(http.StatusOK, dto)
}

func (h *AdminHandler) getSVGPromptsDTO(ctx context.Context) (gin.H, error) {
	var items []model.SVGPrompt
	if err := h.db.WithContext(ctx).Order("sort_order ASC, id ASC").Find(&items).Error; err != nil {
		return nil, err
	}

	var cfg model.SVGPromptConfig
	if err := h.db.WithContext(ctx).Order("id ASC").First(&cfg).Error; err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		}
		cfg = model.SVGPromptConfig{
			SelectionMode:            "random_all",
			SelectedPromptIDsJSON:    "[]",
			ReviewEnabled:            true,
			AutoApproveMinTokens:     2000,
			RetryOnLowTokens:         true,
			RetryRequireManualReview: true,
		}
	}
	var selectedIDs []uint
	_ = json.Unmarshal([]byte(cfg.SelectedPromptIDsJSON), &selectedIDs)
	if selectedIDs == nil {
		selectedIDs = []uint{}
	}
	mode := strings.TrimSpace(cfg.SelectionMode)
	if mode == "" {
		mode = "random_all"
	}
	minTokens := cfg.AutoApproveMinTokens
	if minTokens <= 0 {
		minTokens = 2000
	}

	itemDTOs := make([]gin.H, 0, len(items))
	for _, p := range items {
		itemDTOs = append(itemDTOs, gin.H{
			"id":        p.ID,
			"title":     p.Title,
			"content":   p.Content,
			"enabled":   p.Enabled,
			"sortOrder": p.SortOrder,
			"createdAt": p.CreatedAt,
			"updatedAt": p.UpdatedAt,
		})
	}

	return gin.H{
		"config": gin.H{
			"selectionMode":            mode,
			"selectedPromptIds":        selectedIDs,
			"fixedPromptId":            cfg.FixedPromptID,
			"sequentialCursor":         cfg.SequentialCursor,
			"reviewEnabled":            cfg.ReviewEnabled,
			"autoApproveMinTokens":     minTokens,
			"retryOnLowTokens":         cfg.RetryOnLowTokens,
			"retryRequireManualReview": cfg.RetryRequireManualReview,
		},
		"items": itemDTOs,
	}, nil
}

func (h *AdminHandler) ensureSVGPromptConfig(ctx context.Context) (*model.SVGPromptConfig, error) {
	var cfg model.SVGPromptConfig
	err := h.db.WithContext(ctx).Order("id ASC").First(&cfg).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		cfg = model.SVGPromptConfig{
			SelectionMode:            "random_all",
			SelectedPromptIDsJSON:    "[]",
			FixedPromptID:            0,
			SequentialCursor:         0,
			SeededDefaults:           true,
			ReviewEnabled:            true,
			AutoApproveMinTokens:     2000,
			RetryOnLowTokens:         true,
			RetryRequireManualReview: true,
			UpdatedAt:                time.Now().UTC(),
		}
		if createErr := h.db.WithContext(ctx).Create(&cfg).Error; createErr != nil {
			return nil, createErr
		}
		return &cfg, nil
	}
	if err != nil {
		return nil, err
	}
	return &cfg, nil
}

func derivePromptTitle(title, content string) string {
	t := strings.TrimSpace(title)
	if t != "" {
		runes := []rune(t)
		if len(runes) > 60 {
			return string(runes[:60])
		}
		return t
	}
	clean := strings.TrimSpace(content)
	clean = strings.TrimPrefix(clean, "用 SVG 画一只正在")
	clean = strings.TrimPrefix(clean, "用 SVG 画一头正在")
	clean = strings.TrimPrefix(clean, "用 SVG 画")
	clean = strings.TrimRight(clean, "。！？.!?")
	clean = strings.TrimSpace(clean)
	if clean == "" {
		clean = strings.TrimSpace(content)
	}
	runes := []rune(clean)
	if len(runes) > 28 {
		return string(runes[:28]) + "…"
	}
	return clean
}

func (h *AdminHandler) respondSVGPrompts(c *gin.Context) {
	dto, err := h.getSVGPromptsDTO(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load svg prompts"})
		return
	}
	c.JSON(http.StatusOK, dto)
}

func (h *AdminHandler) GetSVGPrompts(c *gin.Context) {
	h.respondSVGPrompts(c)
}

func (h *AdminHandler) CreateSVGPrompt(c *gin.Context) {
	var req struct {
		Title   string `json:"title"`
		Content string `json:"content" binding:"required"`
		Enabled *bool  `json:"enabled"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	content := strings.TrimSpace(req.Content)
	if content == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "提示词内容不能为空"})
		return
	}
	if len([]rune(content)) > 2000 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "单条提示词最多 2000 字符"})
		return
	}

	ctx := c.Request.Context()
	if _, err := h.ensureSVGPromptConfig(ctx); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	var maxOrder int
	_ = h.db.WithContext(ctx).Model(&model.SVGPrompt{}).Select("COALESCE(MAX(sort_order), 0)").Scan(&maxOrder).Error

	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	now := time.Now().UTC()
	p := model.SVGPrompt{
		Title:     derivePromptTitle(req.Title, content),
		Content:   content,
		Enabled:   enabled,
		SortOrder: maxOrder + 10,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := h.db.WithContext(ctx).Create(&p).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	h.respondSVGPrompts(c)
}

func (h *AdminHandler) UpdateSVGPrompt(c *gin.Context) {
	id, err := parseUintParam(c, "id")
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid prompt id"})
		return
	}
	ctx := c.Request.Context()
	var p model.SVGPrompt
	if err := h.db.WithContext(ctx).First(&p, id).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "prompt not found"})
		return
	}

	var req struct {
		Title     *string `json:"title"`
		Content   *string `json:"content"`
		Enabled   *bool   `json:"enabled"`
		SortOrder *int    `json:"sortOrder"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	updates := map[string]any{"updated_at": time.Now().UTC()}
	nextContent := p.Content
	if req.Content != nil {
		content := strings.TrimSpace(*req.Content)
		if content == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "提示词内容不能为空"})
			return
		}
		if len([]rune(content)) > 2000 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "单条提示词最多 2000 字符"})
			return
		}
		nextContent = content
		updates["content"] = content
	}
	if req.Title != nil {
		updates["title"] = derivePromptTitle(*req.Title, nextContent)
	}
	if req.Enabled != nil {
		updates["enabled"] = *req.Enabled
	}
	if req.SortOrder != nil {
		updates["sort_order"] = *req.SortOrder
	}

	if err := h.db.WithContext(ctx).Model(&p).Updates(updates).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	h.respondSVGPrompts(c)
}

func (h *AdminHandler) DeleteSVGPrompt(c *gin.Context) {
	id, err := parseUintParam(c, "id")
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid prompt id"})
		return
	}
	ctx := c.Request.Context()
	if err := h.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Delete(&model.SVGPrompt{}, id).Error; err != nil {
			return err
		}
		var cfg model.SVGPromptConfig
		if err := tx.Order("id ASC").First(&cfg).Error; err == nil {
			var selected []uint
			_ = json.Unmarshal([]byte(cfg.SelectedPromptIDsJSON), &selected)
			filtered := make([]uint, 0, len(selected))
			changed := false
			for _, sid := range selected {
				if sid == id {
					changed = true
					continue
				}
				filtered = append(filtered, sid)
			}
			updates := map[string]any{}
			if changed {
				b, _ := json.Marshal(filtered)
				updates["selected_prompt_ids_json"] = string(b)
			}
			if cfg.FixedPromptID == id {
				updates["fixed_prompt_id"] = uint(0)
			}
			if len(updates) > 0 {
				updates["updated_at"] = time.Now().UTC()
				if err := tx.Model(&cfg).Updates(updates).Error; err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	h.respondSVGPrompts(c)
}

func (h *AdminHandler) UpdateSVGPromptConfig(c *gin.Context) {
	var req struct {
		SelectionMode            *string `json:"selectionMode"`
		SelectedPromptIDs        []uint  `json:"selectedPromptIds"`
		FixedPromptID            *uint   `json:"fixedPromptId"`
		ResetCursor              bool    `json:"resetCursor"`
		ReviewEnabled            *bool   `json:"reviewEnabled"`
		AutoApproveMinTokens     *int    `json:"autoApproveMinTokens"`
		RetryOnLowTokens         *bool   `json:"retryOnLowTokens"`
		RetryRequireManualReview *bool   `json:"retryRequireManualReview"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	ctx := c.Request.Context()
	cfg, err := h.ensureSVGPromptConfig(ctx)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	updates := map[string]any{"updated_at": time.Now().UTC()}
	if req.SelectionMode != nil {
		mode := strings.ToLower(strings.TrimSpace(*req.SelectionMode))
		switch mode {
		case "random_all", "sequential", "random_subset", "fixed":
			updates["selection_mode"] = mode
		default:
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid selectionMode (expected random_all, sequential, random_subset, or fixed)"})
			return
		}
	}
	if req.SelectedPromptIDs != nil {
		seen := make(map[uint]bool, len(req.SelectedPromptIDs))
		deduped := make([]uint, 0, len(req.SelectedPromptIDs))
		for _, pid := range req.SelectedPromptIDs {
			if pid == 0 || seen[pid] {
				continue
			}
			seen[pid] = true
			deduped = append(deduped, pid)
		}
		b, _ := json.Marshal(deduped)
		updates["selected_prompt_ids_json"] = string(b)
	}
	if req.FixedPromptID != nil {
		updates["fixed_prompt_id"] = *req.FixedPromptID
	}
	if req.ResetCursor {
		updates["sequential_cursor"] = 0
	}
	if req.ReviewEnabled != nil {
		updates["review_enabled"] = *req.ReviewEnabled
	}
	if req.AutoApproveMinTokens != nil {
		if *req.AutoApproveMinTokens < 100 || *req.AutoApproveMinTokens > 100000 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "autoApproveMinTokens must be between 100 and 100000"})
			return
		}
		updates["auto_approve_min_tokens"] = *req.AutoApproveMinTokens
	}
	if req.RetryOnLowTokens != nil {
		updates["retry_on_low_tokens"] = *req.RetryOnLowTokens
	}
	if req.RetryRequireManualReview != nil {
		updates["retry_require_manual_review"] = *req.RetryRequireManualReview
	}

	if err := h.db.WithContext(ctx).Model(cfg).Updates(updates).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	h.respondSVGPrompts(c)
}

func (h *AdminHandler) countPendingSVGReviewGroups(ctx context.Context) (int, error) {
	var cnt int64
	if err := h.db.WithContext(ctx).
		Raw("SELECT COUNT(DISTINCT COALESCE(NULLIF(review_group_id, ''), run_uid)) FROM probe_runs WHERE suite = ? AND review_status = ?", "panda", "pending_review").
		Scan(&cnt).Error; err != nil {
		return 0, err
	}
	return int(cnt), nil
}

func (h *AdminHandler) ListSVGReviews(c *gin.Context) {
	statusFilter := strings.TrimSpace(c.DefaultQuery("status", "pending_review"))
	switch statusFilter {
	case "pending_review", "approved", "rejected", "all":
	default:
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid status filter (expected pending_review, approved, rejected, or all)"})
		return
	}
	limit := 15
	if rawLimit := strings.TrimSpace(c.Query("limit")); rawLimit != "" {
		if parsed, err := strconv.Atoi(rawLimit); err == nil && parsed > 0 {
			if parsed > 50 {
				parsed = 50
			}
			limit = parsed
		}
	}
	offset := 0
	if rawOffset := strings.TrimSpace(c.Query("offset")); rawOffset != "" {
		if parsed, err := strconv.Atoi(rawOffset); err == nil && parsed >= 0 {
			offset = parsed
		}
	}

	ctx := c.Request.Context()
	cfg, cfgErr := h.ensureSVGPromptConfig(ctx)
	if cfgErr != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load review config"})
		return
	}
	minTokens := cfg.AutoApproveMinTokens
	if minTokens <= 0 {
		minTokens = 2000
	}

	// H4 / M4: Aggregate across ALL panda review groups in SQL first (never truncated to latest 300 rows),
	// then paginate group keys and batch-load ONLY the current page's runs/artworks/artifacts!
	type groupSummaryRow struct {
		GroupKey    string `gorm:"column:grp_key"`
		MaxID       uint   `gorm:"column:max_id"`
		PendingCnt  int    `gorm:"column:pending_cnt"`
		ApprovedCnt int    `gorm:"column:approved_cnt"`
	}
	var summaryRows []groupSummaryRow
	if err := h.db.WithContext(ctx).Raw(`
		SELECT
			COALESCE(NULLIF(review_group_id, ''), run_uid) AS grp_key,
			MAX(id) AS max_id,
			SUM(CASE WHEN review_status = 'pending_review' THEN 1 ELSE 0 END) AS pending_cnt,
			SUM(CASE WHEN review_status IN ('approved', 'auto_approved', '') OR review_status IS NULL THEN 1 ELSE 0 END) AS approved_cnt
		FROM probe_runs
		WHERE suite = ?
		GROUP BY COALESCE(NULLIF(review_group_id, ''), run_uid)
		ORDER BY max_id DESC
	`, "panda").Scan(&summaryRows).Error; err != nil {
		log.Printf("[admin svg reviews] aggregate review groups failed: %v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to aggregate svg review groups"})
		return
	}

	classifySummary := func(row groupSummaryRow) string {
		if row.PendingCnt > 0 {
			return "pending_review"
		}
		if row.ApprovedCnt > 0 {
			return "approved"
		}
		return "rejected"
	}

	var pendingCnt, approvedCnt, rejectedCnt int
	matchedKeys := make([]string, 0, len(summaryRows))
	matchedStatus := make(map[string]string, len(summaryRows))
	for _, row := range summaryRows {
		st := classifySummary(row)
		switch st {
		case "pending_review":
			pendingCnt++
		case "approved":
			approvedCnt++
		case "rejected":
			rejectedCnt++
		}
		if statusFilter == "all" || statusFilter == st {
			matchedKeys = append(matchedKeys, row.GroupKey)
			matchedStatus[row.GroupKey] = st
		}
	}

	totalMatched := len(matchedKeys)
	if offset > totalMatched {
		offset = totalMatched
	}
	end := offset + limit
	if end > totalMatched {
		end = totalMatched
	}
	pageKeys := matchedKeys[offset:end]
	hasMore := end < totalMatched

	if len(pageKeys) == 0 {
		c.JSON(http.StatusOK, gin.H{
			"config": gin.H{
				"reviewEnabled":            cfg.ReviewEnabled,
				"autoApproveMinTokens":     minTokens,
				"retryOnLowTokens":         cfg.RetryOnLowTokens,
				"retryRequireManualReview": cfg.RetryRequireManualReview,
			},
			"counts": gin.H{
				"pending":  pendingCnt,
				"approved": approvedCnt,
				"rejected": rejectedCnt,
				"total":    pendingCnt + approvedCnt + rejectedCnt,
			},
			"pagination": gin.H{
				"offset":     offset,
				"limit":      limit,
				"total":      totalMatched,
				"hasMore":    false,
				"nextOffset": end,
			},
			"groups": []gin.H{},
		})
		return
	}

	var pageRuns []model.ProbeRun
	if err := h.db.WithContext(ctx).
		Where("suite = ? AND (review_group_id IN ? OR ((review_group_id = '' OR review_group_id IS NULL) AND run_uid IN ?))", "panda", pageKeys, pageKeys).
		Order("attempt_no ASC, created_at ASC, id ASC").
		Find(&pageRuns).Error; err != nil {
		log.Printf("[admin svg reviews] load page runs failed: %v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load svg review runs"})
		return
	}

	allUIDs := make([]string, 0, len(pageRuns))
	for _, r := range pageRuns {
		allUIDs = append(allUIDs, r.RunUID)
	}

	// M5: Propagate DB errors instead of silently returning empty artworks/artifacts.
	artByUID := make(map[string]model.PandaArtwork, len(allUIDs))
	artifactByUID := make(map[string]model.ProbeArtifact, len(allUIDs))
	if len(allUIDs) > 0 {
		var arts []model.PandaArtwork
		if err := h.db.WithContext(ctx).Where("run_uid IN ?", allUIDs).Find(&arts).Error; err != nil {
			log.Printf("[admin svg reviews] load page artworks failed: %v", err)
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load svg review artworks"})
			return
		}
		for _, a := range arts {
			artByUID[a.RunUID] = a
		}

		var artifacts []model.ProbeArtifact
		if err := h.db.WithContext(ctx).
			Select("run_uid", "prompt", "finish_reason", "audit_error").
			Where("run_uid IN ?", allUIDs).
			Find(&artifacts).Error; err != nil {
			log.Printf("[admin svg reviews] load page artifacts failed: %v", err)
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load svg review artifacts"})
			return
		}
		for _, a := range artifacts {
			artifactByUID[a.RunUID] = a
		}
	}

	runsByGroup := make(map[string][]model.ProbeRun, len(pageKeys))
	for _, r := range pageRuns {
		key := strings.TrimSpace(r.ReviewGroupID)
		if key == "" {
			key = r.RunUID
		}
		runsByGroup[key] = append(runsByGroup[key], r)
	}

	groupDTOs := make([]gin.H, 0, len(pageKeys))
	for _, key := range pageKeys {
		grpRuns := runsByGroup[key]
		if len(grpRuns) == 0 {
			continue
		}
		sort.Slice(grpRuns, func(i, j int) bool {
			ai := grpRuns[i].AttemptNo
			aj := grpRuns[j].AttemptNo
			if ai <= 0 {
				ai = 1
			}
			if aj <= 0 {
				aj = 1
			}
			if ai != aj {
				return ai < aj
			}
			if !grpRuns[i].CreatedAt.Equal(grpRuns[j].CreatedAt) {
				return grpRuns[i].CreatedAt.Before(grpRuns[j].CreatedAt)
			}
			return grpRuns[i].ID < grpRuns[j].ID
		})

		first := grpRuns[0]
		createdAt := first.CreatedAt
		updatedAt := first.CreatedAt
		attempts := make([]gin.H, 0, len(grpRuns))
		for _, r := range grpRuns {
			if r.CreatedAt.Before(createdAt) {
				createdAt = r.CreatedAt
			}
			if r.CreatedAt.After(updatedAt) {
				updatedAt = r.CreatedAt
			}
			art, hasArt := artByUID[r.RunUID]
			artifact := artifactByUID[r.RunUID]
			checks := []probe.PandaCheckItem{}
			if hasArt && art.ChecksJSON != "" {
				_ = json.Unmarshal([]byte(art.ChecksJSON), &checks)
			}
			// M6: When XML/structural validation failed (no PandaArtwork), fall back to ProbeRun.SnapshotJSON.panda.checks!
			if len(checks) == 0 && strings.TrimSpace(r.SnapshotJSON) != "" {
				var snap struct {
					Panda struct {
						Checks []probe.PandaCheckItem `json:"checks"`
					} `json:"panda"`
				}
				if err := json.Unmarshal([]byte(r.SnapshotJSON), &snap); err == nil && len(snap.Panda.Checks) > 0 {
					checks = snap.Panda.Checks
				}
			}
			if checks == nil {
				checks = []probe.PandaCheckItem{}
			}
			attemptNo := r.AttemptNo
			if attemptNo <= 0 {
				attemptNo = 1
			}
			reviewStatus := r.ReviewStatus
			if reviewStatus == "" {
				reviewStatus = "auto_approved"
			}
			promptTitle := strings.TrimSpace(r.PromptTitle)
			if promptTitle == "" && hasArt {
				promptTitle = strings.TrimSpace(art.SceneTitle)
			}
			attempts = append(attempts, gin.H{
				"runUid":           r.RunUID,
				"attemptNo":        attemptNo,
				"parentRunUid":     r.ParentRunUID,
				"triggerType":      r.TriggerType,
				"channelId":        r.ChannelID,
				"channelName":      r.ChannelName,
				"sub2AccountId":    r.Sub2AccountID,
				"sub2GroupId":      r.Sub2GroupID,
				"groupName":        r.GroupName,
				"baseUrl":          r.BaseURLDisplay,
				"model":            r.RequestedModel,
				"effectiveModel":   r.EffectiveModel,
				"responseModel":    r.ResponseModel,
				"promptId":         r.PromptID,
				"promptTitle":      promptTitle,
				"prompt":           artifact.Prompt,
				"verdict":          r.Verdict,
				"totalScore":       r.TotalScore,
				"metaScore":        r.MetaScore,
				"pandaScore":       r.PandaScore,
				"httpStatus":       r.HTTPStatus,
				"errorMessage":     r.ErrorMessage,
				"redFlags":         service.ParseStringSliceJSON(r.RedFlagsJSON),
				"inputTokens":      r.InputTokens,
				"outputTokens":     r.OutputTokens,
				"reasoningTokens":  r.ReasoningTokens,
				"ttftMs":           r.TtftMs,
				"firstTokenMs":     r.FirstTokenMs,
				"totalMs":          r.TotalMs,
				"finishReason":     artifact.FinishReason,
				"auditError":       artifact.AuditError,
				"hasArtwork":       hasArt && art.SanitizedSVG != "",
				"svgElementsCount": art.SVGElementsCount,
				"sanitizedSvg":     art.SanitizedSVG,
				"svgBytes":         len(art.SanitizedSVG),
				"judgeUsed":        art.JudgeUsed,
				"judgeModel":       art.JudgeModel,
				"judgeReason":      art.JudgeReason,
				"checks":           checks,
				"reviewStatus":     reviewStatus,
				"reviewReason":     r.ReviewReason,
				"reviewedAt":       r.ReviewedAt,
				"createdAt":        r.CreatedAt,
			})
		}

		groupDTOs = append(groupDTOs, gin.H{
			"reviewGroupId": key,
			"groupName":     first.GroupName,
			"sub2GroupId":   first.Sub2GroupID,
			"model":         first.RequestedModel,
			"status":        matchedStatus[key],
			"attemptCount":  len(attempts),
			"createdAt":     createdAt,
			"updatedAt":     updatedAt,
			"attempts":      attempts,
		})
	}

	c.JSON(http.StatusOK, gin.H{
		"config": gin.H{
			"reviewEnabled":            cfg.ReviewEnabled,
			"autoApproveMinTokens":     minTokens,
			"retryOnLowTokens":         cfg.RetryOnLowTokens,
			"retryRequireManualReview": cfg.RetryRequireManualReview,
		},
		"counts": gin.H{
			"pending":  pendingCnt,
			"approved": approvedCnt,
			"rejected": rejectedCnt,
			"total":    pendingCnt + approvedCnt + rejectedCnt,
		},
		"pagination": gin.H{
			"offset":     offset,
			"limit":      limit,
			"total":      totalMatched,
			"hasMore":    hasMore,
			"nextOffset": end,
		},
		"groups": groupDTOs,
	})
}

var (
	errReviewRunNotFound = errors.New("svg probe run not found")
	errReviewNoArtwork   = errors.New("svg probe run has no valid artwork")
	errReviewConflict    = errors.New("svg review status conflict")
)

func formatFinalReviewReason(existingReason, decisionLabel, note string) string {
	base := strings.TrimSpace(existingReason)
	if idx := strings.Index(base, "｜"); idx >= 0 {
		base = strings.TrimSpace(base[:idx])
	}
	suffix := decisionLabel
	if cleanNote := strings.TrimSpace(note); cleanNote != "" {
		suffix = decisionLabel + "：" + cleanNote
	}
	if base == "" {
		return suffix
	}
	return base + "｜" + suffix
}

// recomputeChannelsTx recomputes rolling quality/health state for all affected channels inside the
// caller's DB transaction in deterministic order (R2-H2, R4-M2):
// pre-locks all distinct sub2_group_policies (id ASC FOR SHARE) BEFORE locking channel_configs (id ASC FOR UPDATE),
// matching UpdateGroupPolicy's lock order to eliminate PostgreSQL deadlocks even across multi-group batches.
func (h *AdminHandler) recomputeChannelsTx(tx *gorm.DB, affectedChSet map[uint]struct{}) error {
	if h.runner == nil || len(affectedChSet) == 0 {
		return nil
	}
	chIDs := make([]uint, 0, len(affectedChSet))
	for chID := range affectedChSet {
		if chID > 0 {
			chIDs = append(chIDs, chID)
		}
	}
	sort.Slice(chIDs, func(i, j int) bool { return chIDs[i] < chIDs[j] })
	if tx.Dialector != nil && tx.Dialector.Name() == "postgres" && len(chIDs) > 0 {
		var chMetas []model.ChannelConfig
		if err := tx.Select("source_id", "sub2_group_id").Where("id IN ?", chIDs).Find(&chMetas).Error; err != nil {
			return fmt.Errorf("load channel group keys for policy pre-lock: %w", err)
		}
		if len(chMetas) > 0 {
			seenKey := make(map[string]struct{}, len(chMetas))
			var policyIDs []uint
			for _, m := range chMetas {
				k := fmt.Sprintf("%d:%d", m.SourceID, m.Sub2GroupID)
				if _, ok := seenKey[k]; ok {
					continue
				}
				seenKey[k] = struct{}{}
				var pid uint
				if err := tx.Model(&model.Sub2GroupPolicy{}).
					Select("id").
					Where("source_id = ? AND sub2_group_id = ?", m.SourceID, m.Sub2GroupID).
					Scan(&pid).Error; err != nil {
					return fmt.Errorf("resolve policy id for pre-lock: %w", err)
				}
				if pid > 0 {
					policyIDs = append(policyIDs, pid)
				}
			}
			if len(policyIDs) > 0 {
				sort.Slice(policyIDs, func(i, j int) bool { return policyIDs[i] < policyIDs[j] })
				var lockedPolicies []model.Sub2GroupPolicy
				if err := tx.Select("id").
					Where("id IN ?", policyIDs).
					Order("id ASC").
					Clauses(clause.Locking{Strength: "SHARE"}).
					Find(&lockedPolicies).Error; err != nil {
					return fmt.Errorf("pre-lock group policies: %w", err)
				}
			}
		}
	}
	for _, chID := range chIDs {
		if err := h.runner.RecomputeChannelRollingStateTx(tx, chID); err != nil {
			return fmt.Errorf("recompute channel %d rolling state: %w", chID, err)
		}
	}
	return nil
}

// lockReviewGroupMembersTx implements two-phase anchor locking (R2-H1):
// 1. Acquire FOR UPDATE on the group's anchor row (lowest ID / attempt 1), serializing with applyFinalizedGroupGuardTx.
// 2. After acquiring the anchor lock, run a FRESH statement to fetch & lock ALL group members (including any attempt-2
//    row committed right before the lock was granted under PostgreSQL READ COMMITTED).
func lockReviewGroupMembersTx(tx *gorm.DB, reviewGroupID, fallbackRunUID string) ([]model.ProbeRun, error) {
	isPG := tx.Dialector != nil && tx.Dialector.Name() == "postgres"

	buildScope := func() *gorm.DB {
		q := tx.Where("suite = ?", "panda")
		if strings.TrimSpace(reviewGroupID) != "" {
			return q.Where("review_group_id = ?", reviewGroupID)
		}
		return q.Where("run_uid = ?", fallbackRunUID)
	}

	var anchor model.ProbeRun
	anchorQ := buildScope().Select("id").Order("id ASC").Limit(1)
	if isPG {
		anchorQ = anchorQ.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	if err := anchorQ.First(&anchor).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errReviewRunNotFound
		}
		return nil, err
	}

	var members []model.ProbeRun
	membersQ := buildScope().Order("id ASC")
	if isPG {
		membersQ = membersQ.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	if err := membersQ.Find(&members).Error; err != nil {
		return nil, err
	}
	return members, nil
}

func (h *AdminHandler) DecideSVGReview(c *gin.Context) {
	uid := strings.TrimSpace(c.Param("uid"))
	if uid == "" || len(uid) > 64 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid run uid"})
		return
	}
	var req struct {
		Decision       string `json:"decision" binding:"required"`
		ExpectedStatus string `json:"expectedStatus"`
		RejectSiblings *bool  `json:"rejectSiblings"`
		Note           string `json:"note"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid decision payload: " + err.Error()})
		return
	}
	decision := strings.ToLower(strings.TrimSpace(req.Decision))
	if decision != "approve" && decision != "reject" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "decision must be 'approve' or 'reject'"})
		return
	}
	expectedStatus := strings.TrimSpace(req.ExpectedStatus)
	note := strings.TrimSpace(req.Note)
	rejectSiblings := true
	if req.RejectSiblings != nil {
		rejectSiblings = *req.RejectSiblings
	}

	ctx := c.Request.Context()
	now := time.Now().UTC()
	nextStatus := "approved"
	decisionLabel := "管理员人工放行"
	if decision == "reject" {
		nextStatus = "rejected"
		decisionLabel = "管理员人工驳回隐藏"
	}

	affectedChSet := make(map[uint]struct{})
	txErr := h.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// H3 / R2-H1: Two-phase anchor lock serializes with attempt-2 persistence and concurrent admins.
		var probeMeta model.ProbeRun
		if err := tx.Select("id", "run_uid", "review_group_id").
			Where("run_uid = ? AND suite = ?", uid, "panda").
			First(&probeMeta).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errReviewRunNotFound
			}
			return err
		}

		groupRuns, err := lockReviewGroupMembersTx(tx, probeMeta.ReviewGroupID, uid)
		if err != nil {
			return err
		}

		var targetRun *model.ProbeRun
		for i := range groupRuns {
			if groupRuns[i].ChannelID > 0 {
				affectedChSet[groupRuns[i].ChannelID] = struct{}{}
			}
			if groupRuns[i].RunUID == uid {
				targetRun = &groupRuns[i]
			}
		}
		if targetRun == nil {
			return errReviewRunNotFound
		}

		// Optimistic concurrency guard: reject stale UI decisions with 409 Conflict.
		if expectedStatus != "" && targetRun.ReviewStatus != expectedStatus {
			return errReviewConflict
		}

		// M5: Distinguish missing artwork (400) from real DB errors (500).
		if decision == "approve" {
			var art model.PandaArtwork
			if err := tx.Select("id", "sanitized_svg").Where("run_uid = ?", uid).First(&art).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return errReviewNoArtwork
				}
				return err
			}
			if strings.TrimSpace(art.SanitizedSVG) == "" {
				return errReviewNoArtwork
			}
		}

		reasonText := formatFinalReviewReason(targetRun.ReviewReason, decisionLabel, note)
		updates := map[string]any{
			"review_status": nextStatus,
			"review_reason": reasonText,
			"reviewed_at":   now,
		}
		res := tx.Model(&model.ProbeRun{}).Where("id = ?", targetRun.ID).Updates(updates)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return errReviewRunNotFound
		}
		if err := tx.Model(&model.PandaArtwork{}).Where("run_uid = ?", uid).Updates(updates).Error; err != nil {
			return err
		}

		// H3: Mutual exclusion — when approving with rejectSiblings=true, reject ALL non-rejected siblings
		// (including pending_review and any previously approved sibling) so at most one version per group is public.
		if decision == "approve" && rejectSiblings && strings.TrimSpace(targetRun.ReviewGroupID) != "" {
			for _, sib := range groupRuns {
				if sib.RunUID == uid || sib.ReviewStatus == "rejected" {
					continue
				}
				sibReason := formatFinalReviewReason(sib.ReviewReason, "同组另一版本已人工放行，本版本归档隐藏", "")
				sibUpdates := map[string]any{
					"review_status": "rejected",
					"review_reason": sibReason,
					"reviewed_at":   now,
				}
				if err := tx.Model(&model.ProbeRun{}).Where("id = ?", sib.ID).Updates(sibUpdates).Error; err != nil {
					return err
				}
				if err := tx.Model(&model.PandaArtwork{}).Where("run_uid = ?", sib.RunUID).Updates(sibUpdates).Error; err != nil {
					return err
				}
			}
		}
		// H1 / R2-H2: Recompute rolling state for all affected channels ATOMICALLY inside the review transaction!
		return h.recomputeChannelsTx(tx, affectedChSet)
	})
	if txErr != nil {
		switch {
		case errors.Is(txErr, errReviewRunNotFound):
			c.JSON(http.StatusNotFound, gin.H{"error": "svg probe run not found"})
		case errors.Is(txErr, errReviewNoArtwork):
			c.JSON(http.StatusBadRequest, gin.H{"error": "该次探测未生成有效 SVG 作品，无法对外放行"})
		case errors.Is(txErr, errReviewConflict):
			c.JSON(http.StatusConflict, gin.H{"error": "该作品的审核状态已被其他操作变更，请刷新后重试"})
		default:
			log.Printf("[admin svg review] decide uid=%s failed: %v", uid, txErr)
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to update svg review status"})
		}
		return
	}

	if h.aggregator != nil {
		h.aggregator.InvalidateCache()
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":           true,
		"runUid":       uid,
		"reviewStatus": nextStatus,
	})
}

func (h *AdminHandler) RejectSVGReviewGroup(c *gin.Context) {
	groupID := strings.TrimSpace(c.Param("groupId"))
	if groupID == "" || len(groupID) > 64 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid review group id"})
		return
	}
	ctx := c.Request.Context()
	now := time.Now().UTC()
	var updated int64
	affectedChSet := make(map[uint]struct{})
	if err := h.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Resolve whether groupID matches a review_group_id or a single ungrouped run_uid,
		// then acquire the two-phase anchor lock so concurrent attempt-2 inserts cannot slip past (R2-H1).
		var seed model.ProbeRun
		if err := tx.Select("id", "run_uid", "review_group_id").
			Where("suite = ? AND (review_group_id = ? OR run_uid = ?)", "panda", groupID, groupID).
			Order("id ASC").
			First(&seed).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errReviewRunNotFound
			}
			return err
		}
		groupRuns, err := lockReviewGroupMembersTx(tx, seed.ReviewGroupID, seed.RunUID)
		if err != nil {
			return err
		}
		if len(groupRuns) == 0 {
			return errReviewRunNotFound
		}
		for _, r := range groupRuns {
			if r.ChannelID > 0 {
				affectedChSet[r.ChannelID] = struct{}{}
			}
			reasonText := formatFinalReviewReason(r.ReviewReason, "管理员整组驳回隐藏", "")
			updates := map[string]any{
				"review_status": "rejected",
				"review_reason": reasonText,
				"reviewed_at":   now,
			}
			if err := tx.Model(&model.ProbeRun{}).Where("id = ?", r.ID).Updates(updates).Error; err != nil {
				return err
			}
			if err := tx.Model(&model.PandaArtwork{}).Where("run_uid = ?", r.RunUID).Updates(updates).Error; err != nil {
				return err
			}
			updated++
		}
		// H1 / R2-H2: Recompute rolling state for all affected channels ATOMICALLY inside the reject-all transaction!
		return h.recomputeChannelsTx(tx, affectedChSet)
	}); err != nil {
		if errors.Is(err, errReviewRunNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "review group not found"})
			return
		}
		log.Printf("[admin svg review] reject group=%s failed: %v", groupID, err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to reject svg review group"})
		return
	}
	if h.aggregator != nil {
		h.aggregator.InvalidateCache()
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":       true,
		"rejected": updated,
	})
}

func (h *AdminHandler) ReorderSVGPrompts(c *gin.Context) {
	var req struct {
		IDs []uint `json:"ids" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	ctx := c.Request.Context()
	now := time.Now().UTC()
	if err := h.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for idx, id := range req.IDs {
			if id == 0 {
				continue
			}
			if err := tx.Model(&model.SVGPrompt{}).Where("id = ?", id).Updates(map[string]any{
				"sort_order": (idx + 1) * 10,
				"updated_at": now,
			}).Error; err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	h.respondSVGPrompts(c)
}

func (h *AdminHandler) ResetDefaultSVGPrompts(c *gin.Context) {
	ctx := c.Request.Context()
	if _, err := h.ensureSVGPromptConfig(ctx); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	var existing []model.SVGPrompt
	_ = h.db.WithContext(ctx).Find(&existing).Error
	existsByContent := make(map[string]bool, len(existing))
	maxOrder := 0
	for _, p := range existing {
		existsByContent[strings.TrimSpace(p.Content)] = true
		if p.SortOrder > maxOrder {
			maxOrder = p.SortOrder
		}
	}
	now := time.Now().UTC()
	if err := h.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, item := range db.DefaultSVGPromptSeeds {
			if existsByContent[strings.TrimSpace(item.Content)] {
				continue
			}
			maxOrder += 10
			p := model.SVGPrompt{
				Title:     item.Title,
				Content:   item.Content,
				Enabled:   true,
				SortOrder: maxOrder,
				CreatedAt: now,
				UpdatedAt: now,
			}
			if err := tx.Create(&p).Error; err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	h.respondSVGPrompts(c)
}

func (h *AdminHandler) UpdateVisionJudge(c *gin.Context) {
	var req struct {
		Enabled    bool   `json:"enabled"`
		BaseURL    string `json:"baseUrl"`
		APIKey     string `json:"apiKey"`
		Model      string `json:"model"`
		MinScore   int    `json:"minScore"`
		TimeoutSec int    `json:"timeoutSec"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	var cfg model.VisionJudgeConfig
	_ = h.db.WithContext(c.Request.Context()).Order("id ASC").First(&cfg).Error

	newBase := strings.TrimRight(strings.TrimSpace(req.BaseURL), "/")
	oldBase := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	// Security guard (P1-03): changing judge provider baseUrl MUST supply a new apiKey so old keys are never sent to a new host!
	if oldBase != "" && newBase != "" && !strings.EqualFold(oldBase, newBase) && strings.TrimSpace(req.APIKey) == "" && cfg.APIKeyEnc != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "changing vision judge baseUrl requires re-entering a new apiKey"})
		return
	}

	cfg.Enabled = req.Enabled
	if newBase != "" {
		cfg.BaseURL = newBase
	} else if cfg.BaseURL == "" {
		cfg.BaseURL = "https://api.openai.com"
	}
	if strings.TrimSpace(req.Model) != "" {
		cfg.Model = strings.TrimSpace(req.Model)
	} else if cfg.Model == "" {
		cfg.Model = "gpt-4.1-mini"
	}
	if req.MinScore >= 40 && req.MinScore <= 95 {
		cfg.MinScore = req.MinScore
	} else if cfg.MinScore == 0 {
		cfg.MinScore = 70
	}
	if req.TimeoutSec >= 10 && req.TimeoutSec <= 120 {
		cfg.TimeoutSec = req.TimeoutSec
	} else if cfg.TimeoutSec == 0 {
		cfg.TimeoutSec = 30
	}
	if strings.TrimSpace(req.APIKey) != "" {
		enc, err := h.cipher.Encrypt(strings.TrimSpace(req.APIKey))
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "encrypt vision judge key failed"})
			return
		}
		cfg.APIKeyEnc = enc
	}

	if err := h.db.WithContext(c.Request.Context()).Save(&cfg).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	dto, err := h.getVisionJudgeDTO(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "saved vision judge but failed to reload"})
		return
	}
	c.JSON(http.StatusOK, dto)
}

func (h *AdminHandler) GetRunArtwork(c *gin.Context) {
	uid := strings.TrimSpace(c.Param("uid"))
	if uid == "" || len(uid) > 64 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid run uid"})
		return
	}
	ctx := c.Request.Context()

	var art model.PandaArtwork
	hasArt := true
	if err := h.db.WithContext(ctx).Where("run_uid = ?", uid).First(&art).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			hasArt = false
		} else {
			log.Printf("[admin artwork] load run_uid=%s failed: %v", uid, err)
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load artwork"})
			return
		}
	}

	var artifact model.ProbeArtifact
	hasArtifact := true
	if err := h.db.WithContext(ctx).Where("run_uid = ?", uid).First(&artifact).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			hasArtifact = false
		} else {
			log.Printf("[admin artifact] load run_uid=%s failed: %v", uid, err)
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load probe artifact"})
			return
		}
	}

	if !hasArt && !hasArtifact {
		c.JSON(http.StatusNotFound, gin.H{"error": "artwork not found for this probe run"})
		return
	}

	checks := []probe.PandaCheckItem{}
	if hasArt {
		_ = json.Unmarshal([]byte(art.ChecksJSON), &checks)
		if checks == nil {
			checks = []probe.PandaCheckItem{}
		}
	}

	createdAt := art.CreatedAt
	if !hasArt {
		createdAt = artifact.CreatedAt
	}

	c.JSON(http.StatusOK, gin.H{
		"runUid":           uid,
		"model":            art.Model,
		"title":            art.SceneTitle,
		"subtitle":         art.SceneSubtitle,
		"requiredProps":    art.RequiredProps,
		"passed":           art.Passed,
		"score":            art.Score,
		"svgElementsCount": art.SVGElementsCount,
		"reasoningTokens":  art.ReasoningTokens,
		"outputTokens":     art.OutputTokens,
		"sanitizedSvg":     art.SanitizedSVG,
		"judgeUsed":        art.JudgeUsed,
		"judgeModel":       art.JudgeModel,
		"judgeReason":      art.JudgeReason,
		"checks":           checks,
		"prompt":           artifact.Prompt,
		"rawOutput":        artifact.RawOutput,
		"finishReason":     artifact.FinishReason,
		"auditError":       artifact.AuditError,
		"createdAt":        createdAt,
	})
}

func (h *AdminHandler) deleteProbeRunsAndRecompute(ctx context.Context, targets []model.ProbeRun) (int, int, error) {
	if len(targets) == 0 {
		return 0, 0, nil
	}
	uids := make([]string, 0, len(targets))
	seenUID := make(map[string]struct{}, len(targets))
	affectedChSet := make(map[uint]struct{})
	for _, r := range targets {
		if r.RunUID != "" {
			if _, ok := seenUID[r.RunUID]; !ok {
				seenUID[r.RunUID] = struct{}{}
				uids = append(uids, r.RunUID)
			}
		}
		if r.ChannelID > 0 {
			affectedChSet[r.ChannelID] = struct{}{}
		}
	}
	if len(uids) == 0 {
		return 0, 0, nil
	}

	const chunkSize = 500
	if err := h.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for start := 0; start < len(uids); start += chunkSize {
			end := start + chunkSize
			if end > len(uids) {
				end = len(uids)
			}
			batch := uids[start:end]
			// H3: Match review transaction table order (probe_runs -> panda_artworks -> probe_artifacts)
			// to avoid lock-order inversion deadlocks under PostgreSQL concurrency.
			if err := tx.Where("run_uid IN ?", batch).Delete(&model.ProbeRun{}).Error; err != nil {
				return err
			}
			if err := tx.Where("run_uid IN ?", batch).Delete(&model.PandaArtwork{}).Error; err != nil {
				return err
			}
			if err := tx.Where("run_uid IN ?", batch).Delete(&model.ProbeArtifact{}).Error; err != nil {
				return err
			}
		}
		// Also recompute affected channels atomically inside the delete transaction (R2-H2).
		return h.recomputeChannelsTx(tx, affectedChSet)
	}); err != nil {
		return 0, 0, err
	}

	if h.aggregator != nil {
		h.aggregator.InvalidateCache()
	}
	return len(uids), len(affectedChSet), nil
}

func (h *AdminHandler) DeleteProbeRun(c *gin.Context) {
	uid := strings.TrimSpace(c.Param("uid"))
	if uid == "" || len(uid) > 64 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid run uid"})
		return
	}
	ctx := c.Request.Context()
	var run model.ProbeRun
	if err := h.db.WithContext(ctx).Select("id", "run_uid", "channel_id").Where("run_uid = ?", uid).First(&run).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "probe run not found"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load probe run"})
		return
	}
	deleted, affected, err := h.deleteProbeRunsAndRecompute(ctx, []model.ProbeRun{run})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to delete probe run: " + err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"deleted":          deleted,
		"affectedChannels": affected,
	})
}

func (h *AdminHandler) BatchDeleteProbeRuns(c *gin.Context) {
	var req struct {
		RunUIDs   []string `json:"runUids"`
		Suite     string   `json:"suite"`
		Verdict   string   `json:"verdict"`
		GroupID   int64    `json:"groupId"`
		ChannelID uint     `json:"channelId"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid batch delete payload: " + err.Error()})
		return
	}

	cleanUIDs := make([]string, 0, len(req.RunUIDs))
	for _, u := range req.RunUIDs {
		u = strings.TrimSpace(u)
		if u != "" && len(u) <= 64 {
			cleanUIDs = append(cleanUIDs, u)
		}
	}
	if len(req.RunUIDs) > 0 && len(cleanUIDs) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "runUids contains no valid run ids"})
		return
	}
	if len(cleanUIDs) > 500 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "too many runUids in a single request (max 500)"})
		return
	}
	suite := strings.TrimSpace(req.Suite)
	verdict := strings.TrimSpace(req.Verdict)

	if suite != "" && suite != "candy" && suite != "panda" {
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("unsupported suite %q", suite)})
		return
	}
	if verdict != "" && verdict != "pass" && verdict != "warn" && verdict != "degraded" && verdict != "infra_error" {
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("unsupported verdict %q", verdict)})
		return
	}
	if len(cleanUIDs) == 0 && suite == "" && verdict == "" && req.GroupID <= 0 && req.ChannelID == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "at least one runUid or filter criterion is required"})
		return
	}

	ctx := c.Request.Context()
	q := h.db.WithContext(ctx).Model(&model.ProbeRun{}).Select("id", "run_uid", "channel_id")
	if len(cleanUIDs) > 0 {
		q = q.Where("run_uid IN ?", cleanUIDs)
	}
	if suite != "" {
		q = q.Where("suite = ?", suite)
	}
	if verdict != "" {
		q = q.Where("verdict = ?", verdict)
	}
	if req.GroupID > 0 {
		q = q.Where("sub2_group_id = ?", req.GroupID)
	}
	if req.ChannelID > 0 {
		q = q.Where("channel_id = ?", req.ChannelID)
	}

	var targets []model.ProbeRun
	if err := q.Find(&targets).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to query probe runs"})
		return
	}

	deleted, affected, err := h.deleteProbeRunsAndRecompute(ctx, targets)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to batch delete probe runs: " + err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"deleted":          deleted,
		"affectedChannels": affected,
	})
}

func (h *AdminHandler) IssueEmbedToken(c *gin.Context) {
	var req struct {
		UserID int64  `json:"userId"`
		Role   string `json:"role"`
		TTLSec int64  `json:"ttlSeconds"`
	}
	_ = c.ShouldBindJSON(&req)
	if req.Role == "" {
		req.Role = "user"
	}
	if req.TTLSec <= 0 || req.TTLSec > 3600 {
		req.TTLSec = 600
	}
	exp := time.Now().UTC().Unix() + req.TTLSec
	token, err := crypto.SignEmbedToken(h.cfg.EmbedSecret, crypto.EmbedClaims{
		UserID: req.UserID,
		Role:   req.Role,
		Exp:    exp,
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"embedToken": token,
		"expiresAt":  exp,
	})
}

func (h *AdminHandler) getVisionJudgeDTO(ctx context.Context) (gin.H, error) {
	var cfg model.VisionJudgeConfig
	err := h.db.WithContext(ctx).Order("id ASC").First(&cfg).Error
	if err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		}
		return gin.H{
			"enabled":      false,
			"baseUrl":      "https://api.openai.com",
			"apiKeyMasked": "",
			"hasApiKey":    false,
			"model":        "gpt-4.1-mini",
			"minScore":     70,
			"timeoutSec":   30,
		}, nil
	}
	masked := ""
	if k, decErr := h.cipher.Decrypt(cfg.APIKeyEnc); decErr == nil && k != "" {
		masked = crypto.MaskSecret(k)
	}
	return gin.H{
		"enabled":      cfg.Enabled,
		"baseUrl":      cfg.BaseURL,
		"apiKeyMasked": masked,
		"hasApiKey":    masked != "",
		"model":        cfg.Model,
		"minScore":     cfg.MinScore,
		"timeoutSec":   cfg.TimeoutSec,
	}, nil
}

func parseUintParam(c *gin.Context, name string) (uint, error) {
	v, err := strconv.ParseUint(c.Param(name), 10, 64)
	if err != nil || v == 0 {
		return 0, errors.New("invalid uint")
	}
	return uint(v), nil
}

// maskPGDSN parses Postgres URL or KV DSNs using pgx's native libpq parser and fails closed on
// unparseable input so password characters (including @, ?, quotes, spaces) can NEVER leak (P0-02).
func maskPGDSN(dsn string) string {
	trimmed := strings.TrimSpace(dsn)
	if trimmed == "" {
		return ""
	}
	// Fail closed on URL DSNs with multiple '@' (e.g. unescaped '@' inside password) so no password fragment can ever become Host.
	if strings.Contains(trimmed, "://") && strings.Count(trimmed, "@") > 1 {
		return "postgres://***masked***"
	}
	cfg, err := pgx.ParseConfig(trimmed)
	if err != nil || strings.TrimSpace(cfg.Host) == "" {
		return "postgres://***masked***"
	}
	userPart := ""
	if cfg.User != "" {
		userPart = cfg.User + ":••••@"
	}
	hostPart := cfg.Host
	if cfg.Port > 0 {
		hostPart = fmt.Sprintf("%s:%d", cfg.Host, cfg.Port)
	}
	dbPart := ""
	if cfg.Database != "" {
		dbPart = "/" + cfg.Database
	}
	return fmt.Sprintf("postgres://%s%s%s", userPart, hostPart, dbPart)
}

func isUniqueConstraintErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, gorm.ErrDuplicatedKey) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique constraint failed") ||
		strings.Contains(msg, "duplicate key value") ||
		strings.Contains(msg, "sqlstate 23505")
}
