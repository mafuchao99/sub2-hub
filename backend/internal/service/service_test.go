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
				"output_tokens": 300,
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
				"output_tokens": 300,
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
				"output_tokens": 300,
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
		LastStatus: "healthy", LastScore: 95, LastProbedAt: &now, RedFlagsJSON: "[]",
	}).Error)
	require.NoError(t, gdb.Create(&model.ChannelConfig{
		SourceID: src2.ID, Sub2GroupID: 10, Sub2AccountID: 2, Name: "c2", AccountType: "apikey",
		Sub2Status: "active", Sub2Schedulable: true, Weight: 50, ProbeEnabled: true,
		LastStatus: "healthy", LastScore: 99, LastProbedAt: &now, RedFlagsJSON: "[]",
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
			"usage": map[string]any{"input_tokens": 100, "output_tokens": 200, "output_tokens_details": map[string]any{"reasoning_tokens": 120}},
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
		spec, selErr := runner.selectSVGPrompt(context.Background())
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
		spec, selErr := runner.selectSVGPrompt(context.Background())
		require.NoError(t, selErr)
		gotSeq = append(gotSeq, spec.Prompt)
	}
	assert.Equal(t, []string{"prompt-1", "prompt-3", "prompt-4", "prompt-1"}, gotSeq)

	// 3. Random subset mode (only p1 and p4)
	subsetJSON, _ := json.Marshal([]uint{p1.ID, p2.ID, p4.ID})
	require.NoError(t, gdb.Model(&model.SVGPromptConfig{}).Where("1 = 1").Updates(map[string]any{
		"selection_mode":           "random_subset",
		"selected_prompt_ids_json": string(subsetJSON),
	}).Error)
	for i := 0; i < 12; i++ {
		spec, selErr := runner.selectSVGPrompt(context.Background())
		require.NoError(t, selErr)
		assert.Contains(t, []string{"prompt-1", "prompt-4"}, spec.Prompt)
	}

	// 4. All disabled -> ErrProbeSkipped (0 spend)
	require.NoError(t, gdb.Model(&model.SVGPrompt{}).Where("1 = 1").Update("enabled", false).Error)
	_, selErr := runner.selectSVGPrompt(context.Background())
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
	assert.Contains(t, timeline[0].Summary, "同批次 8 个上游汇总：7/8 通过")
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
