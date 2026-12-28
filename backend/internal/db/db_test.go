package db

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"sub2-hub/internal/config"
	"sub2-hub/internal/model"
)

func TestValidatePostgresIdentityFailClosed(t *testing.T) {
	// Rejects sub2api business DB name regardless of table counts (R2-B02).
	require.Error(t, validatePostgresIdentity("sub2api", 0))
	require.Error(t, validatePostgresIdentity("SUB2API", 0))
	require.Error(t, validatePostgresIdentity("", 0))

	// Rejects any aliased DB containing sub2api's 3 business tables EVEN IF hub tables were previously created there (R2-B02).
	require.Error(t, validatePostgresIdentity("prod_shared", 3))

	// Accepts a dedicated sub2-hub database.
	require.NoError(t, validatePostgresIdentity("sub2_hub", 0))
	require.NoError(t, validatePostgresIdentity("sub2_hub", 1))

	// verifySafeOwnPostgresIdentity must fail closed (never swallow query errors) when SQL fails (R2-B02).
	gdb, err := Open(&config.Config{DatabaseDriver: "sqlite", DatabaseDSN: ":memory:"})
	require.NoError(t, err)
	// SQLite lacks current_database() & information_schema.tables, so query errors MUST be propagated!
	require.Error(t, verifySafeOwnPostgresIdentity(gdb))
}

func TestBackfillLegacyChannelModelsUpgradesSafely(t *testing.T) {
	gdb, err := Open(&config.Config{DatabaseDriver: "sqlite", DatabaseDSN: ":memory:"})
	require.NoError(t, err)

	src := model.Sub2Source{Name: "legacy-src", Enabled: true}
	require.NoError(t, gdb.Create(&src).Error)

	// Policy 1 switched from model-A to model-B BEFORE upgrade (R2-H02 / TEST-20).
	pSwitched := model.Sub2GroupPolicy{
		SourceID: src.ID, Sub2GroupID: 1, GroupName: "g-switched", DisplayAlias: "G-Switched", Platform: "openai",
		TargetModel: "model-B", APIMode: "responses", ReasoningEffort: "high", ScheduleMode: "interval",
		IntervalMinutes: 60, WindowStart: "00:00", WindowEnd: "23:59", FixedTimesJSON: "[]",
		PandaIntervalMinutes: 120, PandaSampleMode: "rotate", OnlyAPIKey: true, OnlySchedulable: true,
		NewChannelPolicy: "manual", ExcludeKeywordsJSON: "[]", NewAPIChannelIDsJSON: "[]", Enabled: true,
	}
	// Policy 2 kept model-A unchanged.
	pSame := model.Sub2GroupPolicy{
		SourceID: src.ID, Sub2GroupID: 2, GroupName: "g-same", DisplayAlias: "G-Same", Platform: "openai",
		TargetModel: "model-A", APIMode: "responses", ReasoningEffort: "high", ScheduleMode: "interval",
		IntervalMinutes: 60, WindowStart: "00:00", WindowEnd: "23:59", FixedTimesJSON: "[]",
		PandaIntervalMinutes: 120, PandaSampleMode: "rotate", OnlyAPIKey: true, OnlySchedulable: true,
		NewChannelPolicy: "manual", ExcludeKeywordsJSON: "[]", NewAPIChannelIDsJSON: "[]", Enabled: true,
	}
	require.NoError(t, gdb.Create(&pSwitched).Error)
	require.NoError(t, gdb.Create(&pSame).Error)

	now := time.Now().UTC()
	chSwitched := model.ChannelConfig{
		SourceID: src.ID, Sub2GroupID: 1, Sub2AccountID: 101, Name: "ch-switched", AccountType: "apikey",
		Sub2Status: "active", Sub2Schedulable: true, Weight: 50, ProbeEnabled: true,
		LastStatus: "healthy", LastScore: 95, LastProbedModel: "", LastProbedAt: &now, RedFlagsJSON: "[]",
	}
	chSame := model.ChannelConfig{
		SourceID: src.ID, Sub2GroupID: 2, Sub2AccountID: 102, Name: "ch-same", AccountType: "apikey",
		Sub2Status: "active", Sub2Schedulable: true, Weight: 50, ProbeEnabled: true,
		LastStatus: "healthy", LastScore: 94, LastProbedModel: "", LastProbedAt: &now, RedFlagsJSON: "[]",
	}
	chNoHistory := model.ChannelConfig{
		SourceID: src.ID, Sub2GroupID: 2, Sub2AccountID: 103, Name: "ch-no-history", AccountType: "apikey",
		Sub2Status: "active", Sub2Schedulable: true, Weight: 50, ProbeEnabled: true,
		LastStatus: "healthy", LastScore: 90, LastProbedModel: "", LastProbedAt: &now, RedFlagsJSON: "[]",
	}
	require.NoError(t, gdb.Create(&chSwitched).Error)
	require.NoError(t, gdb.Create(&chSame).Error)
	require.NoError(t, gdb.Create(&chNoHistory).Error)

	// Historical runs were both model-A.
	require.NoError(t, gdb.Create(&model.ProbeRun{
		RunUID: "pr_leg_1", ChannelID: chSwitched.ID, Sub2GroupID: 1, Suite: "candy",
		RequestedModel: "model-A", Verdict: "pass", TotalScore: 95, CreatedAt: now,
	}).Error)
	require.NoError(t, gdb.Create(&model.ProbeRun{
		RunUID: "pr_leg_2", ChannelID: chSame.ID, Sub2GroupID: 2, Suite: "candy",
		RequestedModel: "model-A", Verdict: "pass", TotalScore: 94, CreatedAt: now,
	}).Error)

	require.NoError(t, backfillLegacyChannelModels(gdb))

	var gotSwitched, gotSame, gotNoHist model.ChannelConfig
	require.NoError(t, gdb.First(&gotSwitched, chSwitched.ID).Error)
	require.NoError(t, gdb.First(&gotSame, chSame.ID).Error)
	require.NoError(t, gdb.First(&gotNoHist, chNoHistory.ID).Error)

	// Switched channel MUST be atomically reset to pending for model-B so old model-A score never leaks and model-B can write cleanly.
	assert.Equal(t, "pending", gotSwitched.LastStatus)
	assert.Equal(t, "model-B", gotSwitched.LastProbedModel)
	assert.Nil(t, gotSwitched.LastProbedAt)
	assert.Equal(t, 0.0, gotSwitched.LastScore)

	// Unchanged model-A channel keeps healthy status and gets attributed to model-A.
	assert.Equal(t, "healthy", gotSame.LastStatus)
	assert.Equal(t, "model-A", gotSame.LastProbedModel)
	assert.NotNil(t, gotSame.LastProbedAt)

	// Channel without historical runs cannot be verified -> reset to pending safely.
	assert.Equal(t, "pending", gotNoHist.LastStatus)
	assert.Nil(t, gotNoHist.LastProbedAt)
}
