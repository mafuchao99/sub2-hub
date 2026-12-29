package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"sub2-hub/internal/config"
	"sub2-hub/internal/crypto"
	"sub2-hub/internal/db"
	"sub2-hub/internal/model"
	"sub2-hub/internal/probe"
	"sub2-hub/internal/service"
	"sub2-hub/internal/sub2"
)

func setupTestRouter(t *testing.T, requireEmbedToken bool) (*gin.Engine, *config.Config, *service.AggregatorService, func() *model.Sub2GroupPolicy, *model.PandaArtwork, func(uint, int64) uint) {
	t.Helper()
	gin.SetMode(gin.TestMode)

	cfg := &config.Config{
		DatabaseDriver:        "sqlite",
		DatabaseDSN:           ":memory:",
		AdminToken:            "test-admin-token-123456",
		EmbedSecret:           "test-embed-secret-123456",
		EncryptionKey:         "test-encryption-key-32-bytes!!!!",
		RequireEmbedToken:     requireEmbedToken,
		AllowedFrameAncestors: "'self'",
		Location:              time.UTC,
	}

	gdb, err := db.Open(cfg)
	require.NoError(t, err)

	cipher := crypto.NewCipher(cfg.EncryptionKey)
	reader := sub2.NewPGReader()
	t.Cleanup(reader.Close)

	syncSvc := service.NewSyncService(gdb, cipher, reader)
	agg := service.NewAggregatorService(gdb, cfg.Location)
	runner := service.NewProbeRunner(gdb, cipher, reader, probe.NewOpenAIClient(5*time.Second), nil, nil, 2)
	runner.SetAggregator(agg)

	src := model.Sub2Source{Name: "s1", Enabled: true}
	require.NoError(t, gdb.Create(&src).Error)

	policy := model.Sub2GroupPolicy{
		SourceID:             src.ID,
		Sub2GroupID:          10,
		GroupName:            "group-10",
		DisplayAlias:         "Group 10",
		Platform:             "openai",
		TargetModel:          "gpt-6.3-astra",
		APIMode:              "responses",
		ReasoningEffort:      "high",
		MinReasoningTokens:   80,
		ScheduleMode:         "window",
		IntervalMinutes:      60,
		WindowStart:          "09:00",
		WindowEnd:            "23:00",
		FixedTimesJSON:       `["09:00"]`,
		EnablePandaProbe:     true,
		PandaIntervalMinutes: 120,
		PandaSampleMode:      "rotate",
		OnlyAPIKey:           true,
		OnlySchedulable:      true,
		NewChannelPolicy:     "manual",
		ExcludeKeywordsJSON:  `[]`,
		NewAPIChannelIDsJSON: `[]`,
		Enabled:              true,
	}
	require.NoError(t, gdb.Create(&policy).Error)

	run := model.ProbeRun{
		RunUID:         "pr_testpanda01",
		SourceID:       src.ID,
		Sub2GroupID:    10,
		ChannelID:      1,
		Sub2AccountID:  101,
		ChannelName:    "ch-1",
		GroupName:      "group-10",
		Suite:          "panda",
		RequestedModel: "gpt-6.3-astra",
		ResponseModel:  "gpt-6.3-astra",
		Verdict:        "pass",
		TotalScore:     95.0,
		RedFlagsJSON:   "[]",
		SnapshotJSON:   `{"panda":{"seed":"panda-abc","scene_title":"林风，慢慢骑。"}}`,
		CreatedAt:      time.Now().UTC(),
	}
	require.NoError(t, gdb.Create(&run).Error)

	art := model.PandaArtwork{
		RunUID:           "pr_testpanda01",
		Sub2GroupID:      10,
		ChannelID:        1,
		Model:            "gpt-6.3-astra",
		SceneTitle:       "林风，慢慢骑。",
		SceneSubtitle:    "一只大熊猫的滨海单车漫游",
		RequiredProps:    "红围巾 · 竹笋",
		Passed:           true,
		Score:            95.0,
		SVGElementsCount: 32,
		ReasoningTokens:  200,
		OutputTokens:     1200,
		SanitizedSVG:     `<svg viewBox="0 0 800 500" xmlns="http://www.w3.org/2000/svg"><rect width="800" height="500"/></svg>`,
		ChecksJSON:       `[{"label":"SVG 语法","passed":true,"detail":"ok"}]`,
		CreatedAt:        time.Now().UTC(),
	}
	require.NoError(t, gdb.Create(&art).Error)

	// Seed 60 newer candy runs so overview MUST still return the older panda run (separate suite queries)
	now := time.Now().UTC()
	for i := 0; i < 60; i++ {
		require.NoError(t, gdb.Create(&model.ProbeRun{
			RunUID:         fmt.Sprintf("pr_candy_%03d", i),
			SourceID:       src.ID,
			Sub2GroupID:    10,
			ChannelID:      1,
			Sub2AccountID:  101,
			ChannelName:    "ch-1",
			GroupName:      "group-10",
			Suite:          "candy",
			RequestedModel: "gpt-6.3-astra",
			ResponseModel:  "gpt-6.3-astra",
			Verdict:        "pass",
			TotalScore:     95.0,
			RedFlagsJSON:   "[]",
			SnapshotJSON:   "{}",
			CreatedAt:      now.Add(time.Duration(i+1) * time.Second),
		}).Error)
	}

	// Seed a legacy binding (PolicyID == 0) on sub2_group_id=10 to verify GetOverview resolves lowest policy ID deterministically.
	legacyVL := model.VirtualLine{Slug: "legacy-line", Name: "Legacy Line", VisibleToPublic: true, HealthyWeightThreshold: 0.7, HealthyScoreThreshold: 85}
	require.NoError(t, gdb.Create(&legacyVL).Error)
	require.NoError(t, gdb.Create(&model.VirtualLineBinding{VirtualLineID: legacyVL.ID, PolicyID: 0, Sub2GroupID: 10, Weight: 100, IncludeInPublic: true}).Error)

	router := NewRouter(cfg, NewPublicHandler(agg), NewAdminHandler(cfg, gdb, cipher, reader, syncSvc, runner, agg), nil)
	loadPolicy := func() *model.Sub2GroupPolicy {
		var p model.Sub2GroupPolicy
		require.NoError(t, gdb.First(&p, policy.ID).Error)
		return &p
	}
	addDuplicateSourcePolicy := func(sourceNum uint, sub2GroupID int64) uint {
		s := model.Sub2Source{Name: fmt.Sprintf("extra-src-%d", sourceNum), Enabled: true}
		require.NoError(t, gdb.Create(&s).Error)
		p := model.Sub2GroupPolicy{
			SourceID: s.ID, Sub2GroupID: sub2GroupID, GroupName: "dup-group", DisplayAlias: "Dup Group",
			Platform: "openai", TargetModel: "gpt-6.3-astra", APIMode: "responses", ReasoningEffort: "high",
			MinReasoningTokens: 80, ScheduleMode: "interval", IntervalMinutes: 60, WindowStart: "09:00", WindowEnd: "23:00",
			FixedTimesJSON: "[]", EnablePandaProbe: true, PandaIntervalMinutes: 120, PandaSampleMode: "rotate",
			OnlyAPIKey: true, OnlySchedulable: true, NewChannelPolicy: "manual", ExcludeKeywordsJSON: "[]",
			NewAPIChannelIDsJSON: "[]", Enabled: true,
		}
		require.NoError(t, gdb.Create(&p).Error)
		return p.ID
	}
	return router, cfg, agg, loadPolicy, &art, addDuplicateSourcePolicy
}

func TestEmbedTokenFlowAndAdminArtworkEndpoint(t *testing.T) {
	router, cfg, _, loadPolicy, art, addDupPolicy := setupTestRouter(t, true)

	// 1. Public lines without embed_token fails with 401 missing embed_token
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/public/lines", nil)
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Contains(t, w.Body.String(), "missing embed_token")

	// 2. Admin issues short-lived embed token -> public lines succeeds with 200
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/admin/embed-token", bytes.NewBufferString(`{"role":"admin_preview","ttlSeconds":300}`))
	req.Header.Set("Authorization", "Bearer "+cfg.AdminToken)
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	var tokenResp struct {
		EmbedToken string `json:"embedToken"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &tokenResp))
	require.NotEmpty(t, tokenResp.EmbedToken)

	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/public/lines", nil)
	req.Header.Set("X-Embed-Token", tokenResp.EmbedToken)
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code)

	// 3. Admin overview exposes hasArtwork and pandaSampleMode
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/admin/overview", nil)
	req.Header.Set("Authorization", "Bearer "+cfg.AdminToken)
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `"hasArtwork":true`)
	assert.Contains(t, w.Body.String(), `"pandaSampleMode":"rotate"`)

	// 4. Admin run artwork endpoint enforces strict admin auth (401 on missing/wrong/embed-only token)
	for _, tc := range []struct {
		name   string
		header string
		val    string
	}{
		{"no auth", "", ""},
		{"wrong admin token", "Authorization", "Bearer wrong-token"},
		{"embed token only", "X-Embed-Token", tokenResp.EmbedToken},
	} {
		w = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodGet, "/api/admin/runs/"+art.RunUID+"/artwork", nil)
		if tc.header != "" {
			req.Header.Set(tc.header, tc.val)
		}
		router.ServeHTTP(w, req)
		assert.Equal(t, http.StatusUnauthorized, w.Code, tc.name)
	}

	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/admin/runs/"+art.RunUID+"/artwork", nil)
	req.Header.Set("Authorization", "Bearer "+cfg.AdminToken)
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	var artResp struct {
		RunUID       string `json:"runUid"`
		SanitizedSVG string `json:"sanitizedSvg"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &artResp))
	assert.Equal(t, art.RunUID, artResp.RunUID)
	assert.Contains(t, artResp.SanitizedSVG, `<svg viewBox=`)

	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/admin/runs/pr_missing/artwork", nil)
	req.Header.Set("Authorization", "Bearer "+cfg.AdminToken)
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusNotFound, w.Code)

	// 5. Update group policy strictly validates all enum/range inputs and rejects invalid payloads with 400
	invalidPayloads := []string{
		`{"pandaSampleMode":"invalid"}`,
		`{"minReasoningTokens":-5}`,
		`{"minReasoningTokens":2000}`,
		`{"scheduleMode":"bogus","enabled":true}`,
		`{"apiMode":"legacy"}`,
		`{"reasoningEffort":"ultra_bogus"}`,
		`{"intervalMinutes":2}`,
		`{"pandaIntervalMinutes":10}`,
		`{"filterRules":{"newChannelPolicy":"invalid"}}`,
	}
	for _, body := range invalidPayloads {
		w = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPut, "/api/admin/groups/1/policy", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+cfg.AdminToken)
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(w, req)
		assert.Equal(t, http.StatusBadRequest, w.Code, "expected 400 for payload: %s", body)
	}

	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPut, "/api/admin/groups/1/policy", bytes.NewBufferString(`{"enabled":false,"minReasoningTokens":0,"pandaSampleMode":"all"}`))
	req.Header.Set("Authorization", "Bearer "+cfg.AdminToken)
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	updated := loadPolicy()
	assert.False(t, updated.Enabled)
	assert.Equal(t, 0, updated.MinReasoningTokens)
	assert.Equal(t, "all", updated.PandaSampleMode)

	// 6. Multi-source same sub2_group_id virtual line binding rejects ambiguous legacy sub2GroupIds and accepts explicit policyIds!
	dupPolicyID := addDupPolicy(2, 10)
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/admin/virtual-lines", bytes.NewBufferString(`{"slug":"ambig","name":"Ambiguous","sub2GroupIds":[10]}`))
	req.Header.Set("Authorization", "Bearer "+cfg.AdminToken)
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "ambiguous")

	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/admin/virtual-lines", bytes.NewBufferString(fmt.Sprintf(`{"slug":"explicit-src2","name":"Explicit Src2","policyIds":[%d]}`, dupPolicyID)))
	req.Header.Set("Authorization", "Bearer "+cfg.AdminToken)
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	// 7. Overview must return resolved effective policyId (=1, lowest ID) for legacy PolicyID==0 binding even with dupPolicyID present!
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/admin/overview", nil)
	req.Header.Set("Authorization", "Bearer "+cfg.AdminToken)
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	var ov struct {
		VirtualLines []struct {
			Slug     string `json:"slug"`
			Bindings []struct {
				PolicyID    uint  `json:"policyId"`
				Sub2GroupID int64 `json:"sub2GroupId"`
			} `json:"bindings"`
		} `json:"virtualLines"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &ov))
	foundLegacy := false
	for _, l := range ov.VirtualLines {
		if l.Slug == "legacy-line" {
			foundLegacy = true
			require.Len(t, l.Bindings, 1)
			assert.Equal(t, uint(1), l.Bindings[0].PolicyID, "legacy binding must deterministically resolve to lowest policy ID")
		}
	}
	assert.True(t, foundLegacy)
}

func TestOverviewExcludesRemovedGroupsAndChannelsAndExposesSub2Status(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{
		DatabaseDriver:        "sqlite",
		DatabaseDSN:           ":memory:",
		AdminToken:            "test-admin-token-123456",
		EmbedSecret:           "test-embed-secret-123456",
		EncryptionKey:         "test-encryption-key-32-bytes!!!!",
		RequireEmbedToken:     false,
		AllowedFrameAncestors: "'self'",
		Location:              time.UTC,
	}
	gdb, err := db.Open(cfg)
	require.NoError(t, err)
	cipher := crypto.NewCipher(cfg.EncryptionKey)
	reader := sub2.NewPGReader()
	t.Cleanup(reader.Close)

	syncSvc := service.NewSyncService(gdb, cipher, reader)
	agg := service.NewAggregatorService(gdb, cfg.Location)
	runner := service.NewProbeRunner(gdb, cipher, reader, probe.NewOpenAIClient(5*time.Second), nil, nil, 2)
	router := NewRouter(cfg, NewPublicHandler(agg), NewAdminHandler(cfg, gdb, cipher, reader, syncSvc, runner, agg), nil)

	src := model.Sub2Source{Name: "s1", Enabled: true}
	require.NoError(t, gdb.Create(&src).Error)

	activePolicy := model.Sub2GroupPolicy{
		SourceID: src.ID, Sub2GroupID: 10, GroupName: "g-active", DisplayAlias: "Active Group",
		Platform: "openai", Sub2Status: "active", TargetModel: "gpt-6.3-astra", APIMode: "responses",
		ReasoningEffort: "high", MinReasoningTokens: 80, ScheduleMode: "window", IntervalMinutes: 30,
		WindowStart: "09:00", WindowEnd: "23:00", FixedTimesJSON: "[]", EnablePandaProbe: true,
		PandaIntervalMinutes: 120, PandaSampleMode: "rotate", OnlyAPIKey: true, OnlySchedulable: true,
		NewChannelPolicy: "manual", ExcludeKeywordsJSON: "[]", NewAPIChannelIDsJSON: "[]", Enabled: true,
	}
	inactivePolicy := activePolicy
	inactivePolicy.Sub2GroupID = 11
	inactivePolicy.GroupName = "g-inactive"
	inactivePolicy.DisplayAlias = "Inactive Group"
	inactivePolicy.Sub2Status = "inactive"
	inactivePolicy.Enabled = false

	removedPolicy := activePolicy
	removedPolicy.Sub2GroupID = 12
	removedPolicy.GroupName = "g-removed"
	removedPolicy.DisplayAlias = "Removed Group"
	removedPolicy.Sub2Status = "removed"
	removedPolicy.Enabled = false

	require.NoError(t, gdb.Create(&activePolicy).Error)
	require.NoError(t, gdb.Create(&inactivePolicy).Error)
	require.NoError(t, gdb.Create(&removedPolicy).Error)

	require.NoError(t, gdb.Create(&model.ChannelConfig{
		SourceID: src.ID, Sub2GroupID: 10, Sub2AccountID: 101, Name: "keep-ch",
		AccountType: "apikey", BaseURLDisplay: "https://api.example.com", ProxyLabel: "直连",
		Sub2Status: "active", Sub2Schedulable: true, Weight: 50, ProbeEnabled: true,
		LastStatus: "healthy", RedFlagsJSON: "[]",
	}).Error)
	require.NoError(t, gdb.Create(&model.ChannelConfig{
		SourceID: src.ID, Sub2GroupID: 10, Sub2AccountID: 102, Name: "deleted-ch",
		AccountType: "apikey", BaseURLDisplay: "https://deleted.example.com", ProxyLabel: "直连",
		Sub2Status: "removed", Sub2Schedulable: false, Weight: 50, ProbeEnabled: false,
		LastStatus: "skipped", RedFlagsJSON: "[]",
	}).Error)
	require.NoError(t, gdb.Create(&model.ChannelConfig{
		SourceID: src.ID, Sub2GroupID: 10, Sub2AccountID: 103, Name: "oauth-ch",
		AccountType: "oauth", BaseURLDisplay: "oauth://openai", ProxyLabel: "直连",
		Sub2Status: "active", Sub2Schedulable: true, Weight: 50, ProbeEnabled: false,
		LastStatus: "skipped", RedFlagsJSON: "[]",
	}).Error)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/admin/overview", nil)
	req.Header.Set("Authorization", "Bearer "+cfg.AdminToken)
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	var resp struct {
		Groups []struct {
			Sub2GroupID int64  `json:"sub2GroupId"`
			Sub2Status  string `json:"sub2Status"`
			Channels    []struct {
				Sub2AccountID int64  `json:"sub2AccountId"`
				Sub2Status    string `json:"sub2Status"`
				SkipReason    string `json:"skipReason"`
			} `json:"channels"`
		} `json:"groups"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Len(t, resp.Groups, 2, "removed group must be hidden from admin overview")
	assert.Equal(t, int64(10), resp.Groups[0].Sub2GroupID)
	assert.Equal(t, "active", resp.Groups[0].Sub2Status)
	assert.Equal(t, int64(11), resp.Groups[1].Sub2GroupID)
	assert.Equal(t, "inactive", resp.Groups[1].Sub2Status)

	require.Len(t, resp.Groups[0].Channels, 2, "removed channel must be hidden from admin overview")
	assert.Equal(t, int64(101), resp.Groups[0].Channels[0].Sub2AccountID)
	assert.Empty(t, resp.Groups[0].Channels[0].SkipReason)
	assert.Equal(t, int64(103), resp.Groups[0].Channels[1].Sub2AccountID)
	assert.Contains(t, resp.Groups[0].Channels[1].SkipReason, "非 apikey")
}

func TestAdminRunArtworkReturnsRawCaptureWithoutSanitizedArtwork(t *testing.T) {
	cfg := &config.Config{
		DatabaseDriver:        "sqlite",
		DatabaseDSN:           ":memory:",
		AdminToken:            "test-admin-token-123456",
		EmbedSecret:           "test-embed-secret-123456",
		EncryptionKey:         "test-enc-key-1234567890",
		AllowedFrameAncestors: "'self'",
		Location:              time.UTC,
	}
	gdb, err := db.Open(cfg)
	require.NoError(t, err)

	cipher := crypto.NewCipher(cfg.EncryptionKey)
	agg := service.NewAggregatorService(gdb, time.UTC)
	pubH := NewPublicHandler(agg)
	admH := NewAdminHandler(cfg, gdb, cipher, nil, nil, nil, agg)
	router := NewRouter(cfg, pubH, admH, nil)

	require.NoError(t, gdb.Create(&model.ProbeArtifact{
		RunUID:       "pr_failed_svg_raw",
		ChannelID:    1,
		Suite:        "panda",
		Prompt:       "draw an animated panda",
		RawOutput:    "<svg viewBox=\"0 0 800 500\"><path d=\"M0 0\"",
		FinishReason: "max_output_tokens",
		AuditError:   "XML syntax error: unexpected EOF",
		CreatedAt:    time.Now().UTC(),
	}).Error)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/admin/runs/pr_failed_svg_raw/artwork", nil)
	req.Header.Set("Authorization", "Bearer "+cfg.AdminToken)
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	var resp struct {
		RunUID       string `json:"runUid"`
		SanitizedSVG string `json:"sanitizedSvg"`
		Prompt       string `json:"prompt"`
		RawOutput    string `json:"rawOutput"`
		FinishReason string `json:"finishReason"`
		AuditError   string `json:"auditError"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "pr_failed_svg_raw", resp.RunUID)
	assert.Empty(t, resp.SanitizedSVG)
	assert.Equal(t, "draw an animated panda", resp.Prompt)
	assert.Contains(t, resp.RawOutput, `<svg viewBox="0 0 800 500">`)
	assert.Equal(t, "max_output_tokens", resp.FinishReason)
	assert.Contains(t, resp.AuditError, "unexpected EOF")
}

func TestAdminSVGPromptsCRUDAndSelectionConfig(t *testing.T) {
	cfg := &config.Config{
		DatabaseDriver:        "sqlite",
		DatabaseDSN:           ":memory:",
		AdminToken:            "test-admin-token-123456",
		EmbedSecret:           "test-embed-secret-123456",
		EncryptionKey:         "test-enc-key-1234567890",
		AllowedFrameAncestors: "'self'",
		Location:              time.UTC,
	}
	gdb, err := db.Open(cfg)
	require.NoError(t, err)

	cipher := crypto.NewCipher(cfg.EncryptionKey)
	agg := service.NewAggregatorService(gdb, time.UTC)
	pubH := NewPublicHandler(agg)
	admH := NewAdminHandler(cfg, gdb, cipher, nil, nil, nil, agg)
	router := NewRouter(cfg, pubH, admH, nil)

	type promptRespDTO struct {
		Config struct {
			SelectionMode     string `json:"selectionMode"`
			SelectedPromptIDs []uint `json:"selectedPromptIds"`
			FixedPromptID     uint   `json:"fixedPromptId"`
			SequentialCursor  int    `json:"sequentialCursor"`
		} `json:"config"`
		Items []struct {
			ID      uint   `json:"id"`
			Title   string `json:"title"`
			Content string `json:"content"`
			Enabled bool   `json:"enabled"`
		} `json:"items"`
	}

	doReq := func(method, path, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		var req *http.Request
		if body != "" {
			req = httptest.NewRequest(method, path, bytes.NewBufferString(body))
			req.Header.Set("Content-Type", "application/json")
		} else {
			req = httptest.NewRequest(method, path, nil)
		}
		req.Header.Set("Authorization", "Bearer "+cfg.AdminToken)
		router.ServeHTTP(w, req)
		return w
	}

	// 1. Default 10 prompts are seeded on initial DB open
	w := doReq(http.MethodGet, "/api/admin/svg-prompts", "")
	require.Equal(t, http.StatusOK, w.Code)
	var listResp promptRespDTO
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &listResp))
	assert.Len(t, listResp.Items, 10)
	assert.Equal(t, "random_all", listResp.Config.SelectionMode)
	assert.Equal(t, "用 SVG 画一只正在骑自行车的鹈鹕。", listResp.Items[0].Content)

	// 2. Create custom prompt
	w = doReq(http.MethodPost, "/api/admin/svg-prompts", `{"title":"冲浪柴犬","content":"用 SVG 画一只正在冲浪的柴犬。"}`)
	require.Equal(t, http.StatusOK, w.Code)
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &listResp))
	assert.Len(t, listResp.Items, 11)
	customID := listResp.Items[10].ID
	assert.Equal(t, "冲浪柴犬", listResp.Items[10].Title)

	// 3. Configure random_subset and fixed modes, then delete the prompt and verify references are cleaned
	w = doReq(http.MethodPut, "/api/admin/svg-prompts/config", fmt.Sprintf(`{"selectionMode":"random_subset","selectedPromptIds":[%d,%d],"fixedPromptId":%d}`, listResp.Items[0].ID, customID, customID))
	require.Equal(t, http.StatusOK, w.Code)
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &listResp))
	assert.Equal(t, "random_subset", listResp.Config.SelectionMode)
	assert.Len(t, listResp.Config.SelectedPromptIDs, 2)
	assert.Equal(t, customID, listResp.Config.FixedPromptID)

	// 4. Disable and delete custom prompt
	w = doReq(http.MethodPut, fmt.Sprintf("/api/admin/svg-prompts/%d", customID), `{"enabled":false}`)
	require.Equal(t, http.StatusOK, w.Code)
	w = doReq(http.MethodDelete, fmt.Sprintf("/api/admin/svg-prompts/%d", customID), "")
	require.Equal(t, http.StatusOK, w.Code)
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &listResp))
	assert.Len(t, listResp.Items, 10)
	assert.Equal(t, uint(0), listResp.Config.FixedPromptID, "deleting fixed prompt must clear fixedPromptId")
	assert.Len(t, listResp.Config.SelectedPromptIDs, 1, "deleting subset prompt must prune selectedPromptIds")

	// 5. Deleting all default prompts must NOT resurrect them on re-seeding
	for _, item := range listResp.Items {
		w = doReq(http.MethodDelete, fmt.Sprintf("/api/admin/svg-prompts/%d", item.ID), "")
		require.Equal(t, http.StatusOK, w.Code)
	}
	require.NoError(t, db.SeedDefaultSVGPrompts(gdb))
	w = doReq(http.MethodGet, "/api/admin/svg-prompts", "")
	require.Equal(t, http.StatusOK, w.Code)
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &listResp))
	assert.Empty(t, listResp.Items, "deleted default prompts must stay deleted across restarts")
}

func TestAdminAsyncProbeJobReturnsAcceptedAndPollsError(t *testing.T) {
	cfg := &config.Config{
		DatabaseDriver:        "sqlite",
		DatabaseDSN:           ":memory:",
		AdminToken:            "test-admin-token-123456",
		EmbedSecret:           "test-embed-secret-123456",
		EncryptionKey:         "test-enc-key-1234567890",
		AllowedFrameAncestors: "'self'",
		Location:              time.UTC,
	}
	gdb, err := db.Open(cfg)
	require.NoError(t, err)

	cipher := crypto.NewCipher(cfg.EncryptionKey)
	agg := service.NewAggregatorService(gdb, time.UTC)
	runner := service.NewProbeRunner(gdb, cipher, nil, nil, nil, nil, 2)
	pubH := NewPublicHandler(agg)
	admH := NewAdminHandler(cfg, gdb, cipher, nil, nil, runner, agg)
	router := NewRouter(cfg, pubH, admH, nil)

	src := model.Sub2Source{Name: "s1", BaseURL: "http://sub2", ReadonlyPGDSNEnc: "x", Enabled: false}
	require.NoError(t, gdb.Create(&src).Error)
	pol := model.Sub2GroupPolicy{
		SourceID: src.ID, Sub2GroupID: 10, GroupName: "g1", DisplayAlias: "g1", Platform: "openai",
		TargetModel: "gpt-6.3-astra", APIMode: "responses", ReasoningEffort: "high",
		ScheduleMode: "interval", IntervalMinutes: 60, WindowStart: "09:00", WindowEnd: "23:00",
		FixedTimesJSON: "[]", ExcludeKeywordsJSON: "[]", NewAPIChannelIDsJSON: "[]",
		NewChannelPolicy: "manual", Enabled: true,
	}
	require.NoError(t, gdb.Create(&pol).Error)
	ch := model.ChannelConfig{
		SourceID: src.ID, Sub2GroupID: 10, Sub2AccountID: 101, Name: "ch1",
		AccountType: "apikey", BaseURLDisplay: "https://api.example.com", ProxyLabel: "直连",
		Sub2Status: "active", Sub2Schedulable: true, Weight: 50, ProbeEnabled: true,
		LastStatus: "pending", RedFlagsJSON: "[]",
	}
	require.NoError(t, gdb.Create(&ch).Error)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/admin/channels/%d/probe", ch.ID), bytes.NewBufferString(`{"suite":"panda","force":true,"async":true}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+cfg.AdminToken)
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusAccepted, w.Code)

	var accepted struct {
		JobID  string `json:"jobId"`
		Status string `json:"status"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &accepted))
	require.NotEmpty(t, accepted.JobID)
	assert.Equal(t, "running", accepted.Status)

	// Poll until goroutine finishes (source disabled -> error status with HTTP 400)
	require.Eventually(t, func() bool {
		pw := httptest.NewRecorder()
		preq := httptest.NewRequest(http.MethodGet, "/api/admin/probe-jobs/"+accepted.JobID, nil)
		preq.Header.Set("Authorization", "Bearer "+cfg.AdminToken)
		router.ServeHTTP(pw, preq)
		if pw.Code != http.StatusOK {
			return false
		}
		var jobResp struct {
			Status       string `json:"status"`
			ErrorMessage string `json:"errorMessage"`
		}
		if err := json.Unmarshal(pw.Body.Bytes(), &jobResp); err != nil {
			return false
		}
		return jobResp.Status == "error" && jobResp.ErrorMessage != ""
	}, 2*time.Second, 20*time.Millisecond)
}

func TestAdminHardeningMalformedJSONDedupModelSwitchAndMaskDSN(t *testing.T) {
	router, cfg, _, _, _, _ := setupTestRouter(t, false)

	// 1. /readyz reports ready when own DB is reachable (P1-22).
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `"ready"`)

	// 2. Malformed non-empty JSON to TriggerChannelProbe returns 400 (P0-03).
	w = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/admin/channels/1/probe", bytes.NewBufferString(`{"suite":`))
	req.Header.Set("Authorization", "Bearer "+cfg.AdminToken)
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusBadRequest, w.Code)

	// 3. maskPGDSN parses URL & KV DSNs safely via pgx and fails closed on invalid input (P0-02).
	assert.Equal(t, "postgres://sub2_ro:••••@db.internal:5432/sub2api", maskPGDSN("postgres://sub2_ro:p%40ss%3Fword@db.internal:5432/sub2api?sslmode=disable"))
	maskedKV := maskPGDSN("host=db.internal port=5432 user=sub2_ro password='my secret pass' dbname=sub2api")
	assert.Equal(t, "postgres://sub2_ro:••••@db.internal:5432/sub2api", maskedKV)
	assert.NotContains(t, maskedKV, "my secret pass")
	assert.Equal(t, "postgres://***masked***", maskPGDSN("postgres://sub2_ro:p@ss?word@db.internal:5432/sub2api"))
	assert.Equal(t, "postgres://***masked***", maskPGDSN("postgres://[::1:bad"))
	assert.Equal(t, "postgres://***masked***", maskPGDSN("raw-secret-without-kv"))

	// 4. R1-H06 / R2-M04: createOnly=true strictly enforces backend validation (rejects ID, empty DSN, and duplicate name with 409).
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/admin/sources", bytes.NewBufferString(`{"id":1,"name":"s-new","baseUrl":"http://new","readonlyPgDsn":"postgres://u:p@h:5432/sub2api","createOnly":true}`))
	req.Header.Set("Authorization", "Bearer "+cfg.AdminToken)
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusBadRequest, w.Code)

	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/admin/sources", bytes.NewBufferString(`{"name":"s-new","baseUrl":"http://new","createOnly":true}`))
	req.Header.Set("Authorization", "Bearer "+cfg.AdminToken)
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusBadRequest, w.Code)

	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/admin/sources", bytes.NewBufferString(`{"name":"s1","baseUrl":"http://new","readonlyPgDsn":"postgres://u:p@h:5432/sub2api","createOnly":true}`))
	req.Header.Set("Authorization", "Bearer "+cfg.AdminToken)
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusConflict, w.Code)

	// 5. P0-05: Switching targetModel via PUT /api/admin/groups/1/policy succeeds and clears stale model attribution.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPut, "/api/admin/groups/1/policy", bytes.NewBufferString(`{"targetModel":"gpt-6.4-next"}`))
	req.Header.Set("Authorization", "Bearer "+cfg.AdminToken)
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
}

func TestAdminManualProbeHTTPDedupAndAccountConflict(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{
		DatabaseDriver:        "sqlite",
		DatabaseDSN:           ":memory:",
		AdminToken:            "test-admin-token-123456",
		EmbedSecret:           "test-embed-secret-123456",
		EncryptionKey:         "test-enc-key-1234567890",
		AllowedFrameAncestors: "'self'",
		Location:              time.UTC,
		ManualProbeQueueLimit: 4,
	}
	gdb, err := db.Open(cfg)
	require.NoError(t, err)
	cipher := crypto.NewCipher(cfg.EncryptionKey)
	agg := service.NewAggregatorService(gdb, time.UTC)
	runner := service.NewProbeRunner(gdb, cipher, nil, nil, nil, nil, 1)
	admH := NewAdminHandler(cfg, gdb, cipher, nil, nil, runner, agg)
	router := NewRouter(cfg, NewPublicHandler(agg), admH, nil)

	src := model.Sub2Source{Name: "s-dedup", Enabled: true}
	require.NoError(t, gdb.Create(&src).Error)
	ch := model.ChannelConfig{
		SourceID: src.ID, Sub2GroupID: 10, Sub2AccountID: 777, Name: "ch-dedup",
		AccountType: "apikey", Sub2Status: "active", Sub2Schedulable: true, Weight: 50, ProbeEnabled: true,
		LastStatus: "pending", RedFlagsJSON: "[]",
	}
	require.NoError(t, gdb.Create(&ch).Error)

	// Pre-register an active manual job for channel ch.ID:candy to verify HTTP submission dedup & cross-suite 409 deterministically!
	admH.jobsMu.Lock()
	admH.manualJobs["mj_active_1"] = &manualProbeJob{
		JobID: "mj_active_1", ChannelID: ch.ID, Suite: "candy", Status: "running", StartedAt: time.Now().UTC(),
	}
	admH.activeByChanSuite[fmt.Sprintf("%d:candy", ch.ID)] = "mj_active_1"
	admH.activeByAccount[fmt.Sprintf("%d:%d", src.ID, ch.Sub2AccountID)] = "mj_active_1"
	admH.activeJobCount = 1
	admH.jobsMu.Unlock()

	// Duplicate async candy probe returns 202 with existing jobId & deduplicated=true (TEST-05 / P0-04).
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/admin/channels/%d/probe", ch.ID), bytes.NewBufferString(`{"suite":"candy","force":true,"async":true}`))
	req.Header.Set("Authorization", "Bearer "+cfg.AdminToken)
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusAccepted, w.Code)
	var dupResp struct {
		JobID        string `json:"jobId"`
		Deduplicated bool   `json:"deduplicated"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &dupResp))
	assert.Equal(t, "mj_active_1", dupResp.JobID)
	assert.True(t, dupResp.Deduplicated)

	// Different suite (panda) on the same real account while candy is active returns 409 Conflict!
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/admin/channels/%d/probe", ch.ID), bytes.NewBufferString(`{"suite":"panda","force":true,"async":true}`))
	req.Header.Set("Authorization", "Bearer "+cfg.AdminToken)
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusConflict, w.Code)

	// Synchronous probe on the same real account while active ALSO returns 409 Conflict (R1-M01)!
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/admin/channels/%d/probe", ch.ID), bytes.NewBufferString(`{"suite":"candy","force":true,"async":false}`))
	req.Header.Set("Authorization", "Bearer "+cfg.AdminToken)
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusConflict, w.Code)

	// R2-M05: StopBackgroundAdmission blocks new async submissions with 503 without calling bgWG.Add(1).
	var bgWG sync.WaitGroup
	admH.SetLifecycle(context.Background(), &bgWG)
	admH.jobsMu.Lock()
	admH.releaseActiveManualJobLocked("mj_active_1", fmt.Sprintf("%d:candy", ch.ID), fmt.Sprintf("%d:%d", src.ID, ch.Sub2AccountID))
	admH.jobsMu.Unlock()
	admH.StopBackgroundAdmission()
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/admin/channels/%d/probe", ch.ID), bytes.NewBufferString(`{"suite":"candy","force":true,"async":true}`))
	req.Header.Set("Authorization", "Bearer "+cfg.AdminToken)
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
	bgWG.Wait() // Must return immediately because bgWG.Add(1) was never called after StopBackgroundAdmission.
}

func TestPublicArtworkEndpointAndManualProbeSVGPromptValidation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{
		DatabaseDriver:        "sqlite",
		DatabaseDSN:           ":memory:",
		AdminToken:            "test-admin-token-123456",
		EmbedSecret:           "test-embed-secret-123456",
		EncryptionKey:         "test-encryption-key-32-bytes!!!!",
		RequireEmbedToken:     false,
		AllowedFrameAncestors: "'self'",
		Location:              time.UTC,
	}
	gdb, err := db.Open(cfg)
	require.NoError(t, err)
	cipher := crypto.NewCipher(cfg.EncryptionKey)
	reader := sub2.NewPGReader()
	t.Cleanup(reader.Close)
	syncSvc := service.NewSyncService(gdb, cipher, reader)
	agg := service.NewAggregatorService(gdb, cfg.Location)
	runner := service.NewProbeRunner(gdb, cipher, reader, probe.NewOpenAIClient(5*time.Second), nil, nil, 2)
	runner.SetAggregator(agg)
	pubH := NewPublicHandler(agg)
	admH := NewAdminHandler(cfg, gdb, cipher, reader, syncSvc, runner, agg)
	router := NewRouter(cfg, pubH, admH, nil)

	src := model.Sub2Source{Name: "s-pub", Enabled: true}
	require.NoError(t, gdb.Create(&src).Error)
	policy := model.Sub2GroupPolicy{
		SourceID: src.ID, Sub2GroupID: 20, GroupName: "group-20", DisplayAlias: "Group 20", Platform: "openai",
		Sub2Status: "active", TargetModel: "gpt-6.3-astra", APIMode: "responses", ReasoningEffort: "high",
		MinReasoningTokens: 80, ScheduleMode: "interval", IntervalMinutes: 60, WindowStart: "09:00", WindowEnd: "23:00",
		FixedTimesJSON: "[]", ExcludeKeywordsJSON: "[]", NewAPIChannelIDsJSON: "[]",
		EnablePandaProbe: true, PandaIntervalMinutes: 60, OnlyAPIKey: true, OnlySchedulable: true, Enabled: true,
	}
	require.NoError(t, gdb.Create(&policy).Error)
	now := time.Now().UTC()
	ch := model.ChannelConfig{
		SourceID: src.ID, Sub2GroupID: 20, Sub2AccountID: 2001, Name: "ch-20", AccountType: "apikey",
		Sub2Status: "active", Sub2Schedulable: true, Weight: 10, ProbeEnabled: true, LastStatus: "healthy",
		LastScore: 96, LastProbedModel: "gpt-6.3-astra", LastProbedAt: &now, RedFlagsJSON: "[]",
	}
	require.NoError(t, gdb.Create(&ch).Error)
	line := model.VirtualLine{
		Slug: "line-art", Name: "Line Art", Badge: "Pro", VisibleToPublic: true,
		HealthyWeightThreshold: 0.7, HealthyScoreThreshold: 85,
	}
	require.NoError(t, gdb.Create(&line).Error)
	require.NoError(t, gdb.Create(&model.VirtualLineBinding{
		VirtualLineID: line.ID, PolicyID: policy.ID, Sub2GroupID: 20, Weight: 10, IncludeInPublic: true,
	}).Error)

	// 1. svgPromptId rejected for non-panda suite
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/admin/channels/%d/probe", ch.ID), bytes.NewBufferString(`{"suite":"candy","svgPromptId":1}`))
	req.Header.Set("Authorization", "Bearer "+cfg.AdminToken)
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusBadRequest, w.Code)

	// 2. Non-existent svgPromptId rejected with 400
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/admin/channels/%d/probe", ch.ID), bytes.NewBufferString(`{"suite":"panda","svgPromptId":99999}`))
	req.Header.Set("Authorization", "Bearer "+cfg.AdminToken)
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusBadRequest, w.Code)

	// 3. Disabled svgPromptId rejected with 400
	disabledPrompt := model.SVGPrompt{Title: "Disabled", Content: "draw cat", Enabled: false, SortOrder: 999}
	require.NoError(t, gdb.Create(&disabledPrompt).Error)
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/admin/channels/%d/probe", ch.ID), bytes.NewBufferString(fmt.Sprintf(`{"suite":"panda","svgPromptId":%d}`, disabledPrompt.ID)))
	req.Header.Set("Authorization", "Bearer "+cfg.AdminToken)
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusBadRequest, w.Code)

	// 4. Public artwork endpoint serves artwork for visible public line and 404s unknown UIDs
	require.NoError(t, gdb.Create(&model.PandaArtwork{
		RunUID: "pub-art-1", Sub2GroupID: ch.Sub2GroupID, ChannelID: ch.ID, Model: "gpt-6.3-astra",
		SceneTitle: "单车小猫", SceneSubtitle: "副标题", RequiredProps: "单车小猫",
		Passed: true, Score: 96, SVGElementsCount: 42, ReasoningTokens: 320, OutputTokens: 600,
		SanitizedSVG: `<svg viewBox="0 0 800 500"><circle cx="50" cy="50" r="20"/></svg>`,
		ChecksJSON:   "[]", CreatedAt: now,
	}).Error)

	w = httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/public/lines/%s/artworks/pub-art-1", line.Slug), nil))
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "单车小猫")
	assert.Contains(t, w.Body.String(), "circle")

	w = httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/public/lines/%s/artworks/missing-uid", line.Slug), nil))
	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestAdminDeleteAndBatchDeleteProbeRunsRecomputesState(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{
		DatabaseDriver:        "sqlite",
		DatabaseDSN:           ":memory:",
		AdminToken:            "test-admin-token-123456",
		EmbedSecret:           "test-embed-secret-123456",
		EncryptionKey:         "test-encryption-key-32-bytes!!!!",
		RequireEmbedToken:     false,
		AllowedFrameAncestors: "'self'",
		Location:              time.UTC,
	}
	gdb, err := db.Open(cfg)
	require.NoError(t, err)
	cipher := crypto.NewCipher(cfg.EncryptionKey)
	reader := sub2.NewPGReader()
	t.Cleanup(reader.Close)
	syncSvc := service.NewSyncService(gdb, cipher, reader)
	agg := service.NewAggregatorService(gdb, cfg.Location)
	runner := service.NewProbeRunner(gdb, cipher, reader, probe.NewOpenAIClient(5*time.Second), nil, nil, 2)
	runner.SetAggregator(agg)
	pubH := NewPublicHandler(agg)
	admH := NewAdminHandler(cfg, gdb, cipher, reader, syncSvc, runner, agg)
	router := NewRouter(cfg, pubH, admH, nil)

	src := model.Sub2Source{Name: "s-del", Enabled: true}
	require.NoError(t, gdb.Create(&src).Error)
	policy := model.Sub2GroupPolicy{
		SourceID: src.ID, Sub2GroupID: 30, GroupName: "group-30", DisplayAlias: "Group 30", Platform: "openai",
		Sub2Status: "active", TargetModel: "gpt-6.3-astra", APIMode: "responses", ReasoningEffort: "high",
		MinReasoningTokens: 80, ScheduleMode: "interval", IntervalMinutes: 60, WindowStart: "09:00", WindowEnd: "23:00",
		FixedTimesJSON: "[]", ExcludeKeywordsJSON: "[]", NewAPIChannelIDsJSON: "[]",
		EnablePandaProbe: true, PandaIntervalMinutes: 60, OnlyAPIKey: true, OnlySchedulable: true, Enabled: true,
	}
	require.NoError(t, gdb.Create(&policy).Error)
	now := time.Now().UTC()
	ch := model.ChannelConfig{
		SourceID: src.ID, Sub2GroupID: 30, Sub2AccountID: 3001, Name: "ch-30", AccountType: "apikey",
		Sub2Status: "active", Sub2Schedulable: true, Weight: 10, ProbeEnabled: true, LastStatus: "offline",
		LastScore: 0, LastProbedModel: "gpt-6.3-astra", LastProbedAt: &now, RedFlagsJSON: "[]",
	}
	require.NoError(t, gdb.Create(&ch).Error)

	// Seed 1 good panda run + 2 red infra_error panda runs + 1 candy run.
	require.NoError(t, gdb.Create(&model.ProbeRun{
		RunUID: "del-pass-1", SourceID: src.ID, Sub2GroupID: 30, ChannelID: ch.ID, Sub2AccountID: 3001,
		Suite: "panda", RequestedModel: "gpt-6.3-astra", Verdict: "pass", TotalScore: 95, MetaScore: 100, PandaScore: 95,
		ReasoningTokens: 300, RedFlagsJSON: "[]", SnapshotJSON: "{}", CreatedAt: now.Add(-3 * time.Hour),
	}).Error)
	require.NoError(t, gdb.Create(&model.PandaArtwork{
		RunUID: "del-pass-1", Sub2GroupID: 30, ChannelID: ch.ID, Model: "gpt-6.3-astra",
		SceneTitle: "good", SceneSubtitle: "good", RequiredProps: "good", Passed: true, Score: 95,
		SanitizedSVG: "<svg viewBox='0 0 800 500'/>", ChecksJSON: "[]", CreatedAt: now.Add(-3 * time.Hour),
	}).Error)
	for i := 1; i <= 2; i++ {
		uid := fmt.Sprintf("del-err-%d", i)
		require.NoError(t, gdb.Create(&model.ProbeRun{
			RunUID: uid, SourceID: src.ID, Sub2GroupID: 30, ChannelID: ch.ID, Sub2AccountID: 3001,
			Suite: "panda", RequestedModel: "gpt-6.3-astra", Verdict: "infra_error", TotalScore: 0,
			RedFlagsJSON: "[]", SnapshotJSON: "{}", CreatedAt: now.Add(-time.Duration(i) * time.Hour),
		}).Error)
		require.NoError(t, gdb.Create(&model.ProbeArtifact{
			RunUID: uid, ChannelID: ch.ID, Suite: "panda", Prompt: "p", RawOutput: "", AuditError: "timeout", CreatedAt: now,
		}).Error)
	}
	require.NoError(t, gdb.Create(&model.ProbeRun{
		RunUID: "del-candy-1", SourceID: src.ID, Sub2GroupID: 30, ChannelID: ch.ID, Sub2AccountID: 3001,
		Suite: "candy", RequestedModel: "gpt-6.3-astra", Verdict: "infra_error", TotalScore: 0,
		RedFlagsJSON: "[]", SnapshotJSON: "{}", CreatedAt: now.Add(-10 * time.Minute),
	}).Error)

	// 1. Empty batch delete rejected with 400
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/admin/runs/batch-delete", bytes.NewBufferString(`{}`))
	req.Header.Set("Authorization", "Bearer "+cfg.AdminToken)
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusBadRequest, w.Code)

	// 2. Batch delete only panda infra_error runs
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/admin/runs/batch-delete", bytes.NewBufferString(`{"suite":"panda","verdict":"infra_error"}`))
	req.Header.Set("Authorization", "Bearer "+cfg.AdminToken)
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `"deleted":2`)

	var artCnt int64
	require.NoError(t, gdb.Model(&model.ProbeArtifact{}).Count(&artCnt).Error)
	assert.Equal(t, int64(0), artCnt, "associated probe_artifacts must be deleted")

	// 3. Single delete remaining candy infra_error -> channel rolling state recomputes to healthy (95)
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodDelete, "/api/admin/runs/del-candy-1", nil)
	req.Header.Set("Authorization", "Bearer "+cfg.AdminToken)
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	var updatedCh model.ChannelConfig
	require.NoError(t, gdb.First(&updatedCh, ch.ID).Error)
	assert.Equal(t, "healthy", updatedCh.LastStatus)
	assert.Equal(t, 95.0, updatedCh.LastScore)

	// 4. Deleting the last remaining run resets channel cleanly to pending
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodDelete, "/api/admin/runs/del-pass-1", nil)
	req.Header.Set("Authorization", "Bearer "+cfg.AdminToken)
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	var resetCh model.ChannelConfig
	require.NoError(t, gdb.First(&resetCh, ch.ID).Error)
	assert.Equal(t, "pending", resetCh.LastStatus)
	assert.Equal(t, 0.0, resetCh.LastScore)
	assert.Nil(t, resetCh.LastProbedAt)

	var artworkCnt int64
	require.NoError(t, gdb.Model(&model.PandaArtwork{}).Count(&artworkCnt).Error)
	assert.Equal(t, int64(0), artworkCnt, "associated panda_artworks must be deleted")
}

func TestAdminSVGReviewListDecideAndConfig(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{
		DatabaseDriver:        "sqlite",
		DatabaseDSN:           ":memory:",
		AdminToken:            "test-admin-token-123456",
		EmbedSecret:           "test-embed-secret-123456",
		EncryptionKey:         "test-encryption-key-32-bytes!!!!",
		RequireEmbedToken:     false,
		AllowedFrameAncestors: "'self'",
		Location:              time.UTC,
	}
	gdb, err := db.Open(cfg)
	require.NoError(t, err)
	cipher := crypto.NewCipher(cfg.EncryptionKey)
	reader := sub2.NewPGReader()
	t.Cleanup(reader.Close)
	syncSvc := service.NewSyncService(gdb, cipher, reader)
	agg := service.NewAggregatorService(gdb, cfg.Location)
	runner := service.NewProbeRunner(gdb, cipher, reader, probe.NewOpenAIClient(5*time.Second), nil, nil, 2)
	runner.SetAggregator(agg)
	pubH := NewPublicHandler(agg)
	admH := NewAdminHandler(cfg, gdb, cipher, reader, syncSvc, runner, agg)
	router := NewRouter(cfg, pubH, admH, nil)

	src := model.Sub2Source{Name: "s-rev", Enabled: true}
	require.NoError(t, gdb.Create(&src).Error)
	policy := model.Sub2GroupPolicy{
		SourceID: src.ID, Sub2GroupID: 40, GroupName: "group-40", DisplayAlias: "Group 40", Platform: "openai",
		Sub2Status: "active", TargetModel: "gpt-6.3-astra", APIMode: "responses", ReasoningEffort: "high",
		MinReasoningTokens: 80, ScheduleMode: "interval", IntervalMinutes: 60, WindowStart: "09:00", WindowEnd: "23:00",
		FixedTimesJSON: "[]", ExcludeKeywordsJSON: "[]", NewAPIChannelIDsJSON: "[]",
		EnablePandaProbe: true, PandaIntervalMinutes: 60, OnlyAPIKey: true, OnlySchedulable: true, Enabled: true,
	}
	require.NoError(t, gdb.Create(&policy).Error)
	now := time.Now().UTC()
	ch1 := model.ChannelConfig{
		SourceID: src.ID, Sub2GroupID: 40, Sub2AccountID: 4001, Name: "ch-1", AccountType: "apikey",
		Sub2Status: "active", Sub2Schedulable: true, Weight: 10, ProbeEnabled: true, LastStatus: "healthy",
		LastScore: 95, LastProbedModel: "gpt-6.3-astra", LastProbedAt: &now, RedFlagsJSON: "[]",
	}
	ch2 := model.ChannelConfig{
		SourceID: src.ID, Sub2GroupID: 40, Sub2AccountID: 4002, Name: "ch-2", AccountType: "apikey",
		Sub2Status: "active", Sub2Schedulable: true, Weight: 10, ProbeEnabled: true, LastStatus: "healthy",
		LastScore: 96, LastProbedModel: "gpt-6.3-astra", LastProbedAt: &now, RedFlagsJSON: "[]",
	}
	require.NoError(t, gdb.Create(&ch1).Error)
	require.NoError(t, gdb.Create(&ch2).Error)
	line := model.VirtualLine{
		Slug: "rev-api-line", Name: "Rev API Line", Badge: "Pro", VisibleToPublic: true,
		HealthyWeightThreshold: 0.7, HealthyScoreThreshold: 85,
	}
	require.NoError(t, gdb.Create(&line).Error)
	require.NoError(t, gdb.Create(&model.VirtualLineBinding{
		VirtualLineID: line.ID, PolicyID: policy.ID, Sub2GroupID: 40, Weight: 10, IncludeInPublic: true,
	}).Error)

	// Seed a correlated review pair: Attempt 1 (low tokens) + Attempt 2 (retry on ch2) + 1 failed run without artwork.
	require.NoError(t, gdb.Create(&model.ProbeRun{
		RunUID: "rev-a1", SourceID: src.ID, Sub2GroupID: 40, ChannelID: ch1.ID, Sub2AccountID: 4001,
		ChannelName: "ch-1", GroupName: "group-40", Suite: "panda", TriggerType: "scheduled",
		RequestedModel: "gpt-6.3-astra", Verdict: "pass", TotalScore: 90, OutputTokens: 1200, ReasoningTokens: 400,
		PromptID: 1, PromptTitle: "Prompt A", ReviewGroupID: "rev_pair_1", AttemptNo: 1,
		ReviewStatus: "pending_review", ReviewReason: "输出 1200 tokens <= 2000", RedFlagsJSON: "[]", SnapshotJSON: "{}",
		CreatedAt: now.Add(-2 * time.Minute),
	}).Error)
	require.NoError(t, gdb.Create(&model.PandaArtwork{
		RunUID: "rev-a1", Sub2GroupID: 40, ChannelID: ch1.ID, Model: "gpt-6.3-astra",
		SceneTitle: "Prompt A", SceneSubtitle: "sub", RequiredProps: "sub", Passed: true, Score: 90,
		OutputTokens: 1200, ReasoningTokens: 400, SVGElementsCount: 45,
		SanitizedSVG: `<svg viewBox="0 0 800 500"><rect width="10" height="10"/></svg>`,
		ChecksJSON: "[]", PromptID: 1, PromptTitle: "Prompt A", ReviewGroupID: "rev_pair_1", AttemptNo: 1,
		ReviewStatus: "pending_review", CreatedAt: now.Add(-2 * time.Minute),
	}).Error)
	require.NoError(t, gdb.Create(&model.ProbeRun{
		RunUID: "rev-a2", SourceID: src.ID, Sub2GroupID: 40, ChannelID: ch2.ID, Sub2AccountID: 4002,
		ChannelName: "ch-2", GroupName: "group-40", Suite: "panda", TriggerType: "review_retry",
		RequestedModel: "gpt-6.3-astra", Verdict: "pass", TotalScore: 96, OutputTokens: 3400, ReasoningTokens: 520,
		PromptID: 2, PromptTitle: "Prompt B", ReviewGroupID: "rev_pair_1", AttemptNo: 2, ParentRunUID: "rev-a1",
		ReviewStatus: "pending_review", ReviewReason: "复测等待人工审核", RedFlagsJSON: "[]", SnapshotJSON: "{}",
		CreatedAt: now.Add(-1 * time.Minute),
	}).Error)
	require.NoError(t, gdb.Create(&model.PandaArtwork{
		RunUID: "rev-a2", Sub2GroupID: 40, ChannelID: ch2.ID, Model: "gpt-6.3-astra",
		SceneTitle: "Prompt B", SceneSubtitle: "sub", RequiredProps: "sub", Passed: true, Score: 96,
		OutputTokens: 3400, ReasoningTokens: 520, SVGElementsCount: 150,
		SanitizedSVG: `<svg viewBox="0 0 800 500"><circle cx="50" cy="50" r="30"/></svg>`,
		ChecksJSON: "[]", PromptID: 2, PromptTitle: "Prompt B", ReviewGroupID: "rev_pair_1", AttemptNo: 2, ParentRunUID: "rev-a1",
		ReviewStatus: "pending_review", CreatedAt: now.Add(-1 * time.Minute),
	}).Error)
	require.NoError(t, gdb.Create(&model.ProbeRun{
		RunUID: "rev-empty", SourceID: src.ID, Sub2GroupID: 40, ChannelID: ch1.ID, Sub2AccountID: 4001,
		ChannelName: "ch-1", GroupName: "group-40", Suite: "panda", TriggerType: "manual",
		RequestedModel: "gpt-6.3-astra", Verdict: "infra_error", TotalScore: 0, OutputTokens: 0,
		ReviewGroupID: "rev_empty_grp", AttemptNo: 1, ReviewStatus: "pending_review",
		RedFlagsJSON: "[]", SnapshotJSON: "{}", CreatedAt: now,
	}).Error)

	// 1. List pending reviews -> 2 groups, rev_pair_1 has 2 attempts ordered [1, 2]
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/admin/svg-reviews?status=pending_review", nil)
	req.Header.Set("Authorization", "Bearer "+cfg.AdminToken)
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	var listResp struct {
		Counts struct {
			Pending int `json:"pending"`
		} `json:"counts"`
		Groups []struct {
			ReviewGroupID string `json:"reviewGroupId"`
			Attempts      []struct {
				RunUID    string `json:"runUid"`
				AttemptNo int    `json:"attemptNo"`
			} `json:"attempts"`
		} `json:"groups"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &listResp))
	assert.Equal(t, 2, listResp.Counts.Pending)
	require.Len(t, listResp.Groups, 2)
	var pairGroupIdx int
	for i, g := range listResp.Groups {
		if g.ReviewGroupID == "rev_pair_1" {
			pairGroupIdx = i
		}
	}
	require.Len(t, listResp.Groups[pairGroupIdx].Attempts, 2)
	assert.Equal(t, "rev-a1", listResp.Groups[pairGroupIdx].Attempts[0].RunUID)
	assert.Equal(t, "rev-a2", listResp.Groups[pairGroupIdx].Attempts[1].RunUID)

	// 2. Approving a run with no valid SVG artwork fails with 400
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/admin/svg-reviews/rev-empty/decision", bytes.NewBufferString(`{"decision":"approve"}`))
	req.Header.Set("Authorization", "Bearer "+cfg.AdminToken)
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusBadRequest, w.Code)

	// 3. Approving rev-a2 with rejectSiblings=true releases rev-a2 to public & rejects rev-a1
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/admin/svg-reviews/rev-a2/decision", bytes.NewBufferString(`{"decision":"approve","rejectSiblings":true}`))
	req.Header.Set("Authorization", "Bearer "+cfg.AdminToken)
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	var r1After, r2After model.ProbeRun
	require.NoError(t, gdb.Where("run_uid = ?", "rev-a1").First(&r1After).Error)
	require.NoError(t, gdb.Where("run_uid = ?", "rev-a2").First(&r2After).Error)
	assert.Equal(t, "rejected", r1After.ReviewStatus)
	assert.Equal(t, "approved", r2After.ReviewStatus)

	// Public artwork endpoint serves rev-a2 now and still 404s rev-a1
	w = httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/public/lines/rev-api-line/artworks/rev-a2", nil))
	assert.Equal(t, http.StatusOK, w.Code)
	w = httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/public/lines/rev-api-line/artworks/rev-a1", nil))
	assert.Equal(t, http.StatusNotFound, w.Code)

	// 4. Reject entire rev_empty_grp
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/admin/svg-reviews/groups/rev_empty_grp/reject-all", nil)
	req.Header.Set("Authorization", "Bearer "+cfg.AdminToken)
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	// 5. Update review config via PUT /api/admin/svg-prompts/config (valid + invalid threshold)
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPut, "/api/admin/svg-prompts/config", bytes.NewBufferString(`{"autoApproveMinTokens":50}`))
	req.Header.Set("Authorization", "Bearer "+cfg.AdminToken)
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusBadRequest, w.Code)

	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPut, "/api/admin/svg-prompts/config", bytes.NewBufferString(`{"reviewEnabled":true,"autoApproveMinTokens":2500,"retryOnLowTokens":true,"retryRequireManualReview":true}`))
	req.Header.Set("Authorization", "Bearer "+cfg.AdminToken)
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `"autoApproveMinTokens":2500`)

	// 6. H3: Stale expectedStatus returns 409 Conflict; approving rev-a1 with rejectSiblings=true
	//    mutually excludes already-approved rev-a2 so at most 1 version in the group is public!
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/admin/svg-reviews/rev-a1/decision", bytes.NewBufferString(`{"decision":"approve","expectedStatus":"pending_review","rejectSiblings":true}`))
	req.Header.Set("Authorization", "Bearer "+cfg.AdminToken)
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusConflict, w.Code, "stale expectedStatus must return 409 Conflict")

	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/admin/svg-reviews/rev-a1/decision", bytes.NewBufferString(`{"decision":"approve","expectedStatus":"rejected","rejectSiblings":true}`))
	req.Header.Set("Authorization", "Bearer "+cfg.AdminToken)
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	var r1Mutex, r2Mutex model.ProbeRun
	require.NoError(t, gdb.Where("run_uid = ?", "rev-a1").First(&r1Mutex).Error)
	require.NoError(t, gdb.Where("run_uid = ?", "rev-a2").First(&r2Mutex).Error)
	assert.Equal(t, "approved", r1Mutex.ReviewStatus)
	assert.Equal(t, "rejected", r2Mutex.ReviewStatus, "mutual exclusion must reject previously approved sibling")

	// H1 / R2-H2: Atomic rolling state recomputation inside the review transaction immediately resets ch2
	// to pending (score=0) AND revoking rev-a1 immediately resets ch1 & clears stale public scores!
	var ch2After model.ChannelConfig
	require.NoError(t, gdb.First(&ch2After, ch2.ID).Error)
	assert.Equal(t, "pending", ch2After.LastStatus)
	assert.Equal(t, 0.0, ch2After.LastScore)

	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/admin/svg-reviews/rev-a1/decision", bytes.NewBufferString(`{"decision":"reject","expectedStatus":"approved"}`))
	req.Header.Set("Authorization", "Bearer "+cfg.AdminToken)
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	var ch1AfterRevoke model.ChannelConfig
	require.NoError(t, gdb.First(&ch1AfterRevoke, ch1.ID).Error)
	assert.Equal(t, "pending", ch1AfterRevoke.LastStatus)
	assert.Equal(t, 0.0, ch1AfterRevoke.LastScore)

	// R4-L1: Decode /api/public/lines explicitly and assert overallScore, healthyWeightRatio, and models are all cleared.
	w = httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/public/lines", nil))
	require.Equal(t, http.StatusOK, w.Code)
	var pubLinesResp struct {
		Lines []struct {
			Slug               string  `json:"slug"`
			OverallScore       float64 `json:"overallScore"`
			HealthyWeightRatio float64 `json:"healthyWeightRatio"`
			Models             []any   `json:"models"`
		} `json:"lines"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &pubLinesResp))
	foundRevLine := false
	for _, l := range pubLinesResp.Lines {
		if l.Slug == "rev-api-line" {
			foundRevLine = true
			assert.Equal(t, 0.0, l.OverallScore, "revoked sole SVG must clear overallScore")
			assert.Equal(t, 0.0, l.HealthyWeightRatio, "revoked sole SVG must clear healthyWeightRatio")
			assert.Empty(t, l.Models, "revoked sole SVG must clear public line models")
		}
	}
	assert.True(t, foundRevLine, "expected rev-api-line in public lines response")

	// 7. H4 + M6: Old pending run with SnapshotJSON checks (no artwork) remains visible even after 20 newer auto_approved groups
	require.NoError(t, gdb.Create(&model.ProbeRun{
		RunUID: "old-pending-diag", SourceID: src.ID, Sub2GroupID: 40, ChannelID: ch1.ID, Sub2AccountID: 4001,
		ChannelName: "ch-1", GroupName: "group-40", Suite: "panda", TriggerType: "manual",
		RequestedModel: "gpt-6.3-astra", Verdict: "degraded", TotalScore: 20, OutputTokens: 300,
		ReviewGroupID: "rev_old_diag", AttemptNo: 1, ReviewStatus: "pending_review",
		RedFlagsJSON: `["panda_svg_too_simple"]`,
		SnapshotJSON: `{"panda":{"checks":[{"label":"矢量复杂度与防敷衍基线","passed":false,"detail":"图元数量不足"}]}}`,
		CreatedAt:    now.Add(-48 * time.Hour),
	}).Error)
	for i := 0; i < 20; i++ {
		uid := fmt.Sprintf("auto-newer-%d", i)
		require.NoError(t, gdb.Create(&model.ProbeRun{
			RunUID: uid, SourceID: src.ID, Sub2GroupID: 40, ChannelID: ch1.ID, Sub2AccountID: 4001,
			ChannelName: "ch-1", GroupName: "group-40", Suite: "panda", TriggerType: "scheduled",
			RequestedModel: "gpt-6.3-astra", Verdict: "pass", TotalScore: 95, OutputTokens: 3200,
			ReviewStatus: "auto_approved", RedFlagsJSON: "[]", SnapshotJSON: "{}",
			CreatedAt: now.Add(time.Duration(i+1) * time.Minute),
		}).Error)
	}

	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/admin/svg-reviews?status=pending_review&limit=10&offset=0", nil)
	req.Header.Set("Authorization", "Bearer "+cfg.AdminToken)
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "old-pending-diag")
	assert.Contains(t, w.Body.String(), "矢量复杂度与防敷衍基线", "M6: failed run without artwork must still expose SnapshotJSON checks")

	// H4: Pagination metadata on approved tab
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/admin/svg-reviews?status=approved&limit=10&offset=0", nil)
	req.Header.Set("Authorization", "Bearer "+cfg.AdminToken)
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `"hasMore":true`)
	assert.Contains(t, w.Body.String(), `"nextOffset":10`)
}
