package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"sub2-hub/internal/config"
	"sub2-hub/internal/crypto"
	"sub2-hub/internal/db"
	"sub2-hub/internal/model"
	"sub2-hub/internal/probe"
	"sub2-hub/internal/sub2"
)

type fakeSub2Reader struct {
	groups   []sub2.GroupMeta
	accounts []sub2.AccountMeta
	creds    map[int64]*sub2.LiveCredential
}

func (f *fakeSub2Reader) ListOpenAIGroupsAndAccounts(_ context.Context, _ string) ([]sub2.GroupMeta, []sub2.AccountMeta, error) {
	return f.groups, f.accounts, nil
}

func (f *fakeSub2Reader) FetchLiveCredential(_ context.Context, _ string, _, accountID int64) (*sub2.LiveCredential, error) {
	return f.creds[accountID], nil
}

func (f *fakeSub2Reader) Ping(_ context.Context, _ string) error { return nil }
func (f *fakeSub2Reader) EvictDSN(_ string)                      {}
func (f *fakeSub2Reader) Close()                                 {}

type fakeSVGRenderer struct{}

func (fakeSVGRenderer) RenderPNG(_ context.Context, _ string) ([]byte, error) {
	return []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}, nil
}

type fakeVisionJudge struct {
	verdict *probe.VisionJudgeVerdict
	err     error
}

func (f *fakeVisionJudge) Evaluate(_ context.Context, _ probe.VisionJudgeSettings, _ probe.PandaPromptSpec, _ []byte) (*probe.VisionJudgeVerdict, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.verdict, nil
}

func buildValidMockSVG() string {
	var sb strings.Builder
	sb.WriteString(`<svg viewBox="0 0 800 500" xmlns="http://www.w3.org/2000/svg">`)
	sb.WriteString(`<rect width="800" height="500" fill="#edf3ec"/>`)
	for i := 0; i < 24; i++ {
		sb.WriteString(`<path d="M 100 120 Q 200 60 320 140 T 520 180 Z" fill="#1f2937" stroke="#111827" stroke-width="2"/>`)
	}
	sb.WriteString(`<circle cx="240" cy="360" r="48" fill="none" stroke="#2c3d3f" stroke-width="6"/>`)
	sb.WriteString(`<circle cx="420" cy="360" r="48" fill="none" stroke="#2c3d3f" stroke-width="6"/>`)
	sb.WriteString(`</svg>`)
	return sb.String()
}

func TestSyncProbeEligibilityAndPublicDesensitization(t *testing.T) {
	gdb, err := db.Open(&config.Config{
		DatabaseDriver: "sqlite",
		DatabaseDSN:    ":memory:",
	})
	require.NoError(t, err)

	cipher := crypto.NewCipher("unit-test-key-32-bytes-minimum!!")
	encDSN, err := cipher.Encrypt("postgres://sub2_ro:secret@sub2api-postgres:5432/sub2api")
	require.NoError(t, err)

	var upstreamHits atomic.Int32
	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		assert.Equal(t, "Bearer sk-live-upstream-only-in-memory", r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model":       "gpt-5.4-2026-11-12",
			"status":      "completed",
			"output_text": buildValidMockSVG(),
			"usage": map[string]any{
				"input_tokens":  320,
				"output_tokens": 1850,
				"output_tokens_details": map[string]any{
					"reasoning_tokens": 460,
				},
			},
		})
	}))
	defer upstreamSrv.Close()

	src := model.Sub2Source{
		Name:             "prod-sub2api",
		BaseURL:          "http://sub2-bridge:8080",
		ReadonlyPGDSNEnc: encDSN,
		Enabled:          true,
	}
	require.NoError(t, gdb.Create(&src).Error)

	encJudgeKey, err := cipher.Encrypt("sk-judge-official")
	require.NoError(t, err)
	require.NoError(t, gdb.Create(&model.VisionJudgeConfig{
		Enabled:    true,
		BaseURL:    "https://api.openai.com",
		APIKeyEnc:  encJudgeKey,
		Model:      "gpt-4.1-mini",
		MinScore:   70,
		TimeoutSec: 30,
	}).Error)

	futureCooldown := time.Now().UTC().Add(10 * time.Minute)
	fakeReader := &fakeSub2Reader{
		groups: []sub2.GroupMeta{
			{ID: 12, Name: "openai-enterprise-pool", Platform: "openai", Status: "active"},
		},
		accounts: []sub2.AccountMeta{
			{
				AccountID:      201,
				GroupID:        12,
				Name:           "官方美东直连 A",
				Platform:       "openai",
				AccountType:    "apikey",
				Status:         "active",
				Schedulable:    true,
				BaseURLDisplay: upstreamSrv.URL,
				ProxyLabel:     "直连",
			},
			{
				AccountID:      202,
				GroupID:        12,
				Name:           "限流冷却中渠道 B",
				Platform:       "openai",
				AccountType:    "apikey",
				Status:         "active",
				Schedulable:    true,
				BaseURLDisplay: upstreamSrv.URL,
				ProxyLabel:     "直连",
			},
		},
		creds: map[int64]*sub2.LiveCredential{
			201: {
				AccountID:    201,
				AccountName:  "官方美东直连 A",
				AccountType:  "apikey",
				Platform:     "openai",
				Status:       "active",
				Schedulable:  true,
				BaseURL:      upstreamSrv.URL,
				APIKey:       "sk-live-upstream-only-in-memory",
				ModelMapping: map[string]string{"gpt-6.3-astra": "gpt-5.4"},
			},
			202: {
				AccountID:        202,
				AccountName:      "限流冷却中渠道 B",
				AccountType:      "apikey",
				Platform:         "openai",
				Status:           "active",
				Schedulable:      true,
				RateLimitResetAt: &futureCooldown,
				BaseURL:          upstreamSrv.URL,
				APIKey:           "sk-live-upstream-only-in-memory",
			},
		},
	}

	syncSvc := NewSyncService(gdb, cipher, fakeReader)
	syncRes, err := syncSvc.SyncSource(context.Background(), src.ID)
	require.NoError(t, err)
	assert.Equal(t, 1, syncRes.GroupsSynced)
	assert.Equal(t, 2, syncRes.AccountsSynced)

	var ch201, ch202 model.ChannelConfig
	require.NoError(t, gdb.Where("sub2_account_id = ?", 201).First(&ch201).Error)
	require.NoError(t, gdb.Where("sub2_account_id = ?", 202).First(&ch202).Error)
	assert.False(t, ch201.ProbeEnabled)

	runner := NewProbeRunner(
		gdb,
		cipher,
		fakeReader,
		probe.NewOpenAIClient(15*time.Second),
		fakeSVGRenderer{},
		&fakeVisionJudge{
			verdict: &probe.VisionJudgeVerdict{
				HasSubject:          true,
				HasScene:            true,
				HasAccessory:        true,
				HasPropItem:         true,
				CoherentComposition: true,
				VisualScore:         94,
				Reason:              "大熊猫骑行姿态自然，随机配饰清晰可辨",
				Passed:              true,
			},
		},
		4,
	)

	// P0-04: disabled channel must incur ZERO upstream HTTP calls!
	_, err = runner.RunChannelProbe(context.Background(), ch201.ID, "panda", false)
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrProbeSkipped))
	assert.Equal(t, int32(0), upstreamHits.Load())

	// P1-05: rate-limited live account must incur ZERO upstream HTTP calls even if probeEnabled=true!
	require.NoError(t, gdb.Model(&ch202).Update("probe_enabled", true).Error)
	_, err = runner.RunChannelProbe(context.Background(), ch202.ID, "panda", false)
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrProbeSkipped))
	assert.Equal(t, int32(0), upstreamHits.Load())

	// Opt-in channel 201 and run Panda probe
	require.NoError(t, gdb.Model(&ch201).Update("probe_enabled", true).Error)
	vl := model.VirtualLine{
		Slug:                   "openai-enterprise",
		Name:                   "OpenAI 企业专线",
		Badge:                  "Pro · 不降智 · 企业级",
		VisibleToPublic:        true,
		HealthyWeightThreshold: 0.70,
		HealthyScoreThreshold:  85,
	}
	require.NoError(t, gdb.Create(&vl).Error)
	require.NoError(t, gdb.Create(&model.VirtualLineBinding{
		VirtualLineID:   vl.ID,
		Sub2GroupID:     12,
		Weight:          100,
		IncludeInPublic: true,
	}).Error)

	agg := NewAggregatorService(gdb, time.FixedZone("CST", 8*3600))
	runner.SetAggregator(agg)

	run, err := runner.RunChannelProbe(context.Background(), ch201.ID, "panda", false)
	require.NoError(t, err)
	assert.Equal(t, "pass", run.Verdict)
	assert.Equal(t, "gpt-5.4", run.EffectiveModel)
	assert.Equal(t, int32(1), upstreamHits.Load())

	publicLines, err := agg.BuildPublicLines(context.Background(), false)
	require.NoError(t, err)
	require.Len(t, publicLines, 1)
	require.Len(t, publicLines[0].Models, 1)

	m := publicLines[0].Models[0]
	assert.Equal(t, "healthy", publicLines[0].Status)
	assert.Equal(t, 1, m.PandaPassCount)
	require.Len(t, m.PandaSamples, 1)
	assert.True(t, m.PandaSamples[0].Passed)
	assert.NotEmpty(t, m.PandaSamples[0].Title)

	// P0-02: Zero upstream URL, account name, or secret token may leak into public JSON!
	rawPublicJSON, err := json.Marshal(publicLines)
	require.NoError(t, err)
	assert.NotContains(t, string(rawPublicJSON), "sk-live-upstream")
	assert.NotContains(t, string(rawPublicJSON), "官方美东直连")
	assert.NotContains(t, string(rawPublicJSON), upstreamSrv.URL)
}

func TestSchedulerWindowFailClosedAndFixedTimes(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)

	// P1-15: invalid HH:MM window must fail CLOSED (false), never run 24/7!
	brokenWindow := model.Sub2GroupPolicy{
		ScheduleMode:    "window",
		IntervalMinutes: 30,
		WindowStart:     "",
		WindowEnd:       "invalid",
	}
	assert.False(t, IsCandyDue(brokenWindow, time.Date(2026, 12, 27, 12, 0, 0, 0, loc)))

	policy := model.Sub2GroupPolicy{
		ScheduleMode:         "window",
		IntervalMinutes:      30,
		WindowStart:          "09:00",
		WindowEnd:            "23:00",
		EnablePandaProbe:     true,
		PandaIntervalMinutes: 120,
	}
	assert.False(t, IsCandyDue(policy, time.Date(2026, 12, 27, 3, 0, 0, 0, loc)))
	assert.True(t, IsCandyDue(policy, time.Date(2026, 12, 27, 10, 0, 0, 0, loc)))

	// Overnight window 22:00 -> 02:00
	overnight := model.Sub2GroupPolicy{
		ScheduleMode:    "window",
		IntervalMinutes: 30,
		WindowStart:     "22:00",
		WindowEnd:       "02:00",
	}
	assert.True(t, IsCandyDue(overnight, time.Date(2026, 12, 27, 23, 30, 0, 0, loc)))
	assert.True(t, IsCandyDue(overnight, time.Date(2026, 12, 28, 1, 15, 0, 0, loc)))
	assert.False(t, IsCandyDue(overnight, time.Date(2026, 12, 27, 14, 0, 0, 0, loc)))

	// Fixed times must not double-fire for same slot
	fixed := model.Sub2GroupPolicy{
		ScheduleMode:   "fixed_times",
		FixedTimesJSON: `["09:00","14:00","20:00"]`,
	}
	slotTime := time.Date(2026, 12, 27, 14, 1, 0, 0, loc)
	assert.True(t, IsCandyDue(fixed, slotTime))
	firedAt := time.Date(2026, 12, 27, 14, 0, 30, 0, loc).UTC()
	fixed.LastCandyScheduledAt = &firedAt
	assert.False(t, IsCandyDue(fixed, slotTime))
}
