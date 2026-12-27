package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"sub2-hub/internal/config"
	"sub2-hub/internal/crypto"
	"sub2-hub/internal/model"
	"sub2-hub/internal/service"
	"sub2-hub/internal/sub2"
)

type AdminHandler struct {
	cfg        *config.Config
	db         *gorm.DB
	cipher     *crypto.Cipher
	reader     sub2.Reader
	syncSvc    *service.SyncService
	runner     *service.ProbeRunner
	aggregator *service.AggregatorService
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
		cfg:        cfg,
		db:         db,
		cipher:     cipher,
		reader:     reader,
		syncSvc:    syncSvc,
		runner:     runner,
		aggregator: aggregator,
	}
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
	if err := h.db.WithContext(ctx).Order("sub2_group_id ASC").Find(&policies).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	var channels []model.ChannelConfig
	if err := h.db.WithContext(ctx).Order("sub2_group_id ASC, sub2_account_id ASC").Find(&channels).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	channelsByGroup := make(map[int64][]gin.H)
	policyMap := make(map[int64]model.Sub2GroupPolicy, len(policies))
	for _, p := range policies {
		policyMap[p.Sub2GroupID] = p
	}
	for _, ch := range channels {
		p := policyMap[ch.Sub2GroupID]
		channelsByGroup[ch.Sub2GroupID] = append(channelsByGroup[ch.Sub2GroupID], gin.H{
			"id":                 ch.ID,
			"sub2AccountId":      ch.Sub2AccountID,
			"groupId":            ch.Sub2GroupID,
			"name":               ch.Name,
			"accountType":        ch.AccountType,
			"baseUrl":            ch.BaseURLDisplay,
			"proxyLabel":         ch.ProxyLabel,
			"modelMappingHint":   ch.ModelMappingHint,
			"sub2Status":         ch.Sub2Status,
			"sub2Schedulable":    ch.Sub2Schedulable,
			"weight":             ch.Weight,
			"probeEnabled":       ch.ProbeEnabled,
			"excludedFromPublic": ch.ExcludedFromPublic,
			"skipReason":         service.ChannelSkipReason(p, ch),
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
		chs := channelsByGroup[p.Sub2GroupID]
		if chs == nil {
			chs = []gin.H{}
		}
		groupDTOs = append(groupDTOs, gin.H{
			"id":           p.ID,
			"sourceId":     p.SourceID,
			"sourceName":   sourceNameByID[p.SourceID],
			"sub2GroupId":  p.Sub2GroupID,
			"groupName":    p.GroupName,
			"displayAlias": p.DisplayAlias,
			"platform":     p.Platform,
			"enabled":      p.Enabled,
			"probeConfig": gin.H{
				"targetModel":          p.TargetModel,
				"apiMode":              p.APIMode,
				"reasoningEffort":      p.ReasoningEffort,
				"minReasoningTokens":   p.MinReasoningTokens,
				"scheduleMode":         p.ScheduleMode,
				"intervalMinutes":      p.IntervalMinutes,
				"windowStart":          p.WindowStart,
				"windowEnd":            p.WindowEnd,
				"fixedTimes":           service.ParseStringSliceJSON(p.FixedTimesJSON),
				"enablePandaProbe":     p.EnablePandaProbe,
				"pandaIntervalMinutes": p.PandaIntervalMinutes,
				"pandaCustomTheme":     p.PandaCustomTheme,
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

	var vlines []model.VirtualLine
	_ = h.db.WithContext(ctx).Order("display_order ASC, id ASC").Find(&vlines).Error
	var bindings []model.VirtualLineBinding
	_ = h.db.WithContext(ctx).Find(&bindings).Error
	bindingsByLine := make(map[uint][]gin.H)
	for _, b := range bindings {
		bindingsByLine[b.VirtualLineID] = append(bindingsByLine[b.VirtualLineID], gin.H{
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

	publicSummaries, _ := h.aggregator.BuildPublicLines(ctx, true)

	var runs []model.ProbeRun
	_ = h.db.WithContext(ctx).Order("created_at DESC").Limit(50).Find(&runs).Error
	runDTOs := make([]gin.H, 0, len(runs))
	for _, r := range runs {
		var snapshot any
		_ = json.Unmarshal([]byte(r.SnapshotJSON), &snapshot)
		runDTOs = append(runDTOs, gin.H{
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
			"totalMs":         r.TotalMs,
			"httpStatus":      r.HTTPStatus,
			"redFlags":        service.ParseStringSliceJSON(r.RedFlagsJSON),
			"errorMessage":    r.ErrorMessage,
			"snapshot":        snapshot,
			"createdAt":       r.CreatedAt,
		})
	}

	judgeDTO := h.getVisionJudgeDTO(ctx)

	c.JSON(http.StatusOK, gin.H{
		"sources":         sourceDTOs,
		"groups":          groupDTOs,
		"virtualLines":    vlineDTOs,
		"publicSummaries": publicSummaries,
		"probeRuns":       runDTOs,
		"visionJudge":     judgeDTO,
	})
}

func (h *AdminHandler) UpsertSource(c *gin.Context) {
	var req struct {
		ID            uint   `json:"id"`
		Name          string `json:"name" binding:"required"`
		BaseURL       string `json:"baseUrl"`
		ReadonlyPGDSN string `json:"readonlyPgDsn"`
		Enabled       *bool  `json:"enabled"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	var src model.Sub2Source
	if req.ID > 0 {
		if err := h.db.WithContext(c.Request.Context()).First(&src, req.ID).Error; err != nil {
			c.JSON(http.StatusNotFound, gin.H{"error": "source not found"})
			return
		}
	} else {
		_ = h.db.WithContext(c.Request.Context()).Where("name = ?", req.Name).First(&src).Error
	}

	var oldDSN string
	if src.ID > 0 && src.ReadonlyPGDSNEnc != "" {
		oldDSN, _ = h.cipher.Decrypt(src.ReadonlyPGDSNEnc)
	}

	src.Name = strings.TrimSpace(req.Name)
	src.BaseURL = strings.TrimSpace(req.BaseURL)
	if req.Enabled != nil {
		src.Enabled = *req.Enabled
	} else if src.ID == 0 {
		src.Enabled = true
	}
	if strings.TrimSpace(req.ReadonlyPGDSN) != "" {
		enc, err := h.cipher.Encrypt(strings.TrimSpace(req.ReadonlyPGDSN))
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "encrypt dsn failed"})
			return
		}
		src.ReadonlyPGDSNEnc = enc
		if oldDSN != "" && oldDSN != strings.TrimSpace(req.ReadonlyPGDSN) {
			h.reader.EvictDSN(oldDSN)
		}
	}

	if err := h.db.WithContext(c.Request.Context()).Save(&src).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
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
		EnablePandaProbe     *bool    `json:"enablePandaProbe"`
		PandaIntervalMinutes *int     `json:"pandaIntervalMinutes"`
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
	if req.APIMode != nil && (*req.APIMode == "responses" || *req.APIMode == "chat_completions") {
		updates["api_mode"] = *req.APIMode
	}
	if req.ReasoningEffort != nil {
		updates["reasoning_effort"] = strings.TrimSpace(*req.ReasoningEffort)
	}
	if req.MinReasoningTokens != nil && *req.MinReasoningTokens >= 0 {
		updates["min_reasoning_tokens"] = *req.MinReasoningTokens
	}
	if req.ScheduleMode != nil && (*req.ScheduleMode == "interval" || *req.ScheduleMode == "window" || *req.ScheduleMode == "fixed_times") {
		updates["schedule_mode"] = *req.ScheduleMode
	}
	if req.IntervalMinutes != nil && *req.IntervalMinutes >= 5 {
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
	if req.EnablePandaProbe != nil {
		updates["enable_panda_probe"] = *req.EnablePandaProbe
	}
	if req.PandaIntervalMinutes != nil && *req.PandaIntervalMinutes >= 30 {
		updates["panda_interval_minutes"] = *req.PandaIntervalMinutes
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
		if req.FilterRules.NewChannelPolicy != nil && (*req.FilterRules.NewChannelPolicy == "manual" || *req.FilterRules.NewChannelPolicy == "auto") {
			updates["new_channel_policy"] = *req.FilterRules.NewChannelPolicy
		}
		if req.FilterRules.ExcludeKeywords != nil {
			updates["exclude_keywords_json"] = service.MarshalStringSliceJSON(req.FilterRules.ExcludeKeywords)
		}
	}

	// Targeted Updates ONLY on user-editable fields so scheduler timestamps are never overwritten!
	if len(updates) > 0 {
		if err := h.db.WithContext(c.Request.Context()).Model(&policy).Updates(updates).Error; err != nil {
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
		Suite string `json:"suite"`
		Force bool   `json:"force"`
	}
	_ = c.ShouldBindJSON(&req)
	suite := strings.TrimSpace(req.Suite)
	if suite == "" {
		suite = "candy"
	}

	run, err := h.runner.RunChannelProbe(c.Request.Context(), id, suite, req.Force)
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
		Sub2GroupIDs           []int64  `json:"sub2GroupIds"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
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
		if req.Sub2GroupIDs != nil {
			if err := tx.Where("virtual_line_id = ?", line.ID).Delete(&model.VirtualLineBinding{}).Error; err != nil {
				return err
			}
			for _, gid := range req.Sub2GroupIDs {
				b := model.VirtualLineBinding{
					VirtualLineID:   line.ID,
					Sub2GroupID:     gid,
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
	c.JSON(http.StatusOK, h.getVisionJudgeDTO(c.Request.Context()))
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
	c.JSON(http.StatusOK, h.getVisionJudgeDTO(c.Request.Context()))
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

func (h *AdminHandler) getVisionJudgeDTO(ctx context.Context) gin.H {
	var cfg model.VisionJudgeConfig
	err := h.db.WithContext(ctx).Order("id ASC").First(&cfg).Error
	if err != nil {
		return gin.H{
			"enabled":      false,
			"baseUrl":      "https://api.openai.com",
			"apiKeyMasked": "",
			"hasApiKey":    false,
			"model":        "gpt-4.1-mini",
			"minScore":     70,
			"timeoutSec":   30,
		}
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
	}
}

func parseUintParam(c *gin.Context, name string) (uint, error) {
	v, err := strconv.ParseUint(c.Param(name), 10, 64)
	if err != nil || v == 0 {
		return 0, errors.New("invalid uint")
	}
	return uint(v), nil
}

func maskPGDSN(dsn string) string {
	// Mask password in postgres://user:pass@host/db
	if idx := strings.Index(dsn, "://"); idx >= 0 {
		rest := dsn[idx+3:]
		if at := strings.Index(rest, "@"); at >= 0 {
			userInfo := rest[:at]
			hostPart := rest[at+1:]
			if q := strings.Index(hostPart, "?"); q >= 0 {
				hostPart = hostPart[:q]
			}
			if colon := strings.Index(userInfo, ":"); colon >= 0 {
				return dsn[:idx+3] + userInfo[:colon] + ":••••@" + hostPart
			}
		}
	}
	// Mask keyword/value format: host=... password=...
	if strings.Contains(strings.ToLower(dsn), "password=") {
		parts := strings.Fields(dsn)
		for i, p := range parts {
			if strings.HasPrefix(strings.ToLower(p), "password=") {
				parts[i] = "password=••••"
			}
		}
		return strings.Join(parts, " ")
	}
	return crypto.MaskSecret(dsn)
}
