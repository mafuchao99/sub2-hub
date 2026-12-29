package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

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
				"output_tokens": 2650,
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
		ScheduleMode:         "fixed_times",
		FixedTimesJSON:       `["09:00","14:00","20:00"]`,
		EnablePandaProbe:     true,
		PandaIntervalMinutes: 120,
	}
	slotTime := time.Date(2026, 12, 27, 14, 1, 0, 0, loc)
	assert.True(t, IsCandyDue(fixed, slotTime))
	assert.True(t, IsPandaDue(fixed, slotTime))
	// Outside fixed_times slot, panda MUST NOT run!
	assert.False(t, IsPandaDue(fixed, time.Date(2026, 12, 27, 16, 30, 0, 0, loc)))

	firedAt := time.Date(2026, 12, 27, 14, 0, 30, 0, loc).UTC()
	fixed.LastCandyScheduledAt = &firedAt
	fixed.LastPandaScheduledAt = &firedAt
	assert.False(t, IsCandyDue(fixed, slotTime))
	assert.False(t, IsPandaDue(fixed, slotTime))

	// Fixed times 1h apart with 120m panda interval: 15:00 slot skipped, 16:00 slot fires
	hourlyFixed := model.Sub2GroupPolicy{
		ScheduleMode:         "fixed_times",
		FixedTimesJSON:       `["14:00","15:00","16:00"]`,
		EnablePandaProbe:     true,
		PandaIntervalMinutes: 120,
		LastPandaScheduledAt: &firedAt,
	}
	assert.False(t, IsPandaDue(hourlyFixed, time.Date(2026, 12, 27, 15, 1, 0, 0, loc)))
	assert.True(t, IsPandaDue(hourlyFixed, time.Date(2026, 12, 27, 16, 1, 0, 0, loc)))

	// Overnight fixed_times 23:59 must fire within 3-minute grace window across midnight (00:00:30 next day)
	overnightFixed := model.Sub2GroupPolicy{
		ScheduleMode:         "fixed_times",
		FixedTimesJSON:       `["23:59"]`,
		EnablePandaProbe:     true,
		PandaIntervalMinutes: 120,
	}
	afterMidnight := time.Date(2026, 12, 28, 0, 0, 30, 0, loc)
	assert.True(t, IsCandyDue(overnightFixed, afterMidnight))
	assert.True(t, IsPandaDue(overnightFixed, afterMidnight))
	firedAfterMidnight := afterMidnight.UTC()
	overnightFixed.LastCandyScheduledAt = &firedAfterMidnight
	overnightFixed.LastPandaScheduledAt = &firedAfterMidnight
	assert.False(t, IsCandyDue(overnightFixed, time.Date(2026, 12, 28, 0, 1, 0, 0, loc)))
	assert.False(t, IsPandaDue(overnightFixed, time.Date(2026, 12, 28, 0, 1, 0, 0, loc)))
	// Past 3-minute window (00:02:30) must NOT fire
	overnightFixed.LastCandyScheduledAt = nil
	overnightFixed.LastPandaScheduledAt = nil
	assert.False(t, IsCandyDue(overnightFixed, time.Date(2026, 12, 28, 0, 2, 30, 0, loc)))
	assert.False(t, IsPandaDue(overnightFixed, time.Date(2026, 12, 28, 0, 2, 30, 0, loc)))

	// Unknown schedule mode must fail CLOSED for both candy and panda
	unknown := model.Sub2GroupPolicy{
		ScheduleMode:         "bogus",
		EnablePandaProbe:     true,
		PandaIntervalMinutes: 60,
	}
	assert.False(t, IsCandyDue(unknown, slotTime))
	assert.False(t, IsPandaDue(unknown, slotTime))
}

func TestSchedulerCandyAndPandaSequentialAndRotation(t *testing.T) {
	gdb, err := db.Open(&config.Config{
		DatabaseDriver: "sqlite",
		DatabaseDSN:    ":memory:",
	})
	require.NoError(t, err)

	cipher := crypto.NewCipher("unit-test-key-32-bytes-minimum!!")
	encDSN, err := cipher.Encrypt("postgres://sub2_ro:secret@sub2api-postgres:5432/sub2api")
	require.NoError(t, err)

	var totalHits atomic.Int32
	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		totalHits.Add(1)
		var reqBody map[string]any
		_ = json.NewDecoder(r.Body).Decode(&reqBody)
		inputStr, _ := json.Marshal(reqBody)

		outText := buildValidMockSVG()
		if strings.Contains(string(inputStr), "糖果") {
			outText = `{"lin":1,"su":2,"gu":3,"total":6}`
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model":       "gpt-6.3-astra",
			"status":      "completed",
			"output_text": outText,
			"usage": map[string]any{
				"input_tokens":  120,
				"output_tokens": 2600,
				"output_tokens_details": map[string]any{
					"reasoning_tokens": 120,
				},
			},
		})
	}))
	defer upstreamSrv.Close()

	src := model.Sub2Source{
		Name:             "sched-sub2",
		BaseURL:          "http://sub2-bridge:8080",
		ReadonlyPGDSNEnc: encDSN,
		Enabled:          true,
	}
	require.NoError(t, gdb.Create(&src).Error)

	fakeReader := &fakeSub2Reader{
		groups: []sub2.GroupMeta{
			{ID: 10, Name: "group-10", Platform: "openai", Status: "active"},
		},
		accounts: []sub2.AccountMeta{
			{AccountID: 101, GroupID: 10, Name: "ch-1", Platform: "openai", AccountType: "apikey", Status: "active", Schedulable: true, BaseURLDisplay: upstreamSrv.URL},
			{AccountID: 102, GroupID: 10, Name: "ch-2", Platform: "openai", AccountType: "apikey", Status: "active", Schedulable: true, BaseURLDisplay: upstreamSrv.URL},
		},
		creds: map[int64]*sub2.LiveCredential{
			101: {AccountID: 101, AccountName: "ch-1", AccountType: "apikey", Platform: "openai", Status: "active", Schedulable: true, BaseURL: upstreamSrv.URL, APIKey: "sk-1"},
			102: {AccountID: 102, AccountName: "ch-2", AccountType: "apikey", Platform: "openai", Status: "active", Schedulable: true, BaseURL: upstreamSrv.URL, APIKey: "sk-2"},
		},
	}

	syncSvc := NewSyncService(gdb, cipher, fakeReader)
	_, err = syncSvc.SyncSource(context.Background(), src.ID)
	require.NoError(t, err)

	// Enable both channels; explicitly test all-at-once candy pacing with panda_sample_mode="rotate"
	require.NoError(t, gdb.Model(&model.ChannelConfig{}).Where("sub2_group_id = ?", 10).Update("probe_enabled", true).Error)
	require.NoError(t, gdb.Model(&model.Sub2GroupPolicy{}).Where("sub2_group_id = ?", 10).Update("candy_pacing_mode", "all").Error)

	runner := NewProbeRunner(gdb, cipher, fakeReader, probe.NewOpenAIClient(15*time.Second), fakeSVGRenderer{}, &fakeVisionJudge{}, 4)
	loc := time.FixedZone("CST", 8*3600)
	sched := NewScheduler(gdb, runner, syncSvc, loc, 4, 30)
	sched.retryDelay = 20 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		sched.Wait()
	})
	sched.Start(ctx)

	// Tick 1 at 10:00 CST: both candy (2 channels) and panda (rotate -> 1 channel: ch-1) are due simultaneously!
	tick1 := time.Date(2026, 12, 28, 10, 0, 0, 0, loc).UTC()
	var fakeNow atomic.Value
	fakeNow.Store(tick1)
	sched.nowFunc = func() time.Time { return fakeNow.Load().(time.Time) }
	sched.evaluateDueProbes(ctx, tick1)

	require.Eventually(t, func() bool {
		var candyCnt, pandaCnt int64
		gdb.Model(&model.ProbeRun{}).Where("suite = ?", "candy").Count(&candyCnt)
		gdb.Model(&model.ProbeRun{}).Where("suite = ?", "panda").Count(&pandaCnt)
		return candyCnt == 2 && pandaCnt == 1
	}, 5*time.Second, 25*time.Millisecond)

	var artCnt int64
	gdb.Model(&model.PandaArtwork{}).Count(&artCnt)
	assert.Equal(t, int64(1), artCnt)

	// Verify first panda ran on ch-1 (lowest ID with nil LastPandaProbedAt)
	var firstPanda model.ProbeRun
	require.NoError(t, gdb.Where("suite = ?", "panda").First(&firstPanda).Error)
	assert.Equal(t, int64(101), firstPanda.Sub2AccountID)

	// Tick 2 at 12:00 CST: panda rotates to ch-2!
	tick2 := time.Date(2026, 12, 28, 12, 0, 0, 0, loc).UTC()
	fakeNow.Store(tick2)
	sched.evaluateDueProbes(ctx, tick2)

	require.Eventually(t, func() bool {
		var pandaCnt int64
		gdb.Model(&model.ProbeRun{}).Where("suite = ?", "panda").Count(&pandaCnt)
		return pandaCnt == 2
	}, 5*time.Second, 25*time.Millisecond)

	var secondPanda model.ProbeRun
	require.NoError(t, gdb.Where("suite = ?", "panda").Order("id DESC").First(&secondPanda).Error)
	assert.Equal(t, int64(102), secondPanda.Sub2AccountID)

	// Pause group policy -> next tick must NOT schedule any probes, while aggregator still preserves public data!
	require.NoError(t, gdb.Model(&model.Sub2GroupPolicy{}).Where("sub2_group_id = ?", 10).Update("enabled", false).Error)
	hitsBeforePause := totalHits.Load()
	sched.evaluateDueProbes(ctx, time.Date(2026, 12, 28, 15, 0, 0, 0, loc).UTC())
	time.Sleep(60 * time.Millisecond)
	assert.Equal(t, hitsBeforePause, totalHits.Load())

	// Aggregator preserves public line summary with paused schedule label
	vl := model.VirtualLine{
		Slug:                   "paused-test",
		Name:                   "Paused Test Line",
		VisibleToPublic:        true,
		HealthyWeightThreshold: 0.70,
		HealthyScoreThreshold:  85,
	}
	require.NoError(t, gdb.Create(&vl).Error)
	require.NoError(t, gdb.Create(&model.VirtualLineBinding{VirtualLineID: vl.ID, Sub2GroupID: 10, Weight: 100, IncludeInPublic: true}).Error)
	agg := NewAggregatorService(gdb, loc)
	lines, err := agg.BuildPublicLines(context.Background(), false)
	require.NoError(t, err)
	require.Len(t, lines, 1)
	require.Len(t, lines[0].Models, 1)
	assert.Contains(t, lines[0].Models[0].ScheduleSummary, "已暂停")
	assert.Len(t, lines[0].Models[0].PandaSamples, 2)
}

func TestSchedulerInFlightRetrySucceedsAfterLockRelease(t *testing.T) {
	gdb, err := db.Open(&config.Config{
		DatabaseDriver: "sqlite",
		DatabaseDSN:    ":memory:",
	})
	require.NoError(t, err)

	cipher := crypto.NewCipher("unit-test-key-32-bytes-minimum!!")
	encDSN, err := cipher.Encrypt("postgres://sub2_ro:secret@sub2api-postgres:5432/sub2api")
	require.NoError(t, err)

	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model":       "gpt-6.3-astra",
			"status":      "completed",
			"output_text": buildValidMockSVG(),
			"usage": map[string]any{
				"input_tokens":  100,
				"output_tokens": 200,
				"output_tokens_details": map[string]any{
					"reasoning_tokens": 120,
				},
			},
		})
	}))
	defer upstreamSrv.Close()

	src := model.Sub2Source{Name: "retry-sub2", ReadonlyPGDSNEnc: encDSN, Enabled: true}
	require.NoError(t, gdb.Create(&src).Error)

	fakeReader := &fakeSub2Reader{
		groups:   []sub2.GroupMeta{{ID: 20, Name: "group-20", Platform: "openai", Status: "active"}},
		accounts: []sub2.AccountMeta{{AccountID: 201, GroupID: 20, Name: "ch-retry", Platform: "openai", AccountType: "apikey", Status: "active", Schedulable: true, BaseURLDisplay: upstreamSrv.URL}},
		creds:    map[int64]*sub2.LiveCredential{201: {AccountID: 201, AccountName: "ch-retry", AccountType: "apikey", Platform: "openai", Status: "active", Schedulable: true, BaseURL: upstreamSrv.URL, APIKey: "sk-r"}},
	}

	syncSvc := NewSyncService(gdb, cipher, fakeReader)
	_, err = syncSvc.SyncSource(context.Background(), src.ID)
	require.NoError(t, err)

	var ch model.ChannelConfig
	require.NoError(t, gdb.Where("sub2_account_id = ?", 201).First(&ch).Error)
	require.NoError(t, gdb.Model(&ch).Update("probe_enabled", true).Error)

	runner := NewProbeRunner(gdb, cipher, fakeReader, probe.NewOpenAIClient(15*time.Second), fakeSVGRenderer{}, &fakeVisionJudge{}, 2)
	sched := NewScheduler(gdb, runner, syncSvc, time.UTC, 2, 30)
	sched.retryDelay = 25 * time.Millisecond

	retryTriggered := make(chan int, 4)
	sched.onInFlightRetry = func(_ uint, _ string, attempt int) {
		retryTriggered <- attempt
	}

	// Hold the account lock BEFORE enqueueing so the first worker attempt is guaranteed to hit ErrProbeInFlight.
	require.True(t, runner.acquireAccountLock(src.ID, 201))
	lockReleased := false
	t.Cleanup(func() {
		if !lockReleased {
			runner.releaseAccountLock(src.ID, 201)
		}
	})

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		sched.Wait()
	})
	sched.Start(ctx)

	_, pOK := sched.tryEnqueueSuites(ch.ID, []string{"panda"}, nil, nil, nil)
	require.True(t, pOK)

	// Wait deterministically until ErrProbeInFlight actually scheduled retry attempt #1!
	select {
	case attempt := <-retryTriggered:
		assert.Equal(t, 1, attempt)
	case <-time.After(3 * time.Second):
		t.Fatal("expected in-flight retry to trigger before timeout")
	}

	// Now release lock so retry #1 succeeds.
	runner.releaseAccountLock(src.ID, 201)
	lockReleased = true

	require.Eventually(t, func() bool {
		var cnt int64
		gdb.Model(&model.ProbeRun{}).Where("channel_id = ? AND suite = ?", ch.ID, "panda").Count(&cnt)
		return cnt == 1
	}, 3*time.Second, 20*time.Millisecond)
}

func TestSchedulerMultiCooldownNoStarvationAndRotateFallback(t *testing.T) {
	gdb, err := db.Open(&config.Config{
		DatabaseDriver: "sqlite",
		DatabaseDSN:    ":memory:",
	})
	require.NoError(t, err)

	cipher := crypto.NewCipher("unit-test-key-32-bytes-minimum!!")
	encDSN, err := cipher.Encrypt("postgres://sub2_ro:secret@sub2api-postgres:5432/sub2api")
	require.NoError(t, err)

	var upstreamHits atomic.Int32
	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model":       "gpt-6.3-astra",
			"status":      "completed",
			"output_text": buildValidMockSVG(),
			"usage": map[string]any{
				"input_tokens":  100,
				"output_tokens": 2600,
				"output_tokens_details": map[string]any{
					"reasoning_tokens": 120,
				},
			},
		})
	}))
	defer upstreamSrv.Close()

	src := model.Sub2Source{Name: "cd-sub2", ReadonlyPGDSNEnc: encDSN, Enabled: true}
	require.NoError(t, gdb.Create(&src).Error)

	future := time.Now().UTC().Add(30 * time.Minute)
	fakeReader := &fakeSub2Reader{
		groups: []sub2.GroupMeta{{ID: 30, Name: "group-30", Platform: "openai", Status: "active"}},
		accounts: []sub2.AccountMeta{
			{AccountID: 301, GroupID: 30, Name: "A-cooldown", Platform: "openai", AccountType: "apikey", Status: "active", Schedulable: true, BaseURLDisplay: upstreamSrv.URL},
			{AccountID: 302, GroupID: 30, Name: "B-cooldown", Platform: "openai", AccountType: "apikey", Status: "active", Schedulable: true, BaseURLDisplay: upstreamSrv.URL},
			{AccountID: 303, GroupID: 30, Name: "C-healthy", Platform: "openai", AccountType: "apikey", Status: "active", Schedulable: true, BaseURLDisplay: upstreamSrv.URL},
			{AccountID: 304, GroupID: 30, Name: "D-healthy", Platform: "openai", AccountType: "apikey", Status: "active", Schedulable: true, BaseURLDisplay: upstreamSrv.URL},
		},
		creds: map[int64]*sub2.LiveCredential{
			301: {AccountID: 301, AccountType: "apikey", Platform: "openai", Status: "active", Schedulable: true, RateLimitResetAt: &future, BaseURL: upstreamSrv.URL, APIKey: "sk-a"},
			302: {AccountID: 302, AccountType: "apikey", Platform: "openai", Status: "active", Schedulable: true, RateLimitResetAt: &future, BaseURL: upstreamSrv.URL, APIKey: "sk-b"},
			303: {AccountID: 303, AccountType: "apikey", Platform: "openai", Status: "active", Schedulable: true, BaseURL: upstreamSrv.URL, APIKey: "sk-c"},
			304: {AccountID: 304, AccountType: "apikey", Platform: "openai", Status: "active", Schedulable: true, BaseURL: upstreamSrv.URL, APIKey: "sk-d"},
		},
	}

	syncSvc := NewSyncService(gdb, cipher, fakeReader)
	_, err = syncSvc.SyncSource(context.Background(), src.ID)
	require.NoError(t, err)
	require.NoError(t, gdb.Model(&model.ChannelConfig{}).Where("sub2_group_id = ?", 30).Update("probe_enabled", true).Error)

	loc := time.FixedZone("CST", 8*3600)
	tick1 := time.Date(2026, 12, 28, 10, 0, 0, 0, loc).UTC()
	require.NoError(t, gdb.Model(&model.Sub2GroupPolicy{}).Where("sub2_group_id = ?", 30).Update("last_candy_scheduled_at", tick1).Error)

	runner := NewProbeRunner(gdb, cipher, fakeReader, probe.NewOpenAIClient(15*time.Second), fakeSVGRenderer{}, &fakeVisionJudge{}, 2)
	sched := NewScheduler(gdb, runner, syncSvc, loc, 2, 30)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		sched.Wait()
	})
	sched.Start(ctx)

	// Round 1: A & B are skipped (0 spend), fallback lands on C (1 real Panda call)!
	var fakeNow atomic.Value
	fakeNow.Store(tick1)
	sched.nowFunc = func() time.Time { return fakeNow.Load().(time.Time) }
	sched.evaluateDueProbes(ctx, tick1)
	require.Eventually(t, func() bool {
		var cnt int64
		gdb.Model(&model.ProbeRun{}).Where("suite = ? AND sub2_account_id = ?", "panda", 303).Count(&cnt)
		return cnt == 1
	}, 3*time.Second, 20*time.Millisecond)
	assert.Equal(t, int32(1), upstreamHits.Load())

	// Round 2: D has never been attempted -> D is picked directly (1 real Panda call)!
	tick2 := time.Date(2026, 12, 28, 12, 0, 0, 0, loc).UTC()
	fakeNow.Store(tick2)
	require.NoError(t, gdb.Model(&model.Sub2GroupPolicy{}).Where("sub2_group_id = ?", 30).Update("last_candy_scheduled_at", tick2).Error)
	sched.evaluateDueProbes(ctx, tick2)
	require.Eventually(t, func() bool {
		var cnt int64
		gdb.Model(&model.ProbeRun{}).Where("suite = ? AND sub2_account_id = ?", "panda", 304).Count(&cnt)
		return cnt == 1
	}, 3*time.Second, 20*time.Millisecond)
	assert.Equal(t, int32(2), upstreamHits.Load())
}

func TestSchedulerQueueFullNoDuplicateProbeAndAllMode(t *testing.T) {
	gdb, err := db.Open(&config.Config{
		DatabaseDriver: "sqlite",
		DatabaseDSN:    ":memory:",
	})
	require.NoError(t, err)

	cipher := crypto.NewCipher("unit-test-key-32-bytes-minimum!!")
	encDSN, err := cipher.Encrypt("postgres://sub2_ro:secret@sub2api-postgres:5432/sub2api")
	require.NoError(t, err)

	src := model.Sub2Source{Name: "q-sub2", ReadonlyPGDSNEnc: encDSN, Enabled: true}
	require.NoError(t, gdb.Create(&src).Error)

	fakeReader := &fakeSub2Reader{
		groups: []sub2.GroupMeta{{ID: 40, Name: "group-40", Platform: "openai", Status: "active"}},
		accounts: []sub2.AccountMeta{
			{AccountID: 401, GroupID: 40, Name: "q-1", Platform: "openai", AccountType: "apikey", Status: "active", Schedulable: true},
			{AccountID: 402, GroupID: 40, Name: "q-2", Platform: "openai", AccountType: "apikey", Status: "active", Schedulable: true},
			{AccountID: 403, GroupID: 40, Name: "q-3", Platform: "openai", AccountType: "apikey", Status: "active", Schedulable: true},
		},
	}
	syncSvc := NewSyncService(gdb, cipher, fakeReader)
	_, err = syncSvc.SyncSource(context.Background(), src.ID)
	require.NoError(t, err)
	require.NoError(t, gdb.Model(&model.ChannelConfig{}).Where("sub2_group_id = ?", 40).Update("probe_enabled", true).Error)
	require.NoError(t, gdb.Model(&model.Sub2GroupPolicy{}).Where("sub2_group_id = ?", 40).Updates(map[string]any{
		"panda_sample_mode": "all",
	}).Error)

	runner := NewProbeRunner(gdb, cipher, fakeReader, probe.NewOpenAIClient(5*time.Second), nil, nil, 1)
	loc := time.FixedZone("CST", 8*3600)
	sched := NewScheduler(gdb, runner, syncSvc, loc, 1, 30)
	// Tiny 1-slot buffer with NO workers running so we can deterministically observe partial enqueue + deferred drain.
	sched.jobs = make(chan probeJob, 1)

	tick1 := time.Date(2026, 12, 28, 10, 0, 0, 0, loc).UTC()
	sched.evaluateDueProbes(context.Background(), tick1)

	// Exactly 1 job entered the 1-slot queue; other 2 channels deferred, and schedule timestamp advanced so job 1 won't repeat!
	require.Equal(t, 1, len(sched.jobs))
	job1 := <-sched.jobs
	assert.Equal(t, []string{"candy", "panda"}, job1.Suites)
	sched.releaseQueuedSuites(job1.ChannelID, job1.Suites)

	// Next tick (30s later): ONLY the 2 deferred channels should be targeted, NEVER job1.ChannelID!
	tick2 := tick1.Add(30 * time.Second)
	sched.evaluateDueProbes(context.Background(), tick2)
	require.Equal(t, 1, len(sched.jobs))
	job2 := <-sched.jobs
	assert.NotEqual(t, job1.ChannelID, job2.ChannelID)
	sched.releaseQueuedSuites(job2.ChannelID, job2.Suites)

	// Third tick drains the final 3rd channel
	tick3 := tick2.Add(30 * time.Second)
	sched.evaluateDueProbes(context.Background(), tick3)
	require.Equal(t, 1, len(sched.jobs))
	job3 := <-sched.jobs
	assert.NotEqual(t, job1.ChannelID, job3.ChannelID)
	assert.NotEqual(t, job2.ChannelID, job3.ChannelID)
	sched.releaseQueuedSuites(job3.ChannelID, job3.Suites)

	// Fourth tick: nothing left deferred, nothing due -> 0 jobs enqueued!
	sched.evaluateDueProbes(context.Background(), tick3.Add(30*time.Second))
	assert.Equal(t, 0, len(sched.jobs))
}

func TestManualProbeGuardrailsAndAggregatorPandaRenormalization(t *testing.T) {
	gdb, err := db.Open(&config.Config{
		DatabaseDriver: "sqlite",
		DatabaseDSN:    ":memory:",
	})
	require.NoError(t, err)

	cipher := crypto.NewCipher("unit-test-key-32-bytes-minimum!!")
	encDSN, err := cipher.Encrypt("postgres://sub2_ro:secret@sub2api-postgres:5432/sub2api")
	require.NoError(t, err)

	var hits atomic.Int32
	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model":       "gpt-6.3-astra",
			"status":      "completed",
			"output_text": buildValidMockSVG(),
			"usage": map[string]any{
				"input_tokens":  100,
				"output_tokens": 2600,
				"output_tokens_details": map[string]any{
					"reasoning_tokens": 120,
				},
			},
		})
	}))
	defer upstreamSrv.Close()

	src := model.Sub2Source{Name: "m-sub2", ReadonlyPGDSNEnc: encDSN, Enabled: true}
	require.NoError(t, gdb.Create(&src).Error)

	fakeReader := &fakeSub2Reader{
		groups: []sub2.GroupMeta{{ID: 50, Name: "group-50", Platform: "openai", Status: "active"}},
		accounts: []sub2.AccountMeta{
			{AccountID: 501, GroupID: 50, Name: "disabled-ch", Platform: "openai", AccountType: "apikey", Status: "active", Schedulable: true, BaseURLDisplay: upstreamSrv.URL},
			{AccountID: 502, GroupID: 50, Name: "enabled-ch-1", Platform: "openai", AccountType: "apikey", Status: "active", Schedulable: true, BaseURLDisplay: upstreamSrv.URL},
			{AccountID: 503, GroupID: 50, Name: "enabled-ch-2", Platform: "openai", AccountType: "apikey", Status: "active", Schedulable: true, BaseURLDisplay: upstreamSrv.URL},
		},
		creds: map[int64]*sub2.LiveCredential{
			501: {AccountID: 501, AccountType: "apikey", Platform: "openai", Status: "active", Schedulable: true, BaseURL: upstreamSrv.URL, APIKey: "sk-1"},
			502: {AccountID: 502, AccountType: "apikey", Platform: "openai", Status: "active", Schedulable: true, BaseURL: upstreamSrv.URL, APIKey: "sk-2"},
			503: {AccountID: 503, AccountType: "apikey", Platform: "openai", Status: "active", Schedulable: true, BaseURL: upstreamSrv.URL, APIKey: "sk-3"},
		},
	}
	syncSvc := NewSyncService(gdb, cipher, fakeReader)
	_, err = syncSvc.SyncSource(context.Background(), src.ID)
	require.NoError(t, err)

	var ch501, ch502, ch503 model.ChannelConfig
	require.NoError(t, gdb.Where("sub2_account_id = ?", 501).First(&ch501).Error)
	require.NoError(t, gdb.Where("sub2_account_id = ?", 502).First(&ch502).Error)
	require.NoError(t, gdb.Where("sub2_account_id = ?", 503).First(&ch503).Error)

	// Pause group policy & disable scheduled panda, enable ch502 and ch503, keep ch501 disabled.
	require.NoError(t, gdb.Model(&model.Sub2GroupPolicy{}).Where("sub2_group_id = ?", 50).Updates(map[string]any{
		"enabled":            false,
		"enable_panda_probe": false,
	}).Error)
	require.NoError(t, gdb.Model(&ch502).Update("probe_enabled", true).Error)
	require.NoError(t, gdb.Model(&ch503).Update("probe_enabled", true).Error)

	runner := NewProbeRunner(gdb, cipher, fakeReader, probe.NewOpenAIClient(15*time.Second), fakeSVGRenderer{}, &fakeVisionJudge{}, 2)

	// F3: manual=true MUST STILL block disabled channel ch501 (0 upstream spend!)
	_, err = runner.RunChannelProbe(context.Background(), ch501.ID, "panda", true)
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrProbeSkipped))
	assert.Equal(t, int32(0), hits.Load())

	// Manual=true on enabled channel ch502 MUST SUCCEED even though group schedule & auto-panda are paused!
	run, err := runner.RunChannelProbe(context.Background(), ch502.ID, "panda", true)
	require.NoError(t, err)
	assert.Equal(t, "pass", run.Verdict)
	assert.Equal(t, int32(1), hits.Load())

	// F9: ch503 is healthy on candy but NEVER sampled for panda (and has an infra_error panda run);
	// breakdown.panda MUST re-normalize across channels with valid panda runs (= 100.0, NOT 50.0)!
	now := time.Now().UTC()
	require.NoError(t, gdb.Model(&ch503).Updates(map[string]any{
		"last_status":     "healthy",
		"last_score":      95.0,
		"last_meta_score": 100.0,
		"last_probed_at":  now,
	}).Error)
	require.NoError(t, gdb.Create(&model.ProbeRun{
		RunUID:         "pr_infra_503",
		SourceID:       src.ID,
		Sub2GroupID:    50,
		ChannelID:      ch503.ID,
		Sub2AccountID:  503,
		Suite:          "panda",
		RequestedModel: "gpt-6.3-astra",
		Verdict:        "infra_error",
		PandaScore:     0,
		RedFlagsJSON:   "[]",
		SnapshotJSON:   "{}",
		CreatedAt:      now,
	}).Error)

	vl := model.VirtualLine{
		Slug:                   "renorm-line",
		Name:                   "Renorm Line",
		VisibleToPublic:        true,
		HealthyWeightThreshold: 0.5,
		HealthyScoreThreshold:  85,
	}
	require.NoError(t, gdb.Create(&vl).Error)
	require.NoError(t, gdb.Create(&model.VirtualLineBinding{VirtualLineID: vl.ID, Sub2GroupID: 50, Weight: 100, IncludeInPublic: true}).Error)

	agg := NewAggregatorService(gdb, time.UTC)
	lines, err := agg.BuildPublicLines(context.Background(), false)
	require.NoError(t, err)
	require.Len(t, lines, 1)
	require.Len(t, lines[0].Models, 1)
	assert.Equal(t, 100.0, lines[0].Models[0].Breakdown.Panda)
}

type hookSVGRenderer struct {
	onRender func()
}

func (h hookSVGRenderer) RenderPNG(_ context.Context, _ string) ([]byte, error) {
	if h.onRender != nil {
		h.onRender()
	}
	return []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}, nil
}

type countingVisionJudge struct {
	hits atomic.Int32
}

func (j *countingVisionJudge) Evaluate(_ context.Context, _ probe.VisionJudgeSettings, _ probe.PandaPromptSpec, _ []byte) (*probe.VisionJudgeVerdict, error) {
	j.hits.Add(1)
	return &probe.VisionJudgeVerdict{
		HasSubject: true, HasScene: true, HasAccessory: true, HasPropItem: true, CoherentComposition: true,
		VisualScore: 92, Reason: "ok", Passed: true,
	}, nil
}

func TestPandaPausedBeforeJudgePersistsRunWithoutFallbackDoubleSpend(t *testing.T) {
	gdb, err := db.Open(&config.Config{DatabaseDriver: "sqlite", DatabaseDSN: ":memory:"})
	require.NoError(t, err)

	cipher := crypto.NewCipher("unit-test-key-32-bytes-minimum!!")
	encDSN, err := cipher.Encrypt("postgres://sub2_ro:secret@sub2api-postgres:5432/sub2api")
	require.NoError(t, err)
	encJudgeKey, err := cipher.Encrypt("sk-judge-test")
	require.NoError(t, err)
	require.NoError(t, gdb.Create(&model.VisionJudgeConfig{
		Enabled: true, BaseURL: "https://api.openai.com", APIKeyEnc: encJudgeKey,
		Model: "gpt-4.1-mini", MinScore: 70, TimeoutSec: 30,
	}).Error)

	var upstreamHits atomic.Int32
	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "gpt-6.3-astra", "status": "completed", "output_text": buildValidMockSVG(),
			"usage": map[string]any{"input_tokens": 100, "output_tokens": 400, "output_tokens_details": map[string]any{"reasoning_tokens": 120}},
		})
	}))
	defer upstreamSrv.Close()

	src := model.Sub2Source{Name: "p101-sub2", ReadonlyPGDSNEnc: encDSN, Enabled: true}
	require.NoError(t, gdb.Create(&src).Error)

	fakeReader := &fakeSub2Reader{
		groups: []sub2.GroupMeta{{ID: 60, Name: "group-60", Platform: "openai", Status: "active"}},
		accounts: []sub2.AccountMeta{
			{AccountID: 601, GroupID: 60, Name: "A-ch", Platform: "openai", AccountType: "apikey", Status: "active", Schedulable: true, BaseURLDisplay: upstreamSrv.URL},
			{AccountID: 602, GroupID: 60, Name: "B-ch", Platform: "openai", AccountType: "apikey", Status: "active", Schedulable: true, BaseURLDisplay: upstreamSrv.URL},
		},
		creds: map[int64]*sub2.LiveCredential{
			601: {AccountID: 601, AccountType: "apikey", Platform: "openai", Status: "active", Schedulable: true, BaseURL: upstreamSrv.URL, APIKey: "sk-a"},
			602: {AccountID: 602, AccountType: "apikey", Platform: "openai", Status: "active", Schedulable: true, BaseURL: upstreamSrv.URL, APIKey: "sk-b"},
		},
	}
	syncSvc := NewSyncService(gdb, cipher, fakeReader)
	_, err = syncSvc.SyncSource(context.Background(), src.ID)
	require.NoError(t, err)
	require.NoError(t, gdb.Model(&model.ChannelConfig{}).Where("sub2_group_id = ?", 60).Update("probe_enabled", true).Error)

	var chA model.ChannelConfig
	require.NoError(t, gdb.Where("sub2_account_id = ?", 601).First(&chA).Error)

	judge := &countingVisionJudge{}
	renderer := hookSVGRenderer{
		onRender: func() {
			// Admin disables Channel A mid-flight (after upstream generation, before Vision Judge call)
			_ = gdb.Model(&model.ChannelConfig{}).Where("id = ?", chA.ID).Update("probe_enabled", false).Error
		},
	}
	runner := NewProbeRunner(gdb, cipher, fakeReader, probe.NewOpenAIClient(15*time.Second), renderer, judge, 2)
	loc := time.FixedZone("CST", 8*3600)
	sched := NewScheduler(gdb, runner, syncSvc, loc, 2, 30)

	tick := time.Date(2026, 12, 28, 10, 0, 0, 0, loc).UTC()
	sched.nowFunc = func() time.Time { return tick }
	require.NoError(t, gdb.Model(&model.Sub2GroupPolicy{}).Where("sub2_group_id = ?", 60).Update("last_candy_scheduled_at", tick).Error)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		sched.Wait()
	})
	sched.Start(ctx)

	sched.evaluateDueProbes(ctx, tick)

	require.Eventually(t, func() bool {
		var cnt int64
		gdb.Model(&model.ProbeRun{}).Where("channel_id = ? AND suite = ?", chA.ID, "panda").Count(&cnt)
		return cnt == 1
	}, 3*time.Second, 20*time.Millisecond)

	// Wait briefly to confirm fallback B is NEVER triggered
	time.Sleep(60 * time.Millisecond)
	assert.Equal(t, int32(1), upstreamHits.Load(), "must not double-spend by falling back to channel B after A spent upstream tokens")
	assert.Equal(t, int32(0), judge.hits.Load(), "must skip paid vision judge after channel A was disabled")

	var run model.ProbeRun
	require.NoError(t, gdb.Where("channel_id = ? AND suite = ?", chA.ID, "panda").First(&run).Error)
	assert.Equal(t, "infra_error", run.Verdict)
	assert.Contains(t, run.RedFlagsJSON, "vision_judge_skipped_paused")
	assert.Equal(t, 400, run.OutputTokens)

	var artCnt int64
	gdb.Model(&model.PandaArtwork{}).Where("run_uid = ?", run.RunUID).Count(&artCnt)
	assert.Equal(t, int64(1), artCnt, "sanitized artwork from A must still be persisted")
}

func TestSchedulerRetryWaitsForFullQueueAndDeferredInvalidation(t *testing.T) {
	gdb, err := db.Open(&config.Config{DatabaseDriver: "sqlite", DatabaseDSN: ":memory:"})
	require.NoError(t, err)

	cipher := crypto.NewCipher("unit-test-key-32-bytes-minimum!!")
	encDSN, err := cipher.Encrypt("postgres://sub2_ro:secret@sub2api-postgres:5432/sub2api")
	require.NoError(t, err)

	src := model.Sub2Source{Name: "def-sub2", ReadonlyPGDSNEnc: encDSN, Enabled: true}
	require.NoError(t, gdb.Create(&src).Error)

	fakeReader := &fakeSub2Reader{
		groups: []sub2.GroupMeta{{ID: 70, Name: "group-70", Platform: "openai", Status: "active"}},
		accounts: []sub2.AccountMeta{
			{AccountID: 701, GroupID: 70, Name: "d-1", Platform: "openai", AccountType: "apikey", Status: "active", Schedulable: true},
			{AccountID: 702, GroupID: 70, Name: "d-2", Platform: "openai", AccountType: "apikey", Status: "active", Schedulable: true},
			{AccountID: 703, GroupID: 70, Name: "d-3", Platform: "openai", AccountType: "apikey", Status: "active", Schedulable: true},
		},
	}
	syncSvc := NewSyncService(gdb, cipher, fakeReader)
	_, err = syncSvc.SyncSource(context.Background(), src.ID)
	require.NoError(t, err)
	require.NoError(t, gdb.Model(&model.ChannelConfig{}).Where("sub2_group_id = ?", 70).Update("probe_enabled", true).Error)
	require.NoError(t, gdb.Model(&model.Sub2GroupPolicy{}).Where("sub2_group_id = ?", 70).Update("panda_sample_mode", "all").Error)

	runner := NewProbeRunner(gdb, cipher, fakeReader, probe.NewOpenAIClient(5*time.Second), nil, nil, 1)
	loc := time.FixedZone("CST", 8*3600)
	sched := NewScheduler(gdb, runner, syncSvc, loc, 1, 30)
	sched.retryDelay = 15 * time.Millisecond
	sched.jobs = make(chan probeJob, 1)

	// P1-02: scheduleRetry MUST wait for full queue capacity instead of dropping!
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		sched.Wait()
	})
	sched.jobs <- probeJob{ChannelID: 999, Suites: []string{"candy"}}
	sched.qMu.Lock()
	sched.queued["1:panda"] = struct{}{}
	sched.qMu.Unlock()
	sched.scheduleRetry(ctx, 1, []string{"panda"}, 1, nil, nil, nil)
	time.Sleep(35 * time.Millisecond)
	// Drain blocking slot -> retry job must immediately enter queue!
	<-sched.jobs
	select {
	case retried := <-sched.jobs:
		assert.Equal(t, uint(1), retried.ChannelID)
		assert.Equal(t, []string{"panda"}, retried.Suites)
		assert.Equal(t, 1, retried.Attempt)
	case <-time.After(2 * time.Second):
		t.Fatal("expected retry job to wait for queue capacity and enqueue without dropping")
	}
	sched.releaseQueuedSuites(1, []string{"panda"})

	// P1-03: Partial enqueue populates deferredCycle in "all" mode; switching to "rotate" invalidates stale deferred panda channels!
	tick1 := time.Date(2026, 12, 28, 10, 0, 0, 0, loc).UTC()
	sched.evaluateDueProbes(ctx, tick1)
	require.Equal(t, 1, len(sched.jobs))
	j1 := <-sched.jobs
	sched.releaseQueuedSuites(j1.ChannelID, j1.Suites)

	// Admin changes policy (panda_sample_mode -> rotate & pauses policy)
	require.NoError(t, gdb.Model(&model.Sub2GroupPolicy{}).Where("sub2_group_id = ?", 70).Updates(map[string]any{
		"panda_sample_mode": "rotate",
		"enabled":           false,
		"updated_at":        time.Now().UTC().Add(time.Second),
	}).Error)
	// Next tick while paused prunes deferredCycle
	sched.evaluateDueProbes(ctx, tick1.Add(30*time.Second))
	assert.Equal(t, 0, len(sched.jobs))

	// Resume outside window (03:00 CST) -> MUST NOT fire stale deferred tasks!
	require.NoError(t, gdb.Model(&model.Sub2GroupPolicy{}).Where("sub2_group_id = ?", 70).Updates(map[string]any{
		"enabled":    true,
		"updated_at": time.Now().UTC().Add(2 * time.Second),
	}).Error)
	sched.evaluateDueProbes(ctx, time.Date(2026, 12, 29, 3, 0, 0, 0, loc).UTC())
	assert.Equal(t, 0, len(sched.jobs))
}

func TestAggregatorMultiSourceSameGroupIDDoesNotFlipOnPause(t *testing.T) {
	gdb, err := db.Open(&config.Config{DatabaseDriver: "sqlite", DatabaseDSN: ":memory:"})
	require.NoError(t, err)

	src1 := model.Sub2Source{Name: "src-1", Enabled: true}
	src2 := model.Sub2Source{Name: "src-2", Enabled: true}
	require.NoError(t, gdb.Create(&src1).Error)
	require.NoError(t, gdb.Create(&src2).Error)

	p1 := model.Sub2GroupPolicy{
		SourceID: src1.ID, Sub2GroupID: 10, GroupName: "g10-src1", DisplayAlias: "G10-S1", Platform: "openai",
		TargetModel: "model-from-src1", APIMode: "responses", ReasoningEffort: "high", ScheduleMode: "interval",
		IntervalMinutes: 60, WindowStart: "09:00", WindowEnd: "23:00", FixedTimesJSON: "[]",
		EnablePandaProbe: false, PandaIntervalMinutes: 120, PandaSampleMode: "rotate",
		OnlyAPIKey: true, OnlySchedulable: true, NewChannelPolicy: "manual", ExcludeKeywordsJSON: "[]", NewAPIChannelIDsJSON: "[]",
		Enabled: false, // paused!
	}
	p2 := model.Sub2GroupPolicy{
		SourceID: src2.ID, Sub2GroupID: 10, GroupName: "g10-src2", DisplayAlias: "G10-S2", Platform: "openai",
		TargetModel: "model-from-src2", APIMode: "responses", ReasoningEffort: "high", ScheduleMode: "interval",
		IntervalMinutes: 60, WindowStart: "09:00", WindowEnd: "23:00", FixedTimesJSON: "[]",
		EnablePandaProbe: false, PandaIntervalMinutes: 120, PandaSampleMode: "rotate",
		OnlyAPIKey: true, OnlySchedulable: true, NewChannelPolicy: "manual", ExcludeKeywordsJSON: "[]", NewAPIChannelIDsJSON: "[]",
		Enabled: true,
	}
	require.NoError(t, gdb.Create(&p1).Error)
	require.NoError(t, gdb.Create(&p2).Error)

	now := time.Now().UTC()
	require.NoError(t, gdb.Create(&model.ChannelConfig{
		SourceID: src1.ID, Sub2GroupID: 10, Sub2AccountID: 1, Name: "c1", AccountType: "apikey",
		Sub2Status: "active", Sub2Schedulable: true, Weight: 50, ProbeEnabled: true,
		LastStatus: "healthy", LastScore: 95, LastProbedModel: "model-from-src1", LastProbedAt: &now, RedFlagsJSON: "[]",
	}).Error)
	require.NoError(t, gdb.Create(&model.ChannelConfig{
		SourceID: src2.ID, Sub2GroupID: 10, Sub2AccountID: 2, Name: "c2", AccountType: "apikey",
		Sub2Status: "active", Sub2Schedulable: true, Weight: 50, ProbeEnabled: true,
		LastStatus: "healthy", LastScore: 99, LastProbedModel: "model-from-src2", LastProbedAt: &now, RedFlagsJSON: "[]",
	}).Error)

	vl := model.VirtualLine{Slug: "s10", Name: "Line 10", VisibleToPublic: true, HealthyWeightThreshold: 0.5, HealthyScoreThreshold: 80}
	require.NoError(t, gdb.Create(&vl).Error)
	require.NoError(t, gdb.Create(&model.VirtualLineBinding{VirtualLineID: vl.ID, Sub2GroupID: 10, Weight: 100, IncludeInPublic: true}).Error)

	agg := NewAggregatorService(gdb, time.UTC)
	lines, err := agg.BuildPublicLines(context.Background(), false)
	require.NoError(t, err)
	require.Len(t, lines, 1)
	require.Len(t, lines[0].Models, 1)
	// Must keep deterministic policy 1 (src-1) even when paused, NEVER silently flip to src-2!
	assert.Equal(t, "model-from-src1", lines[0].Models[0].Model)

	// Disabling src-1 MUST NOT cause legacy binding (PolicyID==0) to flip over to src-2 either!
	require.NoError(t, gdb.Model(&src1).Update("enabled", false).Error)
	agg.InvalidateCache()
	linesAfterDisable, err := agg.BuildPublicLines(context.Background(), false)
	require.NoError(t, err)
	require.Len(t, linesAfterDisable, 1)
	assert.Empty(t, linesAfterDisable[0].Models, "disabling original source must NOT silently flip legacy binding to another source")

	// Explicit PolicyID binding to p2 unambiguously targets src-2!
	vl2 := model.VirtualLine{Slug: "s10-src2", Name: "Line 10 Src2", VisibleToPublic: true, HealthyWeightThreshold: 0.5, HealthyScoreThreshold: 80}
	require.NoError(t, gdb.Create(&vl2).Error)
	require.NoError(t, gdb.Create(&model.VirtualLineBinding{VirtualLineID: vl2.ID, PolicyID: p2.ID, Sub2GroupID: 10, Weight: 100, IncludeInPublic: true}).Error)
	agg.InvalidateCache()
	linesExplicit, err := agg.BuildPublicLines(context.Background(), false)
	require.NoError(t, err)
	require.Len(t, linesExplicit, 2)
	require.Len(t, linesExplicit[1].Models, 1)
	assert.Equal(t, "model-from-src2", linesExplicit[1].Models[0].Model)
}

func TestSchedulerQueuedJobAbortsOnConfigChangeWindowExitAndFixedExpiry(t *testing.T) {
	gdb, err := db.Open(&config.Config{DatabaseDriver: "sqlite", DatabaseDSN: ":memory:"})
	require.NoError(t, err)

	cipher := crypto.NewCipher("unit-test-key-32-bytes-minimum!!")
	encDSN, err := cipher.Encrypt("postgres://sub2_ro:secret@sub2api-postgres:5432/sub2api")
	require.NoError(t, err)

	var upstreamHits atomic.Int32
	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "gpt-6.3-astra", "status": "completed", "output_text": buildValidMockSVG(),
			"usage": map[string]any{"input_tokens": 100, "output_tokens": 2600, "output_tokens_details": map[string]any{"reasoning_tokens": 120}},
		})
	}))
	defer upstreamSrv.Close()

	src := model.Sub2Source{Name: "guard-sub2", ReadonlyPGDSNEnc: encDSN, Enabled: true}
	require.NoError(t, gdb.Create(&src).Error)
	fakeReader := &fakeSub2Reader{
		groups: []sub2.GroupMeta{{ID: 80, Name: "group-80", Platform: "openai", Status: "active"}},
		accounts: []sub2.AccountMeta{
			{AccountID: 801, GroupID: 80, Name: "g-1", Platform: "openai", AccountType: "apikey", Status: "active", Schedulable: true, BaseURLDisplay: upstreamSrv.URL},
			{AccountID: 802, GroupID: 80, Name: "g-2", Platform: "openai", AccountType: "apikey", Status: "active", Schedulable: true, BaseURLDisplay: upstreamSrv.URL},
		},
		creds: map[int64]*sub2.LiveCredential{
			801: {AccountID: 801, AccountType: "apikey", Platform: "openai", Status: "active", Schedulable: true, BaseURL: upstreamSrv.URL, APIKey: "sk-1"},
			802: {AccountID: 802, AccountType: "apikey", Platform: "openai", Status: "active", Schedulable: true, BaseURL: upstreamSrv.URL, APIKey: "sk-2"},
		},
	}
	syncSvc := NewSyncService(gdb, cipher, fakeReader)
	_, err = syncSvc.SyncSource(context.Background(), src.ID)
	require.NoError(t, err)
	require.NoError(t, gdb.Model(&model.ChannelConfig{}).Where("sub2_group_id = ?", 80).Update("probe_enabled", true).Error)
	require.NoError(t, gdb.Model(&model.Sub2GroupPolicy{}).Where("sub2_group_id = ?", 80).Updates(map[string]any{
		"schedule_mode":     "window",
		"window_start":      "09:00",
		"window_end":        "23:00",
		"candy_pacing_mode": "all",
		"panda_sample_mode": "all",
	}).Error)

	loc := time.FixedZone("CST", 8*3600)
	runner := NewProbeRunner(gdb, cipher, fakeReader, probe.NewOpenAIClient(5*time.Second), nil, nil, 2)

	// Subcase A: Config changes from panda_sample_mode=all to rotate AFTER jobs are queued -> worker MUST abort queued jobs (0 upstream calls)!
	schedA := NewScheduler(gdb, runner, syncSvc, loc, 1, 30)
	t2259 := time.Date(2026, 12, 28, 22, 59, 50, 0, loc).UTC()
	schedA.nowFunc = func() time.Time { return t2259 }
	schedA.evaluateDueProbes(context.Background(), t2259)
	require.Equal(t, 2, len(schedA.jobs))

	require.NoError(t, gdb.Model(&model.Sub2GroupPolicy{}).Where("sub2_group_id = ?", 80).Update("panda_sample_mode", "rotate").Error)
	for len(schedA.jobs) > 0 {
		job := <-schedA.jobs
		schedA.runJobSafely(context.Background(), 1, job)
	}
	assert.Equal(t, int32(0), upstreamHits.Load(), "queued jobs must abort after panda_sample_mode changed")

	// Subcase B: Clock exits window (23:01 CST) AFTER jobs are queued -> worker MUST abort queued jobs (0 upstream calls)!
	require.NoError(t, gdb.Model(&model.Sub2GroupPolicy{}).Where("sub2_group_id = ?", 80).Updates(map[string]any{
		"last_candy_scheduled_at": nil,
		"last_panda_scheduled_at": nil,
	}).Error)
	schedB := NewScheduler(gdb, runner, syncSvc, loc, 1, 30)
	schedB.nowFunc = func() time.Time { return t2259 }
	schedB.evaluateDueProbes(context.Background(), t2259)
	require.Equal(t, 2, len(schedB.jobs))

	t2301 := time.Date(2026, 12, 28, 23, 1, 0, 0, loc).UTC()
	schedB.nowFunc = func() time.Time { return t2301 }
	for len(schedB.jobs) > 0 {
		job := <-schedB.jobs
		schedB.runJobSafely(context.Background(), 1, job)
	}
	assert.Equal(t, int32(0), upstreamHits.Load(), "queued jobs must abort once clock passes window_end")

	// Subcase C: fixed_times deferred entry expires strictly after the 3-minute slot grace window!
	require.NoError(t, gdb.Model(&model.Sub2GroupPolicy{}).Where("sub2_group_id = ?", 80).Updates(map[string]any{
		"schedule_mode":           "fixed_times",
		"fixed_times_json":        `["14:00"]`,
		"last_candy_scheduled_at": nil,
		"last_panda_scheduled_at": nil,
	}).Error)
	schedC := NewScheduler(gdb, runner, syncSvc, loc, 1, 30)
	schedC.jobs = make(chan probeJob, 1) // force 2nd channel into deferredCycle
	t1400 := time.Date(2026, 12, 28, 14, 0, 30, 0, loc).UTC()
	schedC.nowFunc = func() time.Time { return t1400 }
	schedC.evaluateDueProbes(context.Background(), t1400)
	require.Equal(t, 1, len(schedC.jobs))
	j := <-schedC.jobs
	schedC.releaseQueuedSuites(j.ChannelID, j.Suites)

	// At 14:03:05 (past 3-minute slot grace window): deferred entry MUST expire and NOT enqueue!
	t1403 := time.Date(2026, 12, 28, 14, 3, 5, 0, loc).UTC()
	schedC.nowFunc = func() time.Time { return t1403 }
	schedC.evaluateDueProbes(context.Background(), t1403)
	assert.Equal(t, 0, len(schedC.jobs), "fixed_times deferred cycle must expire after 3-minute slot grace window")

	// Subcase D: Worker passes initial scheduler guard, blocks on runner.sem, and while waiting the clock passes
	// the 3-minute fixed_times deadline -> RunChannelProbeWithGuard MUST re-verify and abort with 0 upstream calls!
	require.NoError(t, gdb.Model(&model.Sub2GroupPolicy{}).Where("sub2_group_id = ?", 80).Updates(map[string]any{
		"last_candy_scheduled_at": nil,
		"last_panda_scheduled_at": nil,
	}).Error)
	runnerD := NewProbeRunner(gdb, cipher, fakeReader, probe.NewOpenAIClient(5*time.Second), nil, nil, 1)
	schedD := NewScheduler(gdb, runnerD, syncSvc, loc, 1, 30)
	var fakeNowD atomic.Value
	fakeNowD.Store(t1400)
	schedD.nowFunc = func() time.Time { return fakeNowD.Load().(time.Time) }
	schedD.evaluateDueProbes(context.Background(), t1400)
	require.GreaterOrEqual(t, len(schedD.jobs), 1)
	jobD := <-schedD.jobs

	// Saturate runnerD.sem so runJobSafely passes scheduler.go's initial isJobStillAuthorized and blocks on runnerD.sem
	runnerD.sem <- struct{}{}
	doneD := make(chan struct{})
	go func() {
		defer close(doneD)
		schedD.runJobSafely(context.Background(), 1, jobD)
	}()
	time.Sleep(25 * time.Millisecond)
	// Advance clock past 14:03:00 while job is blocked waiting on runnerD.sem, then release semaphore
	fakeNowD.Store(t1403)
	<-runnerD.sem
	<-doneD
	assert.Equal(t, int32(0), upstreamHits.Load(), "probe blocked on runner.sem past fixed_times grace window must abort before upstream spend")

	// Subcase E: Re-enqueuing a deferred job MUST preserve original ExpiresAt (never extend deadline!)
	require.NoError(t, gdb.Model(&model.Sub2GroupPolicy{}).Where("sub2_group_id = ?", 80).Updates(map[string]any{
		"schedule_mode":           "interval",
		"interval_minutes":        60,
		"panda_interval_minutes":  120,
		"last_candy_scheduled_at": nil,
		"last_panda_scheduled_at": nil,
	}).Error)
	schedE := NewScheduler(gdb, runner, syncSvc, loc, 1, 30)
	schedE.jobs = make(chan probeJob, 1)
	tOrig := time.Date(2026, 12, 28, 14, 0, 30, 0, loc).UTC()
	schedE.nowFunc = func() time.Time { return tOrig }
	schedE.evaluateDueProbes(context.Background(), tOrig)
	require.Equal(t, 1, len(schedE.jobs))
	firstJ := <-schedE.jobs
	schedE.releaseQueuedSuites(firstJ.ChannelID, firstJ.Suites)

	// Drain deferred 2nd channel at 14:09:30 -> guard expiration MUST remain 14:10:30 (NOT 14:19:30!)
	tDrain := time.Date(2026, 12, 28, 14, 9, 30, 0, loc).UTC()
	schedE.nowFunc = func() time.Time { return tDrain }
	schedE.evaluateDueProbes(context.Background(), tDrain)
	require.Equal(t, 1, len(schedE.jobs))
	deferredJ := <-schedE.jobs
	origExp := tOrig.Add(10 * time.Minute)
	assert.True(t, deferredJ.Guard.SuiteExpiresAt["candy"].Equal(origExp), "deferred job must preserve original 14:10:30 deadline")

	// Clock crosses 14:11:00 -> running deferredJ must abort with 0 upstream calls!
	schedE.nowFunc = func() time.Time { return time.Date(2026, 12, 28, 14, 11, 0, 0, loc).UTC() }
	schedE.runJobSafely(context.Background(), 1, deferredJ)
	assert.Equal(t, int32(0), upstreamHits.Load(), "deferred job past original 14:10:30 deadline must abort")

	// Subcase F: Clock crossing deadline DURING DB lookup in isJobStillAuthorized MUST still fail closed!
	var callNum atomic.Int32
	schedE.nowFunc = func() time.Time {
		if callNum.Add(1) == 1 {
			return origExp.Add(-100 * time.Millisecond) // before DB query: not yet expired
		}
		return origExp.Add(100 * time.Millisecond) // after DB query: now expired
	}
	assert.False(t, schedE.isJobStillAuthorized(context.Background(), deferredJ.Guard, "candy"),
		"isJobStillAuthorized must re-check clock after DB queries")

	// Subcase G: In a combined [candy, panda] job where Candy's 5m deadline expired at minute 6
	// while Panda's 10m deadline is still valid, Candy MUST be skipped and Panda MUST still execute (1 upstream call)!
	require.NoError(t, gdb.Model(&model.Sub2GroupPolicy{}).Where("sub2_group_id = ?", 80).Updates(map[string]any{
		"schedule_mode":           "interval",
		"interval_minutes":        5,
		"panda_interval_minutes":  120,
		"panda_sample_mode":       "rotate",
		"last_candy_scheduled_at": nil,
		"last_panda_scheduled_at": nil,
	}).Error)
	schedG := NewScheduler(gdb, runner, syncSvc, loc, 1, 30)
	tStartG := time.Date(2026, 12, 28, 15, 0, 0, 0, loc).UTC()
	schedG.nowFunc = func() time.Time { return tStartG }
	schedG.evaluateDueProbes(context.Background(), tStartG)
	var combinedJob *probeJob
	for len(schedG.jobs) > 0 {
		j := <-schedG.jobs
		if len(j.Suites) == 2 {
			cp := j
			combinedJob = &cp
		} else {
			schedG.releaseQueuedSuites(j.ChannelID, j.Suites)
		}
	}
	require.NotNil(t, combinedJob, "expected a combined [candy, panda] job")
	// Advance clock to +6m: Candy (5m deadline) is expired, Panda (10m deadline) is still valid!
	schedG.nowFunc = func() time.Time { return tStartG.Add(6 * time.Minute) }
	schedG.runJobSafely(context.Background(), 1, *combinedJob)
	assert.Equal(t, int32(1), upstreamHits.Load(), "expired Candy must NOT discard still-valid Panda in a combined job")
	var pandaRunsG int64
	gdb.Model(&model.ProbeRun{}).Where("channel_id = ? AND suite = ?", combinedJob.ChannelID, "panda").Count(&pandaRunsG)
	assert.Equal(t, int64(1), pandaRunsG)
}

func TestSyncMarksDeletedGroupsAndChannelsAsRemoved(t *testing.T) {
	gdb, err := db.Open(&config.Config{
		DatabaseDriver: "sqlite",
		DatabaseDSN:    ":memory:",
	})
	require.NoError(t, err)
	cipher := crypto.NewCipher("unit-test-key-32-bytes-minimum!!")
	encDSN, err := cipher.Encrypt("postgres://sub2_ro:secret@sub2api-postgres:5432/sub2api")
	require.NoError(t, err)

	src := model.Sub2Source{Name: "s1", BaseURL: "http://sub2", ReadonlyPGDSNEnc: encDSN, Enabled: true}
	require.NoError(t, gdb.Create(&src).Error)

	fakeReader := &fakeSub2Reader{
		groups: []sub2.GroupMeta{
			{ID: 1, Name: "group-active", Platform: "openai", Status: "active"},
			{ID: 2, Name: "group-inactive", Platform: "openai", Status: "inactive"},
		},
		accounts: []sub2.AccountMeta{
			{AccountID: 10, GroupID: 1, Name: "acc-keep", Platform: "openai", AccountType: "apikey", Status: "active", Schedulable: true},
			{AccountID: 11, GroupID: 1, Name: "acc-del", Platform: "openai", AccountType: "apikey", Status: "active", Schedulable: true},
		},
	}

	syncSvc := NewSyncService(gdb, cipher, fakeReader)
	_, err = syncSvc.SyncSource(context.Background(), src.ID)
	require.NoError(t, err)

	var p1, p2 model.Sub2GroupPolicy
	require.NoError(t, gdb.Where("sub2_group_id = ?", 1).First(&p1).Error)
	require.NoError(t, gdb.Where("sub2_group_id = ?", 2).First(&p2).Error)
	assert.Equal(t, "active", p1.Sub2Status)
	assert.True(t, p1.Enabled)
	assert.Equal(t, "inactive", p2.Sub2Status)
	assert.False(t, p2.Enabled)

	// Now simulate deleting group 2 and account 11 in sub2api.
	fakeReader.groups = []sub2.GroupMeta{
		{ID: 1, Name: "group-active", Platform: "openai", Status: "active"},
	}
	fakeReader.accounts = []sub2.AccountMeta{
		{AccountID: 10, GroupID: 1, Name: "acc-keep", Platform: "openai", AccountType: "apikey", Status: "active", Schedulable: true},
	}
	_, err = syncSvc.SyncSource(context.Background(), src.ID)
	require.NoError(t, err)

	require.NoError(t, gdb.Where("sub2_group_id = ?", 2).First(&p2).Error)
	assert.Equal(t, "removed", p2.Sub2Status)
	assert.False(t, p2.Enabled)

	var chDel model.ChannelConfig
	require.NoError(t, gdb.Where("sub2_account_id = ?", 11).First(&chDel).Error)
	assert.Equal(t, "removed", chDel.Sub2Status)
	assert.False(t, chDel.Sub2Schedulable)
	assert.Contains(t, ChannelSkipReason(p1, chDel), "删除或移出")
}

func TestSelectSVGPromptSelectionModes(t *testing.T) {
	gdb, err := db.Open(&config.Config{
		DatabaseDriver: "sqlite",
		DatabaseDSN:    ":memory:",
	})
	require.NoError(t, err)

	// Replace seeded defaults with 3 deterministic prompts (1 disabled)
	require.NoError(t, gdb.Where("1 = 1").Delete(&model.SVGPrompt{}).Error)
	p1 := model.SVGPrompt{Title: "P1", Content: "prompt-1", Enabled: true, SortOrder: 10}
	p2 := model.SVGPrompt{Title: "P2", Content: "prompt-2", Enabled: false, SortOrder: 20}
	p3 := model.SVGPrompt{Title: "P3", Content: "prompt-3", Enabled: true, SortOrder: 30}
	p4 := model.SVGPrompt{Title: "P4", Content: "prompt-4", Enabled: true, SortOrder: 40}
	require.NoError(t, gdb.Create(&p1).Error)
	require.NoError(t, gdb.Create(&p2).Error)
	require.NoError(t, gdb.Create(&p3).Error)
	require.NoError(t, gdb.Create(&p4).Error)

	runner := NewProbeRunner(gdb, nil, nil, nil, nil, nil, 2)

	// 1. Fixed mode
	require.NoError(t, gdb.Model(&model.SVGPromptConfig{}).Where("1 = 1").Updates(map[string]any{
		"selection_mode":  "fixed",
		"fixed_prompt_id": p3.ID,
	}).Error)
	for i := 0; i < 4; i++ {
		spec, selErr := runner.selectSVGPrompt(context.Background(), 0, 0)
		require.NoError(t, selErr)
		assert.Equal(t, "prompt-3", spec.Prompt)
	}

	// 2. Sequential mode (skips disabled p2, cycles p1 -> p3 -> p4 -> p1)
	require.NoError(t, gdb.Model(&model.SVGPromptConfig{}).Where("1 = 1").Updates(map[string]any{
		"selection_mode":    "sequential",
		"sequential_cursor": 0,
	}).Error)
	gotSeq := make([]string, 0, 4)
	for i := 0; i < 4; i++ {
		spec, selErr := runner.selectSVGPrompt(context.Background(), 0, 0)
		require.NoError(t, selErr)
		gotSeq = append(gotSeq, spec.Prompt)
	}
	assert.Equal(t, []string{"prompt-1", "prompt-3", "prompt-4", "prompt-1"}, gotSeq)

	// 2b. Explicit prompt ID override bypasses global mode and does NOT advance sequential_cursor
	var cfgBefore model.SVGPromptConfig
	require.NoError(t, gdb.Order("id ASC").First(&cfgBefore).Error)
	explicitSpec, selErr := runner.selectSVGPrompt(context.Background(), p4.ID, 0)
	require.NoError(t, selErr)
	assert.Equal(t, p4.ID, explicitSpec.PromptID)
	assert.Equal(t, "prompt-4", explicitSpec.Prompt)
	var cfgAfter model.SVGPromptConfig
	require.NoError(t, gdb.Order("id ASC").First(&cfgAfter).Error)
	assert.Equal(t, cfgBefore.SequentialCursor, cfgAfter.SequentialCursor)

	// 2c. Exclude prompt ID picks a different enabled prompt without advancing sequential_cursor
	for i := 0; i < 6; i++ {
		altSpec, altErr := runner.selectSVGPrompt(context.Background(), 0, p1.ID)
		require.NoError(t, altErr)
		assert.NotEqual(t, p1.ID, altSpec.PromptID)
	}
	var cfgAfterExclude model.SVGPromptConfig
	require.NoError(t, gdb.Order("id ASC").First(&cfgAfterExclude).Error)
	assert.Equal(t, cfgBefore.SequentialCursor, cfgAfterExclude.SequentialCursor)

	// Explicit disabled or missing prompt ID fails fast with ErrProbeSkipped
	_, selErr = runner.selectSVGPrompt(context.Background(), p2.ID, 0)
	require.ErrorIs(t, selErr, ErrProbeSkipped)
	_, selErr = runner.selectSVGPrompt(context.Background(), 999999, 0)
	require.ErrorIs(t, selErr, ErrProbeSkipped)

	// 3. Random subset mode (only p1 and p4)
	subsetJSON, _ := json.Marshal([]uint{p1.ID, p2.ID, p4.ID})
	require.NoError(t, gdb.Model(&model.SVGPromptConfig{}).Where("1 = 1").Updates(map[string]any{
		"selection_mode":           "random_subset",
		"selected_prompt_ids_json": string(subsetJSON),
	}).Error)
	for i := 0; i < 12; i++ {
		spec, selErr := runner.selectSVGPrompt(context.Background(), 0, 0)
		require.NoError(t, selErr)
		assert.Contains(t, []string{"prompt-1", "prompt-4"}, spec.Prompt)
	}

	// 4. All disabled -> ErrProbeSkipped (0 spend)
	require.NoError(t, gdb.Model(&model.SVGPrompt{}).Where("1 = 1").Update("enabled", false).Error)
	_, selErr = runner.selectSVGPrompt(context.Background(), 0, 0)
	require.ErrorIs(t, selErr, ErrProbeSkipped)
}

func TestSchedulerCandyStaggeredPacingAndFallback(t *testing.T) {
	gdb, err := db.Open(&config.Config{
		DatabaseDriver: "sqlite",
		DatabaseDSN:    ":memory:",
	})
	require.NoError(t, err)
	cipher := crypto.NewCipher("unit-test-key-32-bytes-minimum!!")
	encDSN, err := cipher.Encrypt("postgres://sub2_ro:secret@sub2api-postgres:5432/sub2api")
	require.NoError(t, err)

	src := model.Sub2Source{Name: "s-stagger", BaseURL: "http://sub2", ReadonlyPGDSNEnc: encDSN, Enabled: true}
	require.NoError(t, gdb.Create(&src).Error)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model":  "gpt-6.3-astra",
			"status": "completed",
			"output": []map[string]any{{"type": "message", "content": []map[string]any{{"type": "output_text", "text": `{"chen":10,"zhou":10,"lu":10,"total":30}`}}}},
			"usage":  map[string]any{"input_tokens": 100, "output_tokens": 80, "output_tokens_details": map[string]any{"reasoning_tokens": 120}},
		})
	}))
	defer srv.Close()

	cooldown := time.Now().UTC().Add(30 * time.Minute)
	fakeReader := &fakeSub2Reader{
		groups: []sub2.GroupMeta{{ID: 91, Name: "stagger-grp", Platform: "openai", Status: "active"}},
		accounts: []sub2.AccountMeta{
			{AccountID: 901, GroupID: 91, Name: "ch-1", Platform: "openai", AccountType: "apikey", Status: "active", Schedulable: true},
			{AccountID: 902, GroupID: 91, Name: "ch-2", Platform: "openai", AccountType: "apikey", Status: "active", Schedulable: true},
			{AccountID: 903, GroupID: 91, Name: "ch-3", Platform: "openai", AccountType: "apikey", Status: "active", Schedulable: true},
			{AccountID: 904, GroupID: 91, Name: "ch-4", Platform: "openai", AccountType: "apikey", Status: "active", Schedulable: true},
		},
		creds: map[int64]*sub2.LiveCredential{
			901: {AccountID: 901, Platform: "openai", AccountType: "apikey", Status: "active", Schedulable: true, BaseURL: srv.URL, APIKey: "sk-1"},
			902: {AccountID: 902, Platform: "openai", AccountType: "apikey", Status: "active", Schedulable: true, BaseURL: srv.URL, APIKey: "sk-2", RateLimitResetAt: &cooldown}, // live-skipped -> fallback to ch-3
			903: {AccountID: 903, Platform: "openai", AccountType: "apikey", Status: "active", Schedulable: true, BaseURL: srv.URL, APIKey: "sk-3"},
			904: {AccountID: 904, Platform: "openai", AccountType: "apikey", Status: "active", Schedulable: true, BaseURL: srv.URL, APIKey: "sk-4"},
		},
	}

	syncSvc := NewSyncService(gdb, cipher, fakeReader)
	_, err = syncSvc.SyncSource(context.Background(), src.ID)
	require.NoError(t, err)
	require.NoError(t, gdb.Model(&model.ChannelConfig{}).Where("sub2_group_id = ?", 91).Update("probe_enabled", true).Error)
	require.NoError(t, gdb.Model(&model.Sub2GroupPolicy{}).Where("sub2_group_id = ?", 91).Updates(map[string]any{
		"schedule_mode":      "window",
		"window_start":       "09:00",
		"window_end":         "23:00",
		"interval_minutes":   60,
		"candy_pacing_mode":  "stagger",
		"enable_panda_probe": false,
	}).Error)

	loc := time.FixedZone("CST", 8*3600)
	runner := NewProbeRunner(gdb, cipher, fakeReader, probe.NewOpenAIClient(5*time.Second), nil, nil, 2)
	sched := NewScheduler(gdb, runner, syncSvc, loc, 1, 30)

	// 4 channels over 60m -> pace = 15m!
	// Tick 1 at 10:00 -> fires ONLY 1 channel (ch-1)
	t0 := time.Date(2026, 12, 28, 10, 0, 0, 0, loc).UTC()
	sched.nowFunc = func() time.Time { return t0 }
	sched.evaluateDueProbes(context.Background(), t0)
	require.Equal(t, 1, len(sched.jobs), "stagger mode must enqueue only 1 channel per paced tick")
	j1 := <-sched.jobs
	assert.Len(t, j1.CandyFallbacks, 3)
	sched.runJobSafely(context.Background(), 1, j1)

	// Tick at 10:10 (+10m < 15m pace) -> must NOT fire yet!
	t10 := t0.Add(10 * time.Minute)
	sched.nowFunc = func() time.Time { return t10 }
	sched.evaluateDueProbes(context.Background(), t10)
	assert.Equal(t, 0, len(sched.jobs), "must wait for 15m stagger pace before next channel")

	// Tick at 10:15 (+15m) -> picks ch-2, which is in 429 cooldown -> falls back to ch-3 automatically!
	t15 := t0.Add(15 * time.Minute)
	sched.nowFunc = func() time.Time { return t15 }
	sched.evaluateDueProbes(context.Background(), t15)
	require.Equal(t, 1, len(sched.jobs))
	j2 := <-sched.jobs
	sched.runJobSafely(context.Background(), 1, j2)

	var runs []model.ProbeRun
	require.NoError(t, gdb.Order("id ASC").Find(&runs).Error)
	require.Len(t, runs, 2)
	assert.Equal(t, int64(901), runs[0].Sub2AccountID)
	assert.Equal(t, int64(903), runs[1].Sub2AccountID, "live-skipped ch-2 must fall back to ch-3")
}

func TestAggregatorRollupSimultaneousBurstAndPreserveStaggeredDots(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	line := model.VirtualLine{HealthyWeightThreshold: 0.70, HealthyScoreThreshold: 85}
	base := time.Date(2026, 12, 28, 19, 0, 0, 0, loc).UTC()

	// 8 simultaneous runs at 19:00:00..19:00:14 (7 pass, 1 degraded), followed by 2 staggered runs at 19:08 and 19:16
	runs := []model.ProbeRun{
		{RunUID: "r1", Suite: "candy", Verdict: "pass", TotalScore: 95, ReasoningTokens: 80, CreatedAt: base},
		{RunUID: "r2", Suite: "candy", Verdict: "pass", TotalScore: 95, ReasoningTokens: 80, CreatedAt: base.Add(2 * time.Second)},
		{RunUID: "r3", Suite: "candy", Verdict: "pass", TotalScore: 95, ReasoningTokens: 80, CreatedAt: base.Add(4 * time.Second)},
		{RunUID: "r4", Suite: "candy", Verdict: "pass", TotalScore: 95, ReasoningTokens: 80, CreatedAt: base.Add(6 * time.Second)},
		{RunUID: "r5", Suite: "candy", Verdict: "pass", TotalScore: 95, ReasoningTokens: 80, CreatedAt: base.Add(8 * time.Second)},
		{RunUID: "r6", Suite: "candy", Verdict: "pass", TotalScore: 95, ReasoningTokens: 80, CreatedAt: base.Add(10 * time.Second)},
		{RunUID: "r7", Suite: "candy", Verdict: "pass", TotalScore: 95, ReasoningTokens: 80, CreatedAt: base.Add(12 * time.Second)},
		{RunUID: "r8", Suite: "candy", Verdict: "degraded", TotalScore: 40, ReasoningTokens: 10, CreatedAt: base.Add(14 * time.Second)},
		// Staggered runs (> 3m apart) must stay separate dots
		{RunUID: "r9", Suite: "candy", Verdict: "pass", TotalScore: 100, ReasoningTokens: 90, CreatedAt: base.Add(8 * time.Minute)},
		{RunUID: "r10", Suite: "candy", Verdict: "pass", TotalScore: 92, ReasoningTokens: 85, CreatedAt: base.Add(16 * time.Minute)},
	}

	timeline, passCnt := rollupSuiteTimeline(runs, loc, nil, line, 30)
	require.Len(t, timeline, 3, "8 simultaneous runs must roll up into 1 dot + 2 staggered runs = 3 dots")
	assert.Equal(t, 3, passCnt)
	assert.Equal(t, "19:00", timeline[0].TimeLabel)
	assert.Equal(t, "pass", timeline[0].Status)
	assert.Contains(t, timeline[0].Summary, "同批次多节点并发汇总 · 通过率 88%")
	assert.NotContains(t, timeline[0].Summary, "8 个上游", "public summary must not disclose exact upstream channel counts")
	assert.NotContains(t, timeline[0].Summary, "7/8", "public summary must not disclose exact upstream counts")
	assert.Equal(t, "19:08", timeline[1].TimeLabel)
	assert.Equal(t, "19:16", timeline[2].TimeLabel)

	trend := rollupTrendPoints(runs, loc, 24)
	require.Len(t, trend, 3, "trend chart must collapse simultaneous burst into 1 averaged point")
	assert.Equal(t, "19:00", trend[0].Time)
	assert.Equal(t, 88.1, trend[0].Score)
	assert.Equal(t, "19:08", trend[1].Time)
	assert.Equal(t, "19:16", trend[2].Time)
}

func TestRunnerPersistsPandaRecordEvenWhenContextCanceledMidStream(t *testing.T) {
	gdb, err := db.Open(&config.Config{
		DatabaseDriver: "sqlite",
		DatabaseDSN:    ":memory:",
	})
	require.NoError(t, err)
	cipher := crypto.NewCipher("unit-test-key-32-bytes-minimum!!")
	encDSN, err := cipher.Encrypt("postgres://sub2_ro:secret@sub2api-postgres:5432/sub2api")
	require.NoError(t, err)

	src := model.Sub2Source{Name: "s-cancel", BaseURL: "http://sub2", ReadonlyPGDSNEnc: encDSN, Enabled: true}
	require.NoError(t, gdb.Create(&src).Error)

	started := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		_, _ = w.Write([]byte("event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"model\":\"gpt-6.3-astra\"}}\n\n"))
		_, _ = w.Write([]byte("event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"<svg viewBox=\\\"0 0 800 500\\\">\"}\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
		close(started)
		<-r.Context().Done()
	}))
	defer srv.Close()

	fakeReader := &fakeSub2Reader{
		groups:   []sub2.GroupMeta{{ID: 95, Name: "cancel-grp", Platform: "openai", Status: "active"}},
		accounts: []sub2.AccountMeta{{AccountID: 951, GroupID: 95, Name: "ch-cancel", Platform: "openai", AccountType: "apikey", Status: "active", Schedulable: true}},
		creds: map[int64]*sub2.LiveCredential{
			951: {AccountID: 951, Platform: "openai", AccountType: "apikey", Status: "active", Schedulable: true, BaseURL: srv.URL, APIKey: "sk-cancel"},
		},
	}

	syncSvc := NewSyncService(gdb, cipher, fakeReader)
	_, err = syncSvc.SyncSource(context.Background(), src.ID)
	require.NoError(t, err)
	require.NoError(t, gdb.Model(&model.ChannelConfig{}).Where("sub2_group_id = ?", 95).Update("probe_enabled", true).Error)

	var ch model.ChannelConfig
	require.NoError(t, gdb.Where("sub2_group_id = ?", 95).First(&ch).Error)

	runner := NewProbeRunner(gdb, cipher, fakeReader, probe.NewOpenAIClient(5*time.Second), nil, nil, 2)
	callCtx, cancel := context.WithCancel(context.Background())
	go func() {
		<-started
		time.Sleep(25 * time.Millisecond)
		cancel()
	}()

	run, runErr := runner.RunChannelProbe(callCtx, ch.ID, "panda", true)
	require.NoError(t, runErr, "canceled upstream call must still persist infra_error run cleanly")
	require.NotNil(t, run)
	assert.Equal(t, "infra_error", run.Verdict)
	assert.Contains(t, run.ErrorMessage, "context canceled")

	var art model.ProbeArtifact
	require.NoError(t, gdb.Where("run_uid = ?", run.RunUID).First(&art).Error)
	assert.NotEmpty(t, art.Prompt)
	assert.Contains(t, art.RawOutput, `<svg viewBox="0 0 800 500">`)
}

func TestSchedulerCrossGroupPhaseSpreadAndClampedCoverage(t *testing.T) {
	gdb, err := db.Open(&config.Config{DatabaseDriver: "sqlite", DatabaseDSN: ":memory:"})
	require.NoError(t, err)
	cipher := crypto.NewCipher("unit-test-key-32-bytes-minimum!!")
	encDSN, err := cipher.Encrypt("postgres://sub2_ro:secret@sub2api-postgres:5432/sub2api")
	require.NoError(t, err)

	src := model.Sub2Source{Name: "spread-src", ReadonlyPGDSNEnc: encDSN, Enabled: true}
	require.NoError(t, gdb.Create(&src).Error)

	// Create 20 groups with identical default schedules to verify deterministic cross-group phase spreading (TEST-01).
	for g := 1; g <= 20; g++ {
		p := model.Sub2GroupPolicy{
			SourceID: src.ID, Sub2GroupID: int64(100 + g), GroupName: fmt.Sprintf("grp-%d", g), DisplayAlias: fmt.Sprintf("G-%d", g),
			Platform: "openai", Sub2Status: "active", TargetModel: "gpt-6.3-astra", APIMode: "responses", ReasoningEffort: "high",
			MinReasoningTokens: 80, ScheduleMode: "window", IntervalMinutes: 60, WindowStart: "09:00", WindowEnd: "23:00",
			FixedTimesJSON: "[]", CandyPacingMode: "stagger", EnablePandaProbe: false, PandaIntervalMinutes: 120,
			PandaSampleMode: "rotate", OnlyAPIKey: true, OnlySchedulable: true, NewChannelPolicy: "manual",
			ExcludeKeywordsJSON: "[]", NewAPIChannelIDsJSON: "[]", Enabled: true,
		}
		require.NoError(t, gdb.Create(&p).Error)
		ch := model.ChannelConfig{
			SourceID: src.ID, Sub2GroupID: p.Sub2GroupID, Sub2AccountID: int64(1000 + g), Name: fmt.Sprintf("ch-%d", g),
			AccountType: "apikey", BaseURLDisplay: "https://api.example.com", ProxyLabel: "直连",
			Sub2Status: "active", Sub2Schedulable: true, Weight: 50, ProbeEnabled: true, LastStatus: "pending", RedFlagsJSON: "[]",
		}
		require.NoError(t, gdb.Create(&ch).Error)
	}

	runner := NewProbeRunner(gdb, cipher, nil, probe.NewOpenAIClient(5*time.Second), nil, nil, 4)
	loc := time.FixedZone("CST", 8*3600)
	sched := NewScheduler(gdb, runner, nil, loc, 4, 30)
	sched.Configure(SchedulerOptions{GroupSpreadWindow: 60 * time.Second})

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		sched.Wait()
	})

	t0 := time.Date(2026, 12, 28, 9, 0, 0, 0, loc).UTC()
	sched.nowFunc = func() time.Time { return t0 }
	sched.evaluateDueProbes(ctx, t0)

	sched.qMu.Lock()
	delayedCount := len(sched.delayed)
	distinctDelays := make(map[time.Duration]bool)
	for _, item := range sched.delayed {
		d := item.notBefore.Sub(t0)
		assert.Greater(t, d, time.Duration(0))
		assert.Less(t, d, 60*time.Second)
		distinctDelays[d] = true
	}
	sched.qMu.Unlock()

	assert.GreaterOrEqual(t, delayedCount, 18, "cross-group phase spread should place nearly all 20 groups into delayed heap")
	assert.GreaterOrEqual(t, len(distinctDelays), 10, "groups must spread across multiple distinct launch offsets")

	// TEST-03: 30m interval with 60 channels -> 1m floor clamps pace, estimated cycle = 60m.
	pol60 := model.Sub2GroupPolicy{ScheduleMode: "interval", IntervalMinutes: 30, CandyPacingMode: "stagger"}
	pace, estMin, clamped := CandyScheduleStats(pol60, 60)
	assert.Equal(t, time.Minute, pace)
	assert.True(t, clamped)
	assert.Equal(t, 60, estMin)
}

func TestRunnerAccountLockBeforeSemaphorePreventsQueuedDoubleSpend(t *testing.T) {
	gdb, err := db.Open(&config.Config{DatabaseDriver: "sqlite", DatabaseDSN: ":memory:"})
	require.NoError(t, err)
	cipher := crypto.NewCipher("unit-test-key-32-bytes-minimum!!")
	encDSN, err := cipher.Encrypt("postgres://sub2_ro:secret@sub2api-postgres:5432/sub2api")
	require.NoError(t, err)

	var hits atomic.Int32
	entered := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if hits.Add(1) == 1 {
			close(entered)
			<-release
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "gpt-6.3-astra", "status": "completed",
			"output_text": `{"lin":1,"su":1,"gu":1,"total":3}`,
			"usage":       map[string]any{"input_tokens": 50, "output_tokens": 50, "output_tokens_details": map[string]any{"reasoning_tokens": 100}},
		})
	}))
	defer srv.Close()

	src := model.Sub2Source{Name: "lock-src", ReadonlyPGDSNEnc: encDSN, Enabled: true}
	require.NoError(t, gdb.Create(&src).Error)
	fakeReader := &fakeSub2Reader{
		groups:   []sub2.GroupMeta{{ID: 120, Name: "g-lock", Platform: "openai", Status: "active"}},
		accounts: []sub2.AccountMeta{{AccountID: 1201, GroupID: 120, Name: "acc-1", Platform: "openai", AccountType: "apikey", Status: "active", Schedulable: true}},
		creds: map[int64]*sub2.LiveCredential{
			1201: {AccountID: 1201, AccountType: "apikey", Platform: "openai", Status: "active", Schedulable: true, BaseURL: srv.URL, APIKey: "sk-lock-secret-123456"},
		},
	}
	syncSvc := NewSyncService(gdb, cipher, fakeReader)
	_, err = syncSvc.SyncSource(context.Background(), src.ID)
	require.NoError(t, err)
	require.NoError(t, gdb.Model(&model.ChannelConfig{}).Where("sub2_account_id = ?", 1201).Update("probe_enabled", true).Error)
	var ch model.ChannelConfig
	require.NoError(t, gdb.Where("sub2_account_id = ?", 1201).First(&ch).Error)

	// Worker concurrency = 1 (TEST-05): second concurrent call for same channel MUST fail fast with ErrProbeInFlight!
	runner := NewProbeRunner(gdb, cipher, fakeReader, probe.NewOpenAIClient(5*time.Second), nil, nil, 1)

	done1 := make(chan error, 1)
	go func() {
		_, e := runner.RunChannelProbe(context.Background(), ch.ID, "candy", true)
		done1 <- e
	}()
	<-entered

	_, err2 := runner.RunChannelProbe(context.Background(), ch.ID, "candy", true)
	require.ErrorIs(t, err2, ErrProbeInFlight, "duplicate probe while worker=1 is busy must fail fast instead of queueing a second paid call")

	close(release)
	require.NoError(t, <-done1)
	assert.Equal(t, int32(1), hits.Load(), "must incur at most 1 upstream call")
}

func TestSchedulerCycleAwareDedupDoesNotMaskNewCycle(t *testing.T) {
	gdb, err := db.Open(&config.Config{DatabaseDriver: "sqlite", DatabaseDSN: ":memory:"})
	require.NoError(t, err)
	runner := NewProbeRunner(gdb, nil, nil, probe.NewOpenAIClient(5*time.Second), nil, nil, 1)
	sched := NewScheduler(gdb, runner, nil, time.UTC, 1, 30)

	// Simulate an old cycle still sitting in queued for channel 1:candy.
	sched.qMu.Lock()
	sched.queued["1:candy"] = struct{}{}
	sched.queuedCycle["1:candy"] = "cycle-old"
	sched.qMu.Unlock()

	// New cycle "cycle-new" MUST NOT be counted as enqueued (P1-02 / TEST-07)!
	cOK, _ := sched.tryEnqueueSuitesScheduled(context.Background(), 1, 10, map[string]string{"candy": "cycle-new"}, []string{"candy"}, nil, nil, nil, time.Time{})
	assert.False(t, cOK, "old cycle in queue must not falsely mark new cycle as enqueued")

	// Re-checking the SAME cycle "cycle-old" IS treated as already accepted.
	cSame, _ := sched.tryEnqueueSuitesScheduled(context.Background(), 1, 10, map[string]string{"candy": "cycle-old"}, []string{"candy"}, nil, nil, nil, time.Time{})
	assert.True(t, cSame, "same cycle already queued should be recognized as accepted")
}

func TestModelSwitchBlocksInFlightContaminationAndLongPromptPersistsWithSecretScrubbing(t *testing.T) {
	gdb, err := db.Open(&config.Config{DatabaseDriver: "sqlite", DatabaseDSN: ":memory:"})
	require.NoError(t, err)
	cipher := crypto.NewCipher("unit-test-key-32-bytes-minimum!!")
	encDSN, err := cipher.Encrypt("postgres://sub2_ro:superSecretPwd@sub2api-postgres:5432/sub2api")
	require.NoError(t, err)

	secretKey := "sk-live-very-secret-token-99999"
	// Upstream echoes the secret inside an SVG <text> node (which XML sanitization preserves!) -> R1-B02 must block it from public PandaArtwork!
	svgWithSecret := strings.Replace(buildValidMockSVG(), "</svg>", "<text x=\"10\" y=\"20\">"+secretKey+"</text></svg>", 1)
	entered := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-release
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "model-A", "status": "completed", "output_text": svgWithSecret,
			"usage": map[string]any{"input_tokens": 200, "output_tokens": 500, "output_tokens_details": map[string]any{"reasoning_tokens": 150}},
		})
	}))
	defer srv.Close()

	src := model.Sub2Source{Name: "model-switch-src", ReadonlyPGDSNEnc: encDSN, Enabled: true}
	require.NoError(t, gdb.Create(&src).Error)
	fakeReader := &fakeSub2Reader{
		groups:   []sub2.GroupMeta{{ID: 130, Name: "g-switch", Platform: "openai", Status: "active", DefaultMappedModel: "model-A"}},
		accounts: []sub2.AccountMeta{{AccountID: 1301, GroupID: 130, Name: "ch-switch", Platform: "openai", AccountType: "apikey", Status: "active", Schedulable: true}},
		creds: map[int64]*sub2.LiveCredential{
			1301: {AccountID: 1301, AccountType: "apikey", Platform: "openai", Status: "active", Schedulable: true, BaseURL: srv.URL, APIKey: secretKey},
		},
	}
	syncSvc := NewSyncService(gdb, cipher, fakeReader)
	_, err = syncSvc.SyncSource(context.Background(), src.ID)
	require.NoError(t, err)
	require.NoError(t, gdb.Model(&model.ChannelConfig{}).Where("sub2_account_id = ?", 1301).Update("probe_enabled", true).Error)

	// Configure an EXACT 2000-rune Chinese SVG prompt (TEST-12 / P0-01).
	longPrompt := strings.Repeat("画一只樱花树下骑单车企鹅", 166) + "动画效果完整闭合" // 166*12 + 8 = 2000 runes
	require.Equal(t, 2000, len([]rune(longPrompt)))
	require.NoError(t, gdb.Where("1 = 1").Delete(&model.SVGPrompt{}).Error)
	lp := model.SVGPrompt{Title: "超长提示词测试", Content: longPrompt, Enabled: true, SortOrder: 10}
	require.NoError(t, gdb.Create(&lp).Error)
	require.NoError(t, gdb.Model(&model.SVGPromptConfig{}).Where("1 = 1").Updates(map[string]any{
		"selection_mode":  "fixed",
		"fixed_prompt_id": lp.ID,
	}).Error)

	var ch model.ChannelConfig
	require.NoError(t, gdb.Where("sub2_account_id = ?", 1301).First(&ch).Error)

	runner := NewProbeRunner(gdb, cipher, fakeReader, probe.NewOpenAIClient(5*time.Second), nil, nil, 2)
	doneCh := make(chan *model.ProbeRun, 1)
	go func() {
		r, runErr := runner.RunChannelProbe(context.Background(), ch.ID, "panda", true)
		require.NoError(t, runErr)
		doneCh <- r
	}()
	<-entered

	// Admin switches target_model from model-A -> model-B WHILE model-A probe is in-flight (TEST-09 / P0-05).
	require.NoError(t, gdb.Model(&model.Sub2GroupPolicy{}).Where("sub2_group_id = ?", 130).Update("target_model", "model-B").Error)
	require.NoError(t, gdb.Model(&model.ChannelConfig{}).Where("id = ?", ch.ID).Updates(map[string]any{
		"last_status":       "pending",
		"last_score":        0,
		"last_probed_model": "model-B",
	}).Error)

	close(release)
	run := <-doneCh
	require.NotNil(t, run)

	// 1. Secret-echoing SVG MUST be blocked from entering public PandaArtwork (R1-B02), while scrubbed ProbeArtifact is saved.
	var artCount int64
	require.NoError(t, gdb.Model(&model.PandaArtwork{}).Where("run_uid = ?", run.RunUID).Count(&artCount).Error)
	assert.Equal(t, int64(0), artCount, "SVG echoing live secret must NEVER be stored in public PandaArtwork")
	assert.Contains(t, run.RedFlagsJSON, "svg_secret_echo_blocked")

	var artifact model.ProbeArtifact
	require.NoError(t, gdb.Where("run_uid = ?", run.RunUID).First(&artifact).Error)
	assert.Equal(t, longPrompt, artifact.Prompt)
	assert.NotContains(t, artifact.RawOutput, secretKey, "raw artifact must scrub live API key (TEST-19)")
	assert.Contains(t, artifact.RawOutput, "[REDACTED]")

	// 2. Channel rolling state MUST stay clean for model-B (NOT overwritten by late-finishing model-A run!).
	var reloaded model.ChannelConfig
	require.NoError(t, gdb.First(&reloaded, ch.ID).Error)
	assert.Equal(t, "pending", reloaded.LastStatus, "late model-A run must not overwrite model-B rolling state")
	assert.Equal(t, 0.0, reloaded.LastScore)
	assert.Equal(t, "model-B", reloaded.LastProbedModel)

	// 3. Clean SVG with exact 2000-rune prompt persists PandaArtwork completely (P0-01 / TEST-12).
	cleanSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "model-B", "status": "completed", "output_text": buildValidMockSVG(),
			"usage": map[string]any{"input_tokens": 200, "output_tokens": 500, "output_tokens_details": map[string]any{"reasoning_tokens": 150}},
		})
	}))
	defer cleanSrv.Close()
	fakeReader.creds[1301].BaseURL = cleanSrv.URL
	cleanRun, cleanErr := runner.RunChannelProbe(context.Background(), ch.ID, "panda", true)
	require.NoError(t, cleanErr)
	var cleanArt model.PandaArtwork
	require.NoError(t, gdb.Where("run_uid = ?", cleanRun.RunUID).First(&cleanArt).Error)
	assert.Equal(t, longPrompt, cleanArt.SceneSubtitle)
	assert.Equal(t, longPrompt, cleanArt.RequiredProps)
}

func TestAggregatorSingleflightBarrierInvalidationAndInterleavedCycleRollup(t *testing.T) {
	gdb, err := db.Open(&config.Config{DatabaseDriver: "sqlite", DatabaseDSN: ":memory:"})
	require.NoError(t, err)

	vl := model.VirtualLine{Slug: "sf-line", Name: "Singleflight Line", VisibleToPublic: true, HealthyWeightThreshold: 0.7, HealthyScoreThreshold: 85}
	require.NoError(t, gdb.Create(&vl).Error)

	agg := NewAggregatorService(gdb, time.UTC)

	// TEST-13: 60 concurrent BuildPublicLines calls on cold cache trigger EXACTLY 1 rebuild!
	var buildCount atomic.Int32
	agg.onBuildStart = func() {
		buildCount.Add(1)
		time.Sleep(30 * time.Millisecond)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 60)
	for i := 0; i < 60; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			lines, e := agg.BuildPublicLines(context.Background(), false)
			if e != nil {
				errs <- e
				return
			}
			if len(lines) != 1 {
				errs <- fmt.Errorf("expected 1 line, got %d", len(lines))
			}
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		require.NoError(t, e)
	}
	assert.Equal(t, int32(1), buildCount.Load(), "60 concurrent cold requests must trigger exactly 1 rebuild")

	// TEST-14 / R1-H04: Barrier-synchronized mid-rebuild invalidation!
	// Hide line + InvalidateCache WHILE rebuild #1 is paused mid-flight -> new caller MUST NOT join stale rebuild or see hidden line!
	agg.InvalidateCache()
	buildEntered := make(chan struct{})
	buildRelease := make(chan struct{})
	var firstOnly atomic.Bool
	agg.onBuildStart = func() {
		if firstOnly.CompareAndSwap(false, true) {
			close(buildEntered)
			<-buildRelease
		}
	}

	req1Done := make(chan []PublicVirtualLineDTO, 1)
	go func() {
		res, e := agg.BuildPublicLines(context.Background(), false)
		require.NoError(t, e)
		req1Done <- res
	}()
	<-buildEntered

	// Admin hides the virtual line and invalidates cache while req1 is still inside buildPublicLinesUncached!
	require.NoError(t, gdb.Model(&vl).Update("visible_to_public", false).Error)
	agg.InvalidateCache()

	// New caller arriving AFTER invalidation must immediately see 0 lines (never joining stale inflight!).
	freshLines, err := agg.BuildPublicLines(context.Background(), false)
	require.NoError(t, err)
	assert.Empty(t, freshLines, "new caller after invalidation must never receive hidden line from stale rebuild")

	close(buildRelease)
	<-req1Done

	// Subsequent caller after stale rebuild finishes must ALSO still see 0 lines (stale result never cached!).
	afterAll, err := agg.BuildPublicLines(context.Background(), false)
	require.NoError(t, err)
	assert.Empty(t, afterAll, "stale rebuild finishing after invalidation must never overwrite cache")

	// R1-H03: Interleaved A1 -> manual -> A2 merges A1+A2 into 1 cluster in BOTH timeline and trend while keeping manual separate!
	base := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	runs := []model.ProbeRun{
		{RunUID: "c1", Suite: "candy", CycleID: "p1-c-100", TriggerType: "scheduled", Verdict: "pass", TotalScore: 95, ReasoningTokens: 100, CreatedAt: base},
		{RunUID: "m1", Suite: "candy", CycleID: "", TriggerType: "manual", Verdict: "pass", TotalScore: 98, ReasoningTokens: 120, CreatedAt: base.Add(30 * time.Second)},
		{RunUID: "c2", Suite: "candy", CycleID: "p1-c-100", TriggerType: "scheduled", Verdict: "pass", TotalScore: 91, ReasoningTokens: 110, CreatedAt: base.Add(4 * time.Minute)},
	}
	tl, passCnt := rollupSuiteTimeline(runs, time.UTC, nil, vl, 30)
	require.Len(t, tl, 2, "interleaved A1 + manual + A2 must produce 2 timeline points (merged cycle + manual)")
	assert.Equal(t, 2, passCnt)
	trend := rollupTrendPoints(runs, time.UTC, 24)
	require.Len(t, trend, 2, "trend chart must share CycleID clustering with timeline")
	assert.Equal(t, 93.0, trend[0].Score)
	assert.Equal(t, 98.0, trend[1].Score)

	// R1-M08: deriveArtworkStatusReason must NOT blame vision judge when judge passed but meta failed!
	reason := deriveArtworkStatusReason(model.PandaArtwork{
		Passed: false, JudgeUsed: true, Score: 78.0,
	}, []probe.PandaCheckItem{
		{Label: "独立视觉裁判核验（gpt-4.1-mini）", Passed: true, Detail: "ok"},
		{Label: "思考链与模型指纹核验", Passed: false, Detail: "reasoning_tokens = 0"},
	})
	assert.Contains(t, reason, "思考链或模型指纹")
	assert.NotContains(t, reason, "视觉裁判未通过")

	// R1-H02: True round-robin across 3 ready policies (A=1, B=2, C=3) must visit 1 -> 2 -> 3 -> 1!
	schedRR := NewScheduler(gdb, nil, nil, time.UTC, 1, 30)
	now := time.Now().UTC()
	for _, pid := range []uint{1, 1, 2, 2, 3, 3} {
		schedRR.delayedSeq++
		schedRR.delayed = append(schedRR.delayed, &delayedJobItem{
			job:       probeJob{ChannelID: pid, PolicyID: pid, Suites: []string{"candy"}},
			notBefore: now.Add(-time.Second),
			seq:       schedRR.delayedSeq,
		})
	}
	var order []uint
	for i := 0; i < 6; i++ {
		j, _, ok := schedRR.popNextReadyOrWait()
		require.True(t, ok)
		order = append(order, j.PolicyID)
	}
	assert.Equal(t, []uint{1, 2, 3, 1, 2, 3}, order, "round-robin must cycle strictly across all 3 policies without starving policy 3")
}

func TestRound3Regressions(t *testing.T) {
	gdb, err := db.Open(&config.Config{DatabaseDriver: "sqlite", DatabaseDSN: ":memory:"})
	require.NoError(t, err)
	cipher := crypto.NewCipher("round3-test-enc-key-123456")

	// -------------------------------------------------------------------------
	// 1. R2-H01 / R3-M01 / R3-M03 (TEST-07/08): Deterministic pure-unit per-suite expiry pruning
	//    (NO background dispatcher goroutine -> zero data race / dual-consumer contention).
	//    - Head suite (candy, Attempt=3) expires -> panda survives with Attempt reset to 0!
	//    - Trailing suite (panda) expires -> head suite (candy, Attempt=2) survives keeping Attempt=2!
	// -------------------------------------------------------------------------
	baseTime := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	curNow := baseTime
	sched := NewScheduler(gdb, nil, nil, time.UTC, 1, 30)
	sched.nowFunc = func() time.Time { return curNow }

	// Case 1a: Head suite candy expires at 10:05, panda valid until 10:10 -> Attempt resets from 3 to 0.
	guard1 := &probeScheduleGuard{
		PolicyID: 1,
		SuiteExpiresAt: map[string]time.Time{
			"candy": baseTime.Add(5 * time.Minute),
			"panda": baseTime.Add(10 * time.Minute),
		},
	}
	curNow = baseTime.Add(5*time.Minute + 20*time.Second)
	sched.qMu.Lock()
	sched.queued["1:candy"] = struct{}{}
	sched.queuedCycle["1:candy"] = "p1-c-1"
	sched.queued["1:panda"] = struct{}{}
	sched.queuedCycle["1:panda"] = "p1-p-1"
	sched.delayedSeq++
	sched.delayed = append(sched.delayed, &delayedJobItem{
		job: probeJob{
			ChannelID:      1,
			PolicyID:       1,
			CycleID:        "p1-c-1",
			SuiteCycleIDs:  map[string]string{"candy": "p1-c-1", "panda": "p1-p-1"},
			TriggerType:    "fallback",
			Suites:         []string{"candy", "panda"},
			Attempt:        3,
			CandyFallbacks: []uint{2},
			PandaFallbacks: []uint{3},
			Guard:          guard1,
			NotBefore:      curNow.Add(-time.Second),
			ExpiresAt:      baseTime.Add(5 * time.Minute),
		},
		notBefore: curNow.Add(-time.Second),
		expiresAt: baseTime.Add(5 * time.Minute),
		seq:       sched.delayedSeq,
	})
	sched.qMu.Unlock()

	popped, _, ok := sched.popNextReadyOrWait()
	require.True(t, ok, "panda suite must survive candy expiration")
	assert.Equal(t, []string{"panda"}, popped.Suites)
	assert.Equal(t, 0, popped.Attempt, "promoted surviving suite must reset Attempt to 0 for its full retry budget")
	assert.Equal(t, "p1-p-1", popped.CycleID)
	assert.Equal(t, "fallback", popped.TriggerType)
	assert.Empty(t, popped.CandyFallbacks)
	assert.Equal(t, []uint{3}, popped.PandaFallbacks)
	assert.Equal(t, baseTime.Add(10*time.Minute), popped.ExpiresAt)
	sched.qMu.Lock()
	_, candyStillQueued := sched.queued["1:candy"]
	_, pandaStillQueued := sched.queued["1:panda"]
	sched.qMu.Unlock()
	assert.False(t, candyStillQueued, "expired candy dedup key must be released")
	assert.True(t, pandaStillQueued, "valid panda dedup key must remain reserved")

	// Case 1b: Reverse order — trailing suite panda expires at 10:05 while head suite candy (Attempt=2) is valid until 10:10.
	guard2 := &probeScheduleGuard{
		PolicyID: 1,
		SuiteExpiresAt: map[string]time.Time{
			"candy": baseTime.Add(10 * time.Minute),
			"panda": baseTime.Add(5 * time.Minute),
		},
	}
	sched.qMu.Lock()
	sched.queued["2:candy"] = struct{}{}
	sched.queuedCycle["2:candy"] = "p1-c-2"
	sched.queued["2:panda"] = struct{}{}
	sched.queuedCycle["2:panda"] = "p1-p-2"
	sched.delayedSeq++
	sched.delayed = append(sched.delayed, &delayedJobItem{
		job: probeJob{
			ChannelID:      2,
			PolicyID:       1,
			CycleID:        "p1-c-2",
			SuiteCycleIDs:  map[string]string{"candy": "p1-c-2", "panda": "p1-p-2"},
			TriggerType:    "scheduled",
			Suites:         []string{"candy", "panda"},
			Attempt:        2,
			CandyFallbacks: []uint{4},
			PandaFallbacks: []uint{5},
			Guard:          guard2,
			NotBefore:      curNow.Add(-time.Second),
			ExpiresAt:      baseTime.Add(5 * time.Minute),
		},
		notBefore: curNow.Add(-time.Second),
		expiresAt: baseTime.Add(5 * time.Minute),
		seq:       sched.delayedSeq,
	})
	sched.qMu.Unlock()

	popped2, _, ok2 := sched.popNextReadyOrWait()
	require.True(t, ok2, "candy head suite must survive trailing panda expiration")
	assert.Equal(t, []string{"candy"}, popped2.Suites)
	assert.Equal(t, 2, popped2.Attempt, "head suite Attempt must be preserved when only trailing suite expired")
	assert.Equal(t, "p1-c-2", popped2.CycleID)
	assert.Equal(t, []uint{4}, popped2.CandyFallbacks)
	assert.Empty(t, popped2.PandaFallbacks)
	sched.qMu.Lock()
	_, candy2Queued := sched.queued["2:candy"]
	_, panda2Queued := sched.queued["2:panda"]
	sched.qMu.Unlock()
	assert.True(t, candy2Queued)
	assert.False(t, panda2Queued)

	// -------------------------------------------------------------------------
	// 2. R2-H05 (TEST-14): 3 consecutive visibility invalidations AFTER SQL reads
	//    the public line must NEVER return the hidden line (fail closed with ErrPublicCacheContended),
	//    while routine metrics invalidations still succeed without 503 storms!
	// -------------------------------------------------------------------------
	vl := model.VirtualLine{Slug: "r3-vis", Name: "Vis Line", VisibleToPublic: true, HealthyWeightThreshold: 0.5, HealthyScoreThreshold: 80}
	require.NoError(t, gdb.Create(&vl).Error)
	agg := NewAggregatorService(gdb, time.UTC)

	var visInvalidations atomic.Int32
	agg.onAfterLinesQuery = func() {
		// Every single attempt gets visibility-invalidated AFTER reading VirtualLines from DB!
		if visInvalidations.Add(1) <= 3 {
			require.NoError(t, gdb.Model(&vl).Update("visible_to_public", false).Error)
			agg.InvalidateCache()
		}
	}
	resContended, errContended := agg.BuildPublicLines(context.Background(), false)
	require.ErrorIs(t, errContended, ErrPublicCacheContended, "3 consecutive visibility invalidations must fail closed instead of returning hidden line")
	assert.Nil(t, resContended)

	// Restore visibility and verify routine InvalidateMetricsCache() does NOT fail-closed!
	require.NoError(t, gdb.Model(&vl).Update("visible_to_public", true).Error)
	agg.InvalidateCache()
	var metTicks atomic.Int32
	agg.onAfterLinesQuery = func() {
		if metTicks.Add(1) <= 3 {
			agg.InvalidateMetricsCache()
		}
	}
	resMet, errMet := agg.BuildPublicLines(context.Background(), false)
	require.NoError(t, errMet, "routine metrics invalidation with unchanged visibility must not fail closed")
	require.Len(t, resMet, 1)
	agg.onAfterLinesQuery = nil

	// -------------------------------------------------------------------------
	// 3. R2-B01 (TEST-10 / TEST-19) & R2-H02 (TEST-20) & R2-H04:
	//    - Judge key/model rotation during semaphore wait -> rejected before HTTP spend, 0 leaks
	//    - Legacy channel LastProbedModel="model-A" under live policy "model-B" updates cleanly
	//    - Credential expiring during host-semaphore wait -> 0 upstream HTTP spend (ErrProbeSkipped)
	// -------------------------------------------------------------------------
	encDSN, err := cipher.Encrypt("postgres://ro:pass@db.internal:5432/sub2api")
	require.NoError(t, err)
	src := model.Sub2Source{Name: "r3-src", BaseURL: "http://example", ReadonlyPGDSNEnc: encDSN, Enabled: true}
	require.NoError(t, gdb.Create(&src).Error)

	pol := model.Sub2GroupPolicy{
		SourceID: src.ID, Sub2GroupID: 55, GroupName: "g55", DisplayAlias: "G55", Platform: "openai",
		TargetModel: "model-B", APIMode: "responses", ReasoningEffort: "low", MinReasoningTokens: 10,
		ScheduleMode: "interval", IntervalMinutes: 60, WindowStart: "00:00", WindowEnd: "23:59", FixedTimesJSON: "[]",
		EnablePandaProbe: true, PandaIntervalMinutes: 120, PandaSampleMode: "rotate",
		OnlyAPIKey: true, OnlySchedulable: true, NewChannelPolicy: "manual", ExcludeKeywordsJSON: "[]", NewAPIChannelIDsJSON: "[]",
		Enabled: true,
	}
	require.NoError(t, gdb.Create(&pol).Error)

	oldNow := time.Now().UTC().Add(-time.Hour)
	ch1 := model.ChannelConfig{
		SourceID: src.ID, Sub2GroupID: 55, Sub2AccountID: 5501, Name: "ch-r3-1", AccountType: "apikey",
		Sub2Status: "active", Sub2Schedulable: true, Weight: 50, ProbeEnabled: true,
		LastStatus: "healthy", LastScore: 80, LastProbedModel: "model-A", LastProbedAt: &oldNow, RedFlagsJSON: "[]",
	}
	ch2 := model.ChannelConfig{
		SourceID: src.ID, Sub2GroupID: 55, Sub2AccountID: 5502, Name: "ch-r3-2", AccountType: "apikey",
		Sub2Status: "active", Sub2Schedulable: true, Weight: 50, ProbeEnabled: true,
		LastStatus: "pending", RedFlagsJSON: "[]",
	}
	require.NoError(t, gdb.Create(&ch1).Error)
	require.NoError(t, gdb.Create(&ch2).Error)

	// Upstream returns valid SVG with legitimate id="mask-background" (R2-M03!).
	var upstreamHits atomic.Int32
	upstreamEntered := make(chan struct{}, 4)
	upstreamRelease := make(chan struct{})
	var holdFirstUpstream atomic.Bool
	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := upstreamHits.Add(1)
		if holdFirstUpstream.Load() && n == 1 {
			upstreamEntered <- struct{}{}
			<-upstreamRelease
		}
		w.Header().Set("Content-Type", "application/json")
		var svgBuf strings.Builder
		svgBuf.WriteString(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 800 600"><defs><mask id="mask-background"><rect width="800" height="600" fill="#ffffff"/></mask></defs><g id="task-panel" mask="url(#mask-background)">`)
		for i := 0; i < 20; i++ {
			fmt.Fprintf(&svgBuf, `<circle cx="%d" cy="%d" r="%d" fill="#224466" stroke="#112233" stroke-width="2"/><path d="M%d %d L%d %d Q%d %d %d %d" fill="none" stroke="#335577" stroke-width="3"/>`,
				60+i*30, 80+i*15, 18+i%7, 40+i*25, 220+i*8, 120+i*25, 260+i*8, 160+i*20, 290+i*5, 200+i*20, 310+i*6)
		}
		svgBuf.WriteString(`</g></svg>`)
		svg := svgBuf.String()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model":       "model-B",
			"status":      "completed",
			"output_text": svg,
			"usage": map[string]any{
				"input_tokens":          50,
				"output_tokens":         2600,
				"output_tokens_details": map[string]any{"reasoning_tokens": 120},
			},
		})
	}))
	defer upstreamSrv.Close()

	// Judge server blocks on call 1 so call 2 waits on MaxConcurrency=1 while we rotate key A -> key B!
	const nonStdKeyA = "custom_alpha_judge_9911"
	const nonStdKeyB = "custom_beta_judge_8822"
	var judgeHits atomic.Int32
	var sawKeyB atomic.Bool
	judgeEntered := make(chan struct{})
	judgeRelease := make(chan struct{})
	judgeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.Header.Get("Authorization"), nonStdKeyB) {
			sawKeyB.Store(true)
		}
		if judgeHits.Add(1) == 1 {
			close(judgeEntered)
			<-judgeRelease
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "judge-model-A",
			"choices": []map[string]any{{
				"finish_reason": "stop",
				"message":       map[string]any{"content": `{"has_subject":true,"has_scene":true,"has_accessory":true,"has_prop_item":true,"coherent_composition":true,"visual_score":92,"reason":"构图完整清晰"}`},
			}},
		})
	}))
	defer judgeSrv.Close()

	encKeyA, err := cipher.Encrypt(nonStdKeyA)
	require.NoError(t, err)
	encKeyB, err := cipher.Encrypt(nonStdKeyB)
	require.NoError(t, err)
	require.NoError(t, gdb.Create(&model.VisionJudgeConfig{
		Enabled: true, BaseURL: judgeSrv.URL, APIKeyEnc: encKeyA, Model: "judge-model-A", MinScore: 70, TimeoutSec: 10,
	}).Error)

	expTime := time.Now().UTC().Add(time.Hour)
	reader := &fakeSub2Reader{
		creds: map[int64]*sub2.LiveCredential{
			5501: {AccountID: 5501, Platform: "openai", AccountType: "apikey", Status: "active", Schedulable: true, BaseURL: upstreamSrv.URL, APIKey: "sk-up-5501", ExpiresAt: &expTime},
			5502: {AccountID: 5502, Platform: "openai", AccountType: "apikey", Status: "active", Schedulable: true, BaseURL: upstreamSrv.URL, APIKey: "sk-up-5502", ExpiresAt: &expTime},
		},
	}
	oaClient := probe.NewOpenAIClientWithOptions(probe.OpenAIClientOptions{
		Timeout: 5 * time.Second, AllowInsecureHTTP: true, HostConcurrency: 2,
	})
	jClient := probe.NewHTTPVisionJudgeWithOptions(probe.HTTPVisionJudgeOptions{
		AllowInsecureHTTP: true, MaxConcurrency: 1,
	})
	runner := NewProbeRunner(gdb, cipher, reader, oaClient, fakeSVGRenderer{}, jClient, 4)
	runner.SetAggregator(agg)

	// Start panda probe #1 on ch1 (will block inside judgeSrv on key A).
	p1Done := make(chan error, 1)
	go func() {
		_, e := runner.RunChannelProbe(context.Background(), ch1.ID, "panda", true)
		p1Done <- e
	}()
	<-judgeEntered

	// Start panda probe #2 on ch2 (completes SVG, then queues behind judge semaphore).
	p2Done := make(chan *model.ProbeRun, 1)
	p2Err := make(chan error, 1)
	go func() {
		r, e := runner.RunChannelProbe(context.Background(), ch2.ID, "panda", true)
		p2Done <- r
		p2Err <- e
	}()
	time.Sleep(80 * time.Millisecond)

	// Rotate vision judge config from model A / key A -> model B / key B while probe #2 is queued!
	require.NoError(t, gdb.Model(&model.VisionJudgeConfig{}).Where("id > 0").Updates(map[string]any{
		"api_key_enc": encKeyB,
		"model":       "judge-model-B",
	}).Error)
	close(judgeRelease)

	require.NoError(t, <-p1Done)
	require.NoError(t, <-p2Err)
	run2 := <-p2Done
	require.NotNil(t, run2)

	// Verify R2-B01: Judge #2 was rejected before HTTP spend (0 calls with key B!), persisted with vision_judge_skipped_paused, and NO key leaked anywhere!
	assert.False(t, sawKeyB.Load(), "rotated judge key B must NEVER be called by a queued pre-rotation probe")
	assert.Equal(t, int32(1), judgeHits.Load(), "only pre-rotation judge #1 must reach judge HTTP server")
	assert.Contains(t, run2.RedFlagsJSON, "vision_judge_skipped_paused")
	assert.NotContains(t, run2.SnapshotJSON, nonStdKeyA)
	assert.NotContains(t, run2.SnapshotJSON, nonStdKeyB)

	// Verify R2-M03 + R2-H02 (TEST-20): ch1 (with legacy LastProbedModel="model-A" and SVG id="mask-background")
	// passed cleanly and updated its rolling state to "model-B"!
	var gotCh1 model.ChannelConfig
	require.NoError(t, gdb.First(&gotCh1, ch1.ID).Error)
	assert.Equal(t, "model-B", gotCh1.LastProbedModel, "legacy channel under switched policy model-B must update cleanly")
	assert.Equal(t, "healthy", gotCh1.LastStatus)

	// Verify R2-H04: Credential expiring while waiting on host semaphore incurs 0 upstream HTTP hits!
	upstreamHits.Store(0)
	holdFirstUpstream.Store(true)
	oaHost1 := probe.NewOpenAIClientWithOptions(probe.OpenAIClientOptions{
		Timeout: 5 * time.Second, AllowInsecureHTTP: true, HostConcurrency: 1,
	})
	shortExp := time.Now().UTC().Add(120 * time.Millisecond)
	reader.creds[5502].ExpiresAt = &shortExp
	runnerHost1 := NewProbeRunner(gdb, cipher, reader, oaHost1, fakeSVGRenderer{}, jClient, 4)

	h1Done := make(chan error, 1)
	go func() {
		_, e := runnerHost1.RunChannelProbe(context.Background(), ch1.ID, "candy", true)
		h1Done <- e
	}()
	<-upstreamEntered

	h2Done := make(chan error, 1)
	go func() {
		_, e := runnerHost1.RunChannelProbe(context.Background(), ch2.ID, "candy", true)
		h2Done <- e
	}()
	// Wait past shortExp (120ms) while ch2 is blocked on HostConcurrency=1!
	time.Sleep(160 * time.Millisecond)
	close(upstreamRelease)

	require.NoError(t, <-h1Done)
	errH2 := <-h2Done
	require.ErrorIs(t, errH2, ErrProbeSkipped, "credential that expired during host-semaphore wait must abort before HTTP spend")
	assert.Equal(t, int32(1), upstreamHits.Load(), "expired credential must incur 0 upstream HTTP requests")
}

type blockingCredentialReader struct {
	fakeSub2Reader
	calls   atomic.Int32
	onFetch func(callNum int32)
}

func (b *blockingCredentialReader) FetchLiveCredential(ctx context.Context, dsn string, groupID, accountID int64) (*sub2.LiveCredential, error) {
	n := b.calls.Add(1)
	if b.onFetch != nil {
		b.onFetch(n)
	}
	return b.fakeSub2Reader.FetchLiveCredential(ctx, dsn, groupID, accountID)
}

func TestRound4SplitSecretAndRefreshAuth(t *testing.T) {
	gdb, err := db.Open(&config.Config{DatabaseDriver: "sqlite", DatabaseDSN: ":memory:"})
	require.NoError(t, err)
	cipher := crypto.NewCipher("round4-test-enc-key-123456")

	encDSN, err := cipher.Encrypt("postgres://ro:pass@db.internal:5432/sub2api")
	require.NoError(t, err)
	src := model.Sub2Source{Name: "r4-src", BaseURL: "http://example", ReadonlyPGDSNEnc: encDSN, Enabled: true}
	require.NoError(t, gdb.Create(&src).Error)

	pol := model.Sub2GroupPolicy{
		SourceID: src.ID, Sub2GroupID: 66, GroupName: "g66", DisplayAlias: "G66", Platform: "openai",
		TargetModel: "model-r4", APIMode: "responses", ReasoningEffort: "low", MinReasoningTokens: 10,
		ScheduleMode: "interval", IntervalMinutes: 60, WindowStart: "00:00", WindowEnd: "23:59", FixedTimesJSON: "[]",
		EnablePandaProbe: true, PandaIntervalMinutes: 120, PandaSampleMode: "rotate",
		OnlyAPIKey: true, OnlySchedulable: true, NewChannelPolicy: "manual", ExcludeKeywordsJSON: "[]", NewAPIChannelIDsJSON: "[]",
		Enabled: true,
	}
	require.NoError(t, gdb.Create(&pol).Error)

	ch := model.ChannelConfig{
		SourceID: src.ID, Sub2GroupID: 66, Sub2AccountID: 6601, Name: "ch-r4", AccountType: "apikey",
		Sub2Status: "active", Sub2Schedulable: true, Weight: 50, ProbeEnabled: true,
		LastStatus: "pending", RedFlagsJSON: "[]",
	}
	require.NoError(t, gdb.Create(&ch).Error)

	vl := model.VirtualLine{Slug: "r4-line", Name: "R4 Line", VisibleToPublic: true, HealthyWeightThreshold: 0.5, HealthyScoreThreshold: 80}
	require.NoError(t, gdb.Create(&vl).Error)
	require.NoError(t, gdb.Create(&model.VirtualLineBinding{VirtualLineID: vl.ID, PolicyID: pol.ID, Sub2GroupID: 66, Weight: 100, IncludeInPublic: true}).Error)

	// -------------------------------------------------------------------------
	// 1. R3-B01: Whitespace-split non-standard secrets MUST NEVER enter ProbeArtifact,
	//    ProbeRun, PandaArtwork, or public DTO JSON (both normal and error responses).
	// -------------------------------------------------------------------------
	const upSecret = "upstream_custom_secret_7744"
	const judgeSecret = "judge_custom_secret_5533"

	var failMode atomic.Bool
	upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if failMode.Load() {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = fmt.Fprint(w, `{"error":{"message":"upstream_custom_\nsecret_7744 gateway err"}}`)
			return
		}
		var svgBuf strings.Builder
		svgBuf.WriteString(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 800 600"><defs><mask id="mask-background"><rect width="800" height="600" fill="#ffffff"/></mask></defs><g id="task-panel" mask="url(#mask-background)">`)
		for i := 0; i < 20; i++ {
			fmt.Fprintf(&svgBuf, `<circle cx="%d" cy="%d" r="%d" fill="#224466"/><path d="M%d %d L%d %d Q%d %d %d %d" fill="none" stroke="#335577" stroke-width="3"/>`,
				60+i*30, 80+i*15, 18+i%7, 40+i*25, 220+i*8, 120+i*25, 260+i*8, 160+i*20, 290+i*5, 200+i*20, 310+i*6)
		}
		svgBuf.WriteString(`</g></svg>`)
		// Append a whitespace-split upstream secret OUTSIDE the <svg> tag so it hits ProbeArtifact.RawOutput
		// while the valid SVG still reaches the judge!
		rawOut := svgBuf.String() + "\n<!-- debug upstream_custom_\n  secret_7744 -->"
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "model-r4", "status": "completed", "output_text": rawOut,
			"usage": map[string]any{"input_tokens": 20, "output_tokens": 2600, "output_tokens_details": map[string]any{"reasoning_tokens": 90}},
		})
	}))
	defer upSrv.Close()

	// Judge echoes its OWN non-standard secret split across whitespace in verdict.Reason!
	jSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		content, _ := json.Marshal(map[string]any{
			"has_subject": true, "has_scene": true, "has_accessory": true, "has_prop_item": true,
			"coherent_composition": true, "visual_score": 93,
			"reason": "构图优秀 judge_custom_\nsecret_5533 通过",
		})
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model":   "judge-r4",
			"choices": []map[string]any{{"finish_reason": "stop", "message": map[string]any{"content": string(content)}}},
		})
	}))
	defer jSrv.Close()

	encJKey, err := cipher.Encrypt(judgeSecret)
	require.NoError(t, err)
	require.NoError(t, gdb.Create(&model.VisionJudgeConfig{
		Enabled: true, BaseURL: jSrv.URL, APIKeyEnc: encJKey, Model: "judge-r4", MinScore: 70, TimeoutSec: 10,
	}).Error)

	expFuture := time.Now().UTC().Add(time.Hour)
	plainReader := &fakeSub2Reader{
		creds: map[int64]*sub2.LiveCredential{
			6601: {AccountID: 6601, Platform: "openai", AccountType: "apikey", Status: "active", Schedulable: true, BaseURL: upSrv.URL, APIKey: upSecret, ExpiresAt: &expFuture},
		},
	}
	oa := probe.NewOpenAIClientWithOptions(probe.OpenAIClientOptions{Timeout: 5 * time.Second, AllowInsecureHTTP: true})
	jc := probe.NewHTTPVisionJudgeWithOptions(probe.HTTPVisionJudgeOptions{AllowInsecureHTTP: true, MaxConcurrency: 2})
	agg := NewAggregatorService(gdb, time.UTC)
	runner := NewProbeRunner(gdb, cipher, plainReader, oa, fakeSVGRenderer{}, jc, 4)
	runner.SetAggregator(agg)

	// 1a. Normal Panda run (valid mask-background SVG + split secrets in RawOutput and JudgeReason).
	okRun, err := runner.RunChannelProbe(context.Background(), ch.ID, "panda", true)
	require.NoError(t, err)
	require.Equal(t, "pass", okRun.Verdict, "valid mask-background SVG must still pass")

	// 1b. Failed Panda run (HTTP 502 error body echoing split upstream secret).
	failMode.Store(true)
	errRun, err := runner.RunChannelProbe(context.Background(), ch.ID, "panda", true)
	require.NoError(t, err)
	require.Equal(t, "infra_error", errRun.Verdict)

	stripWS := func(s string) string {
		return strings.Map(func(r rune) rune {
			if unicode.IsSpace(r) {
				return -1
			}
			return r
		}, s)
	}
	var assertDecodedNoSecret func(v any, label string)
	assertDecodedNoSecret = func(v any, label string) {
		switch x := v.(type) {
		case string:
			assert.NotContains(t, stripWS(x), upSecret, "decoded %s must not contain upSecret", label)
			assert.NotContains(t, stripWS(x), judgeSecret, "decoded %s must not contain judgeSecret", label)
		case []any:
			for i, item := range x {
				assertDecodedNoSecret(item, fmt.Sprintf("%s[%d]", label, i))
			}
		case map[string]any:
			for k, val := range x {
				assertDecodedNoSecret(k, label+".key")
				assertDecodedNoSecret(val, label+"."+k)
			}
		}
	}

	var runs []model.ProbeRun
	require.NoError(t, gdb.Find(&runs).Error)
	require.Len(t, runs, 2)
	for _, r := range runs {
		assert.NotContains(t, stripWS(r.ErrorMessage), upSecret)
		assert.NotContains(t, stripWS(r.ErrorMessage), judgeSecret)
		// R4-M02: Unmarshal SnapshotJSON so JSON-escaped \n sequences are decoded before checking!
		var snapObj any
		require.NoError(t, json.Unmarshal([]byte(r.SnapshotJSON), &snapObj))
		assertDecodedNoSecret(snapObj, "ProbeRun.SnapshotJSON")
	}

	var artifacts []model.ProbeArtifact
	require.NoError(t, gdb.Find(&artifacts).Error)
	require.Len(t, artifacts, 2)
	for _, a := range artifacts {
		assert.NotContains(t, stripWS(a.RawOutput), upSecret)
		assert.NotContains(t, stripWS(a.AuditError), upSecret)
	}

	var artworks []model.PandaArtwork
	require.NoError(t, gdb.Find(&artworks).Error)
	require.Len(t, artworks, 1)
	assert.NotContains(t, stripWS(artworks[0].JudgeReason), judgeSecret)
	assert.NotContains(t, stripWS(artworks[0].SanitizedSVG), upSecret)
	var checksObj any
	require.NoError(t, json.Unmarshal([]byte(artworks[0].ChecksJSON), &checksObj))
	assertDecodedNoSecret(checksObj, "PandaArtwork.ChecksJSON")

	// R4-M02: Explicitly assert non-empty target line, model, and artwork sample BEFORE checking decoded fields!
	pubLines, err := agg.BuildPublicLines(context.Background(), false)
	require.NoError(t, err)
	require.Len(t, pubLines, 1, "public lines must contain the target virtual line")
	assert.Equal(t, "r4-line", pubLines[0].Slug)
	require.Len(t, pubLines[0].Models, 1, "public virtual line must contain target model")
	assert.Equal(t, "model-r4", pubLines[0].Models[0].Model)
	require.Len(t, pubLines[0].Models[0].PandaSamples, 1, "public model summary must contain the persisted artwork sample")

	pubJSON, err := json.Marshal(pubLines)
	require.NoError(t, err)
	var pubDecoded any
	require.NoError(t, json.Unmarshal(pubJSON, &pubDecoded))
	assertDecodedNoSecret(pubDecoded, "PublicVirtualLineDTO")

	// -------------------------------------------------------------------------
	// 2. R3-H01: Channel paused WHILE the 2nd live FetchLiveCredential refresh is in flight
	//    inside postWaitAuth must abort BEFORE HTTP spend (0 upstream hits!).
	// -------------------------------------------------------------------------
	var r3h01UpstreamHits atomic.Int32
	r3h01Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		r3h01UpstreamHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"model": "model-r4", "status": "completed", "output_text": `{}`})
	}))
	defer r3h01Srv.Close()

	enteredRefresh := make(chan struct{})
	releaseRefresh := make(chan struct{})
	blkReader := &blockingCredentialReader{
		fakeSub2Reader: fakeSub2Reader{
			creds: map[int64]*sub2.LiveCredential{
				6601: {AccountID: 6601, Platform: "openai", AccountType: "apikey", Status: "active", Schedulable: true, BaseURL: r3h01Srv.URL, APIKey: upSecret, ExpiresAt: &expFuture},
			},
		},
		onFetch: func(callNum int32) {
			if callNum == 2 {
				close(enteredRefresh)
				<-releaseRefresh
			}
		},
	}
	oaFast := probe.NewOpenAIClientWithOptions(probe.OpenAIClientOptions{
		Timeout: 5 * time.Second, AllowInsecureHTTP: true, StartGap: 5 * time.Millisecond,
	})
	runnerRefresh := NewProbeRunner(gdb, cipher, blkReader, oaFast, fakeSVGRenderer{}, jc, 4)
	runnerRefresh.credRefreshAfter = 1 * time.Nanosecond // force 2nd FetchLiveCredential inside postWaitAuth

	doneRefresh := make(chan error, 1)
	go func() {
		_, e := runnerRefresh.RunChannelProbe(context.Background(), ch.ID, "candy", false)
		doneRefresh <- e
	}()
	<-enteredRefresh
	// Admin pauses channel WHILE the 2nd read-only FetchLiveCredential is blocked!
	require.NoError(t, gdb.Model(&ch).Update("probe_enabled", false).Error)
	close(releaseRefresh)

	errRefresh := <-doneRefresh
	require.ErrorIs(t, errRefresh, ErrProbeSkipped, "pausing channel during live credential refresh must abort with ErrProbeSkipped")
	assert.Equal(t, int32(2), blkReader.calls.Load(), "must have performed both initial and refresh credential reads")
	assert.Equal(t, int32(0), r3h01UpstreamHits.Load(), "upstream must receive 0 HTTP requests when authorization expires during refresh")
}

func TestPublicArtworks24hTimelineSampleIDsAndOnDemandFetch(t *testing.T) {
	gdb, err := db.Open(&config.Config{
		DatabaseDriver: "sqlite",
		DatabaseDSN:    ":memory:",
	})
	require.NoError(t, err)

	src := model.Sub2Source{Name: "s-art24", BaseURL: "http://sub2", ReadonlyPGDSNEnc: "enc", Enabled: true}
	require.NoError(t, gdb.Create(&src).Error)
	policy := model.Sub2GroupPolicy{
		SourceID: src.ID, Sub2GroupID: 77, GroupName: "g-art", DisplayAlias: "G-Art", Platform: "openai",
		Sub2Status: "active", TargetModel: "gpt-6.3-astra", APIMode: "responses", ReasoningEffort: "medium",
		ScheduleMode: "interval", IntervalMinutes: 60, WindowStart: "09:00", WindowEnd: "23:00",
		FixedTimesJSON: "[]", ExcludeKeywordsJSON: "[]", NewAPIChannelIDsJSON: "[]",
		EnablePandaProbe: true, PandaIntervalMinutes: 60, OnlyAPIKey: true, OnlySchedulable: true, Enabled: true,
	}
	require.NoError(t, gdb.Create(&policy).Error)
	now := time.Now().UTC()
	ch := model.ChannelConfig{
		SourceID: src.ID, Sub2GroupID: 77, Sub2AccountID: 7701, Name: "ch-art", AccountType: "apikey",
		Sub2Status: "active", Sub2Schedulable: true, Weight: 10, ProbeEnabled: true, LastStatus: "healthy",
		LastScore: 95, LastProbedModel: "gpt-6.3-astra", LastProbedAt: &now, RedFlagsJSON: "[]",
	}
	require.NoError(t, gdb.Create(&ch).Error)
	line := model.VirtualLine{
		Slug: "art-line", Name: "Art Line", Badge: "Pro", VisibleToPublic: true,
		HealthyWeightThreshold: 0.7, HealthyScoreThreshold: 85,
	}
	require.NoError(t, gdb.Create(&line).Error)
	require.NoError(t, gdb.Create(&model.VirtualLineBinding{
		VirtualLineID: line.ID, PolicyID: policy.ID, Sub2GroupID: 77, Weight: 10, IncludeInPublic: true,
	}).Error)

	// Create 5 artworks within 24h + 1 artwork 30h ago (outside 24h window but still in timeline).
	for i := 0; i < 6; i++ {
		uid := fmt.Sprintf("run-art-%d", i)
		ts := now.Add(-time.Duration(i*2+1) * time.Hour)
		if i == 5 {
			ts = now.Add(-30 * time.Hour)
		}
		require.NoError(t, gdb.Create(&model.ProbeRun{
			RunUID: uid, SourceID: src.ID, Sub2GroupID: 77, ChannelID: ch.ID, Sub2AccountID: 7701,
			Suite: "panda", TriggerType: "manual", RequestedModel: "gpt-6.3-astra", Verdict: "pass",
			TotalScore: 95, PandaScore: 95, ReasoningTokens: 300, RedFlagsJSON: "[]", SnapshotJSON: "{}",
			CreatedAt: ts,
		}).Error)
		require.NoError(t, gdb.Create(&model.PandaArtwork{
			RunUID: uid, Sub2GroupID: 77, ChannelID: ch.ID, Model: "gpt-6.3-astra",
			SceneTitle: fmt.Sprintf("作品 %d", i), SceneSubtitle: "副标题", RequiredProps: "命题",
			Passed: true, Score: 95, SVGElementsCount: 40, ReasoningTokens: 300, OutputTokens: 500,
			SanitizedSVG: fmt.Sprintf("<svg viewBox='0 0 800 500'><rect id='r%d'/></svg>", i),
			ChecksJSON:   "[]", CreatedAt: ts,
		}).Error)
	}

	agg := NewAggregatorService(gdb, time.UTC)
	lines, err := agg.BuildPublicLines(context.Background(), false)
	require.NoError(t, err)
	require.Len(t, lines, 1)
	require.Len(t, lines[0].Models, 1)
	m := lines[0].Models[0]

	// 24h window returns the 5 recent artworks (not 3), with SVG inlined for top 3 and lazy for the rest.
	assert.Equal(t, "24h", m.PandaSamplesWindow)
	require.Len(t, m.PandaSamples, 5)
	assert.NotEmpty(t, m.PandaSamples[0].SanitizedSVG)
	assert.NotEmpty(t, m.PandaSamples[2].SanitizedSVG)
	assert.Empty(t, m.PandaSamples[3].SanitizedSVG)
	assert.Empty(t, m.PandaSamples[4].SanitizedSVG)

	// All 6 timeline dots (including the 30h-old one) carry sampleId.
	require.Len(t, m.PandaTimeline60, 6)
	for _, dot := range m.PandaTimeline60 {
		assert.NotEmpty(t, dot.SampleID, "timeline dot %s should carry sampleId", dot.ID)
	}

	// On-demand GetPublicArtwork loads the 30h-old artwork with full SVG.
	oldArt, err := agg.GetPublicArtwork(context.Background(), "art-line", "run-art-5")
	require.NoError(t, err)
	assert.Equal(t, "run-art-5", oldArt.ID)
	assert.Contains(t, oldArt.SanitizedSVG, "id='r5'")

	// Excluded channel or hidden line returns ErrPublicArtworkNotFound.
	require.NoError(t, gdb.Model(&ch).Update("excluded_from_public", true).Error)
	_, err = agg.GetPublicArtwork(context.Background(), "art-line", "run-art-5")
	require.ErrorIs(t, err, ErrPublicArtworkNotFound)
}

func TestAggregatorRollupStaggeredCandyRoundMergesIntoOneDot(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	line := model.VirtualLine{HealthyWeightThreshold: 0.70, HealthyScoreThreshold: 85}
	base := time.Date(2026, 12, 29, 8, 0, 0, 0, loc).UTC()

	// Round 1 (120m interval, 4 staggered channels at 08:00, 08:30, 09:00, 09:30)
	// with an interleaved manual probe at 08:45, followed by Round 2 at 10:00 & 10:30.
	runs := []model.ProbeRun{
		{RunUID: "r1-ch1", ChannelID: 1, Suite: "candy", CycleID: "p1-c-1", TriggerType: "scheduled", Verdict: "pass", TotalScore: 98, ReasoningTokens: 400, CreatedAt: base},
		{RunUID: "r1-ch2", ChannelID: 2, Suite: "candy", CycleID: "p1-c-2", TriggerType: "scheduled", Verdict: "pass", TotalScore: 96, ReasoningTokens: 380, CreatedAt: base.Add(30 * time.Minute)},
		{RunUID: "manual-1", ChannelID: 1, Suite: "candy", CycleID: "", TriggerType: "manual", Verdict: "pass", TotalScore: 100, ReasoningTokens: 420, CreatedAt: base.Add(45 * time.Minute)},
		{RunUID: "r1-ch3", ChannelID: 3, Suite: "candy", CycleID: "p1-c-3", TriggerType: "scheduled", Verdict: "pass", TotalScore: 94, ReasoningTokens: 360, CreatedAt: base.Add(60 * time.Minute)},
		{RunUID: "r1-ch4", ChannelID: 4, Suite: "candy", CycleID: "p1-c-4", TriggerType: "scheduled", Verdict: "degraded", TotalScore: 60, ReasoningTokens: 20, CreatedAt: base.Add(90 * time.Minute)},
		// Round 2: ch1 cycles back -> starts a new round; 1 pass + 1 degraded => 50% < 70% => fail (yellow)
		{RunUID: "r2-ch1", ChannelID: 1, Suite: "candy", CycleID: "p1-c-5", TriggerType: "scheduled", Verdict: "pass", TotalScore: 95, ReasoningTokens: 350, CreatedAt: base.Add(120 * time.Minute)},
		{RunUID: "r2-ch2", ChannelID: 2, Suite: "candy", CycleID: "p1-c-6", TriggerType: "scheduled", Verdict: "degraded", TotalScore: 55, ReasoningTokens: 10, CreatedAt: base.Add(150 * time.Minute)},
	}

	tl, passCnt := rollupSuiteTimelineWithWindow(runs, loc, nil, line, 30, 120*time.Minute)
	require.Len(t, tl, 3, "2 staggered rounds + 1 manual spot-check must produce 3 timeline dots")
	assert.Equal(t, 2, passCnt)

	// Dot 0: Round 1 (3/4 = 75% pass, avg score = 87.0 >= 85 -> pass)
	assert.Equal(t, "08:00", tl[0].TimeLabel)
	assert.Equal(t, "pass", tl[0].Status)
	assert.Equal(t, 87.0, tl[0].Score)
	assert.Contains(t, tl[0].Summary, "本轮错峰多节点汇总（08:00–09:30）")
	assert.Contains(t, tl[0].Summary, "通过率 75%")
	assert.NotContains(t, tl[0].Summary, "4 个", "must not leak exact upstream channel count")

	// Dot 1: Interleaved manual run stays distinct
	assert.Equal(t, "08:45", tl[1].TimeLabel)
	assert.Equal(t, "pass", tl[1].Status)

	// Dot 2: Round 2 (1/2 = 50% -> fail)
	assert.Equal(t, "10:00", tl[2].TimeLabel)
	assert.Equal(t, "fail", tl[2].Status)
	assert.Contains(t, tl[2].Summary, "本轮错峰多节点汇总（10:00–10:30）")
}

func TestSVGReviewGateAndAlternateChannelPromptRetry(t *testing.T) {
	gdb, err := db.Open(&config.Config{
		DatabaseDriver: "sqlite",
		DatabaseDSN:    ":memory:",
	})
	require.NoError(t, err)
	cipher := crypto.NewCipher("unit-test-key-32-bytes-minimum!!")
	encDSN, err := cipher.Encrypt("postgres://sub2_ro:secret@sub2api-postgres:5432/sub2api")
	require.NoError(t, err)

	// 1st call (ch1): low output_tokens (1200 <= 2000) -> pending_review + triggers retry on ch2 with a different prompt.
	// 2nd call (ch2): high output_tokens (3200 > 2000) -> still pending_review (retry_require_manual_review=true), NO 3rd call.
	var callNum atomic.Int32
	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := callNum.Add(1)
		outTok := 1200
		if n == 2 {
			outTok = 3200
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model":       "gpt-6.3-astra",
			"status":      "completed",
			"output_text": buildValidMockSVG(),
			"usage": map[string]any{
				"input_tokens":  150,
				"output_tokens": outTok,
				"output_tokens_details": map[string]any{
					"reasoning_tokens": 350,
				},
			},
		})
	}))
	defer upstreamSrv.Close()

	src := model.Sub2Source{Name: "rev-sub2", BaseURL: "http://sub2", ReadonlyPGDSNEnc: encDSN, Enabled: true}
	require.NoError(t, gdb.Create(&src).Error)
	fakeReader := &fakeSub2Reader{
		groups: []sub2.GroupMeta{{ID: 88, Name: "group-88", Platform: "openai", Status: "active"}},
		accounts: []sub2.AccountMeta{
			{AccountID: 881, GroupID: 88, Name: "ch-A", Platform: "openai", AccountType: "apikey", Status: "active", Schedulable: true, BaseURLDisplay: upstreamSrv.URL},
			{AccountID: 882, GroupID: 88, Name: "ch-B", Platform: "openai", AccountType: "apikey", Status: "active", Schedulable: true, BaseURLDisplay: upstreamSrv.URL},
		},
		creds: map[int64]*sub2.LiveCredential{
			881: {AccountID: 881, Platform: "openai", AccountType: "apikey", Status: "active", Schedulable: true, BaseURL: upstreamSrv.URL, APIKey: "sk-a"},
			882: {AccountID: 882, Platform: "openai", AccountType: "apikey", Status: "active", Schedulable: true, BaseURL: upstreamSrv.URL, APIKey: "sk-b"},
		},
	}
	syncSvc := NewSyncService(gdb, cipher, fakeReader)
	_, err = syncSvc.SyncSource(context.Background(), src.ID)
	require.NoError(t, err)

	require.NoError(t, gdb.Model(&model.Sub2GroupPolicy{}).Where("sub2_group_id = ?", 88).Updates(map[string]any{
		"target_model":           "gpt-6.3-astra",
		"schedule_mode":          "interval",
		"interval_minutes":       120,
		"enable_panda_probe":     true,
		"panda_interval_minutes": 60,
		"panda_sample_mode":      "rotate",
		"enabled":                true,
	}).Error)
	require.NoError(t, gdb.Model(&model.ChannelConfig{}).Where("sub2_group_id = ?", 88).Update("probe_enabled", true).Error)

	vl := model.VirtualLine{
		Slug: "rev-line", Name: "Rev Line", VisibleToPublic: true,
		HealthyWeightThreshold: 0.70, HealthyScoreThreshold: 85,
	}
	require.NoError(t, gdb.Create(&vl).Error)
	require.NoError(t, gdb.Create(&model.VirtualLineBinding{
		VirtualLineID: vl.ID, Sub2GroupID: 88, Weight: 100, IncludeInPublic: true,
	}).Error)

	agg := NewAggregatorService(gdb, time.UTC)
	oa := probe.NewOpenAIClientWithOptions(probe.OpenAIClientOptions{
		Timeout: 5 * time.Second, AllowInsecureHTTP: true, StartGap: 5 * time.Millisecond,
	})
	runner := NewProbeRunner(gdb, cipher, fakeReader, oa, nil, nil, 4)
	runner.SetAggregator(agg)
	sched := NewScheduler(gdb, runner, syncSvc, time.UTC, 2, 30)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sched.Start(ctx)
	// Prevent candy from firing during this test by setting LastCandyScheduledAt to now
	now := time.Now().UTC()
	require.NoError(t, gdb.Model(&model.Sub2GroupPolicy{}).Where("sub2_group_id = ?", 88).Update("last_candy_scheduled_at", &now).Error)
	sched.evaluateDueProbes(ctx, now)

	require.Eventually(t, func() bool {
		var cnt int64
		gdb.Model(&model.ProbeRun{}).Where("suite = ?", "panda").Count(&cnt)
		return cnt == 2
	}, 5*time.Second, 25*time.Millisecond)
	time.Sleep(100 * time.Millisecond)

	var pandaRuns []model.ProbeRun
	require.NoError(t, gdb.Where("suite = ?", "panda").Order("attempt_no ASC, id ASC").Find(&pandaRuns).Error)
	require.Len(t, pandaRuns, 2, "must execute exactly attempt 1 + 1 retry (never infinite loop)")

	r1, r2 := pandaRuns[0], pandaRuns[1]
	assert.Equal(t, 1, r1.AttemptNo)
	assert.Equal(t, 2, r2.AttemptNo)
	assert.Equal(t, "pending_review", r1.ReviewStatus)
	assert.Equal(t, "pending_review", r2.ReviewStatus)
	assert.NotEmpty(t, r1.ReviewGroupID)
	assert.Equal(t, r1.ReviewGroupID, r2.ReviewGroupID, "attempt 1 and 2 must share review_group_id")
	assert.Equal(t, r1.RunUID, r2.ParentRunUID)
	assert.NotEqual(t, r1.ChannelID, r2.ChannelID, "retry must switch to a different channel in the same group")
	assert.NotEqual(t, r1.PromptID, r2.PromptID, "retry must switch to a different SVG prompt")
	assert.Equal(t, "review_retry", r2.TriggerType)

	// H1: Neither pending_review attempt may leak into public gallery, timeline, score, or healthy channel pool!
	var ch1State, ch2State model.ChannelConfig
	require.NoError(t, gdb.First(&ch1State, r1.ChannelID).Error)
	require.NoError(t, gdb.First(&ch2State, r2.ChannelID).Error)
	assert.NotEqual(t, "healthy", ch1State.LastStatus, "unapproved panda run must not mark channel healthy")
	assert.Equal(t, 0.0, ch1State.LastScore, "unapproved panda run must not set public rolling score")
	assert.NotNil(t, ch1State.LastPandaProbedAt, "real panda probe timestamp must still be recorded for rotation")
	assert.NotEqual(t, "healthy", ch2State.LastStatus)
	assert.NotNil(t, ch2State.LastPandaProbedAt)

	pubLines, err := agg.BuildPublicLines(context.Background(), false)
	require.NoError(t, err)
	require.Len(t, pubLines, 1)
	assert.Empty(t, pubLines[0].Models, "line with only pending_review panda runs must not publish fake score or samples")
	_, err = agg.GetPublicArtwork(context.Background(), "rev-line", r2.RunUID)
	require.ErrorIs(t, err, ErrPublicArtworkNotFound)

	// Manual probe with <= 2000 tokens also enters pending_review and does NOT trigger auto-retry.
	manualRun, err := runner.RunChannelProbe(context.Background(), r1.ChannelID, "panda", true)
	require.NoError(t, err)
	assert.Equal(t, "pending_review", manualRun.ReviewStatus)
	assert.Equal(t, 1, manualRun.AttemptNo)
	assert.False(t, runner.ShouldScheduleSVGReviewRetry(context.Background(), manualRun), "manual low-token SVG probe must NOT auto-retry")
}

func TestSVGReviewSinglePromptSkipFinalizedGuardAndUsageInconsistency(t *testing.T) {
	gdb, err := db.Open(&config.Config{
		DatabaseDriver: "sqlite",
		DatabaseDSN:    ":memory:",
	})
	require.NoError(t, err)
	cipher := crypto.NewCipher("unit-test-key-32-bytes-minimum!!")
	encDSN, err := cipher.Encrypt("postgres://sub2_ro:secret@sub2api-postgres:5432/sub2api")
	require.NoError(t, err)

	// Keep ONLY 1 enabled SVG prompt in the library (H2).
	require.NoError(t, gdb.Where("1 = 1").Delete(&model.SVGPrompt{}).Error)
	onlyPrompt := model.SVGPrompt{Title: "唯一词", Content: "draw", Enabled: true, SortOrder: 10}
	require.NoError(t, gdb.Create(&onlyPrompt).Error)

	var hits atomic.Int32
	var inconsistentMode atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		outTok, reasonTok := 1200, 300
		if inconsistentMode.Load() {
			outTok, reasonTok = 2500, 3000 // M8: reasoning > output!
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "gpt-6.3-astra", "status": "completed", "output_text": buildValidMockSVG(),
			"usage": map[string]any{"input_tokens": 100, "output_tokens": outTok, "output_tokens_details": map[string]any{"reasoning_tokens": reasonTok}},
		})
	}))
	defer srv.Close()

	src := model.Sub2Source{Name: "s-h2", BaseURL: "http://sub2", ReadonlyPGDSNEnc: encDSN, Enabled: true}
	require.NoError(t, gdb.Create(&src).Error)
	fakeReader := &fakeSub2Reader{
		groups: []sub2.GroupMeta{{ID: 89, Name: "group-89", Platform: "openai", Status: "active"}},
		accounts: []sub2.AccountMeta{
			{AccountID: 891, GroupID: 89, Name: "ch-1", Platform: "openai", AccountType: "apikey", Status: "active", Schedulable: true, BaseURLDisplay: srv.URL},
			{AccountID: 892, GroupID: 89, Name: "ch-2", Platform: "openai", AccountType: "apikey", Status: "active", Schedulable: true, BaseURLDisplay: srv.URL},
		},
		creds: map[int64]*sub2.LiveCredential{
			891: {AccountID: 891, Platform: "openai", AccountType: "apikey", Status: "active", Schedulable: true, BaseURL: srv.URL, APIKey: "sk-1"},
			892: {AccountID: 892, Platform: "openai", AccountType: "apikey", Status: "active", Schedulable: true, BaseURL: srv.URL, APIKey: "sk-2"},
		},
	}
	syncSvc := NewSyncService(gdb, cipher, fakeReader)
	_, err = syncSvc.SyncSource(context.Background(), src.ID)
	require.NoError(t, err)
	require.NoError(t, gdb.Model(&model.Sub2GroupPolicy{}).Where("sub2_group_id = ?", 89).Updates(map[string]any{
		"target_model": "gpt-6.3-astra", "schedule_mode": "interval", "interval_minutes": 120,
		"enable_panda_probe": true, "panda_interval_minutes": 60, "panda_sample_mode": "rotate", "enabled": true,
	}).Error)
	require.NoError(t, gdb.Model(&model.ChannelConfig{}).Where("sub2_group_id = ?", 89).Update("probe_enabled", true).Error)

	oa := probe.NewOpenAIClientWithOptions(probe.OpenAIClientOptions{Timeout: 5 * time.Second, AllowInsecureHTTP: true, StartGap: 5 * time.Millisecond})
	runner := NewProbeRunner(gdb, cipher, fakeReader, oa, nil, nil, 4)
	sched := NewScheduler(gdb, runner, syncSvc, time.UTC, 2, 30)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sched.Start(ctx)
	now := time.Now().UTC()
	require.NoError(t, gdb.Model(&model.Sub2GroupPolicy{}).Where("sub2_group_id = ?", 89).Update("last_candy_scheduled_at", &now).Error)
	sched.evaluateDueProbes(ctx, now)

	require.Eventually(t, func() bool {
		var cnt int64
		gdb.Model(&model.ProbeRun{}).Where("suite = ?", "panda").Count(&cnt)
		return cnt == 1
	}, 5*time.Second, 25*time.Millisecond)
	time.Sleep(150 * time.Millisecond)

	// H2: Single-prompt library must NOT spend a 2nd upstream call repeating the same prompt!
	assert.Equal(t, int32(1), hits.Load(), "single-prompt library must skip paid retry")
	var firstRun model.ProbeRun
	require.NoError(t, gdb.Where("suite = ?", "panda").First(&firstRun).Error)
	assert.Contains(t, firstRun.ReviewReason, "暂无其他已启用提示词")

	// Add a 2nd prompt so we can test H5 & M8.
	secondPrompt := model.SVGPrompt{Title: "第二词", Content: "draw2", Enabled: true, SortOrder: 20}
	require.NoError(t, gdb.Create(&secondPrompt).Error)

	// H5: If parent run was already rejected before attempt 2 starts, attempt 2 aborts with ErrProbeSkipped (0 spend).
	require.NoError(t, gdb.Model(&firstRun).Update("review_status", "rejected").Error)
	var ch2 model.ChannelConfig
	require.NoError(t, gdb.Where("sub2_account_id = ?", 892).First(&ch2).Error)
	_, retryErr := runner.RunChannelProbeWithMeta(context.Background(), ch2.ID, "panda", false, nil, ProbeExecMeta{
		TriggerType:     "review_retry",
		ExcludePromptID: onlyPrompt.ID,
		ReviewGroupID:   firstRun.ReviewGroupID,
		AttemptNo:       2,
		ParentRunUID:    firstRun.RunUID,
	})
	require.ErrorIs(t, retryErr, ErrProbeSkipped, "retry for already-rejected parent must abort with 0 spend")
	assert.Equal(t, int32(1), hits.Load(), "aborted retry must not hit upstream")

	// M8: Contradictory usage (output_tokens=2500 < reasoning_tokens=3000) must NOT auto-approve!
	inconsistentMode.Store(true)
	incRun, err := runner.RunChannelProbe(context.Background(), ch2.ID, "panda", true)
	require.NoError(t, err)
	assert.Equal(t, "pending_review", incRun.ReviewStatus, "inconsistent usage must never auto-approve")
	assert.Contains(t, ParseStringSliceJSON(incRun.RedFlagsJSON), "usage_tokens_inconsistent")

	// R2-M2: A scheduled run that entered pending_review due to svg_review_config_error must NEVER trigger paid retry after DB recovers.
	cfgErrRun := &model.ProbeRun{
		Suite:         "panda",
		TriggerType:   "scheduled",
		AttemptNo:     1,
		ReviewStatus:  "pending_review",
		ReviewGroupID: "rev_cfg_err",
		RedFlagsJSON:  MarshalStringSliceJSON([]string{"svg_review_config_error"}),
	}
	assert.False(t, runner.ShouldScheduleSVGReviewRetry(context.Background(), cfgErrRun), "svg_review_config_error must suppress paid retry")

	// R2-H1: applyFinalizedGroupGuardTx archives attempt 2 when parent run was already rejected in DB.
	attempt2Run := &model.ProbeRun{
		RunUID:        "att2-guard-test",
		Suite:         "panda",
		AttemptNo:     2,
		ParentRunUID:  firstRun.RunUID,
		ReviewGroupID: firstRun.ReviewGroupID,
		ReviewStatus:  "auto_approved",
	}
	attempt2Art := &model.PandaArtwork{
		RunUID:        "att2-guard-test",
		AttemptNo:     2,
		ParentRunUID:  firstRun.RunUID,
		ReviewGroupID: firstRun.ReviewGroupID,
		ReviewStatus:  "auto_approved",
	}
	require.NoError(t, gdb.Transaction(func(tx *gorm.DB) error {
		return applyFinalizedGroupGuardTx(tx, attempt2Run, attempt2Art, time.Now().UTC())
	}))
	assert.Equal(t, "rejected", attempt2Run.ReviewStatus)
	assert.Equal(t, "rejected", attempt2Art.ReviewStatus)
}
