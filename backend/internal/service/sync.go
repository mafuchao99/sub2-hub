package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"sub2-hub/internal/crypto"
	"sub2-hub/internal/model"
	"sub2-hub/internal/sub2"
)

type SyncResult struct {
	GroupsSynced   int       `json:"groups_synced"`
	AccountsSynced int       `json:"accounts_synced"`
	SyncedAt       time.Time `json:"synced_at"`
}

// SyncService synchronizes non-secret group & channel metadata from sub2api-postgres (READ ONLY).
type SyncService struct {
	db     *gorm.DB
	cipher *crypto.Cipher
	reader sub2.Reader

	mu          sync.Mutex
	sourceLocks map[uint]*sync.Mutex
}

func NewSyncService(db *gorm.DB, cipher *crypto.Cipher, reader sub2.Reader) *SyncService {
	return &SyncService{
		db:          db,
		cipher:      cipher,
		reader:      reader,
		sourceLocks: make(map[uint]*sync.Mutex),
	}
}

func (s *SyncService) getSourceLock(sourceID uint) *sync.Mutex {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.sourceLocks[sourceID]
	if !ok {
		m = &sync.Mutex{}
		s.sourceLocks[sourceID] = m
	}
	return m
}

// LockSource acquires the per-source lock shared between SyncSource and UpsertSource DSN rotations (R1-H06).
func (s *SyncService) LockSource(sourceID uint) func() {
	m := s.getSourceLock(sourceID)
	m.Lock()
	return m.Unlock
}

func (s *SyncService) SyncSource(ctx context.Context, sourceID uint) (*SyncResult, error) {
	// P1-14 / R1-H06: Serialize concurrent startup/periodic/manual syncs and DSN updates per source.
	unlock := s.LockSource(sourceID)
	defer unlock()

	var src model.Sub2Source
	if err := s.db.WithContext(ctx).First(&src, sourceID).Error; err != nil {
		return nil, fmt.Errorf("load source: %w", err)
	}
	origDSNEnc := src.ReadonlyPGDSNEnc
	dsn, err := s.cipher.Decrypt(origDSNEnc)
	if err != nil {
		return nil, fmt.Errorf("decrypt readonly dsn: %w", err)
	}
	if strings.TrimSpace(dsn) == "" {
		return nil, errors.New("source readonly postgres DSN is not configured")
	}

	groups, accounts, err := s.reader.ListOpenAIGroupsAndAccounts(ctx, dsn)
	if err != nil {
		_ = s.db.WithContext(ctx).Model(&src).Update("last_sync_error", scrubErrorText(err.Error(), dsn)).Error
		return nil, err
	}

	now := time.Now().UTC()

	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Re-verify source DSN has not changed before committing synced metadata (R1-H06).
		var liveSrc model.Sub2Source
		if err := tx.First(&liveSrc, src.ID).Error; err != nil {
			return err
		}
		if liveSrc.ReadonlyPGDSNEnc != origDSNEnc {
			return errors.New("source DSN changed during sync; aborting stale metadata commit")
		}
		// P1-13: Pre-load existing policies & channels once to eliminate N+1 queries and skip no-op writes.
		var allPolicies []model.Sub2GroupPolicy
		if err := tx.Where("source_id = ?", src.ID).Find(&allPolicies).Error; err != nil {
			return err
		}
		existingPolicyByGroup := make(map[int64]model.Sub2GroupPolicy, len(allPolicies))
		for _, p := range allPolicies {
			existingPolicyByGroup[p.Sub2GroupID] = p
		}

		policyByGroupID := make(map[int64]model.Sub2GroupPolicy, len(groups))
		seenGroups := make(map[int64]struct{}, len(groups))

		for _, g := range groups {
			seenGroups[g.ID] = struct{}{}
			gStatus := normalizeSub2Status(g.Status)

			existing, found := existingPolicyByGroup[g.ID]
			if !found {
				targetModel := "gpt-6.3-astra"
				if strings.TrimSpace(g.DefaultMappedModel) != "" {
					targetModel = strings.TrimSpace(g.DefaultMappedModel)
				}
				policy := model.Sub2GroupPolicy{
					SourceID:             src.ID,
					Sub2GroupID:          g.ID,
					GroupName:            g.Name,
					DisplayAlias:         g.Name,
					Platform:             g.Platform,
					Sub2Status:           gStatus,
					DefaultMappedModel:   g.DefaultMappedModel,
					TargetModel:          targetModel,
					APIMode:              "responses",
					ReasoningEffort:      "high",
					MinReasoningTokens:   80,
					ScheduleMode:         "window",
					IntervalMinutes:      30,
					WindowStart:          "09:00",
					WindowEnd:            "23:00",
					FixedTimesJSON:       `["09:00","14:00","20:00"]`,
					CandyPacingMode:      "stagger",
					EnablePandaProbe:     true,
					PandaIntervalMinutes: 120,
					PandaSampleMode:      "rotate",
					PandaCustomTheme:     "",
					OnlyAPIKey:           true,
					OnlySchedulable:      true,
					NewChannelPolicy:     "manual", // Safe default: zero unexpected upstream spend until opted in
					ExcludeKeywordsJSON:  `["测试","兜底","mini"]`,
					NewAPIChannelIDsJSON: `[]`,
					Enabled:              strings.EqualFold(gStatus, "active"),
				}
				if err := tx.Create(&policy).Error; err != nil {
					return err
				}
				policyByGroupID[g.ID] = policy
			} else {
				if existing.GroupName != g.Name ||
					existing.Platform != g.Platform ||
					existing.Sub2Status != gStatus ||
					existing.DefaultMappedModel != g.DefaultMappedModel {
					updates := map[string]any{
						"group_name":           g.Name,
						"platform":             g.Platform,
						"sub2_status":          gStatus,
						"default_mapped_model": g.DefaultMappedModel,
					}
					if err := tx.Model(&existing).Updates(updates).Error; err != nil {
						return err
					}
					existing.GroupName = g.Name
					existing.Platform = g.Platform
					existing.Sub2Status = gStatus
					existing.DefaultMappedModel = g.DefaultMappedModel
				}
				policyByGroupID[g.ID] = existing
			}
		}

		// Mark groups deleted from sub2api as removed and disable auto-probing (preserve historical runs).
		for _, p := range allPolicies {
			if _, ok := seenGroups[p.Sub2GroupID]; !ok {
				if p.Sub2Status != "removed" || p.Enabled {
					if err := tx.Model(&p).Updates(map[string]any{
						"sub2_status": "removed",
						"enabled":     false,
					}).Error; err != nil {
						return err
					}
				}
			}
		}

		var allExisting []model.ChannelConfig
		if err := tx.Where("source_id = ?", src.ID).Find(&allExisting).Error; err != nil {
			return err
		}
		existingChannelByKey := make(map[string]model.ChannelConfig, len(allExisting))
		for _, ch := range allExisting {
			existingChannelByKey[fmt.Sprintf("%d:%d", ch.Sub2GroupID, ch.Sub2AccountID)] = ch
		}

		// Upsert accounts per group; keep track of seen (groupID, accountID) pairs.
		seen := make(map[string]struct{}, len(accounts))
		for _, a := range accounts {
			k := fmt.Sprintf("%d:%d", a.GroupID, a.AccountID)
			seen[k] = struct{}{}
			policy := policyByGroupID[a.GroupID]
			aStatus := normalizeSub2Status(a.Status)

			existing, found := existingChannelByKey[k]
			if !found {
				autoEnable := policy.NewChannelPolicy == "auto" &&
					sub2.IsDirectAPIKeyType(a.AccountType) &&
					a.Schedulable &&
					strings.EqualFold(aStatus, "active")

				ch := model.ChannelConfig{
					SourceID:           src.ID,
					Sub2GroupID:        a.GroupID,
					Sub2AccountID:      a.AccountID,
					Name:               a.Name,
					AccountType:        a.AccountType,
					BaseURLDisplay:     a.BaseURLDisplay,
					ProxyLabel:         a.ProxyLabel,
					ModelMappingHint:   a.ModelMappingHint,
					Sub2Status:         aStatus,
					Sub2Schedulable:    a.Schedulable,
					Weight:             50,
					ProbeEnabled:       autoEnable,
					ExcludedFromPublic: false,
					LastStatus:         "skipped",
					RedFlagsJSON:       "[]",
				}
				if err := tx.Create(&ch).Error; err != nil {
					return err
				}
			} else if existing.Name != a.Name ||
				existing.AccountType != a.AccountType ||
				existing.BaseURLDisplay != a.BaseURLDisplay ||
				existing.ProxyLabel != a.ProxyLabel ||
				existing.ModelMappingHint != a.ModelMappingHint ||
				existing.Sub2Status != aStatus ||
				existing.Sub2Schedulable != a.Schedulable {
				if err := tx.Model(&existing).Updates(map[string]any{
					"name":               a.Name,
					"account_type":       a.AccountType,
					"base_url_display":   a.BaseURLDisplay,
					"proxy_label":        a.ProxyLabel,
					"model_mapping_hint": a.ModelMappingHint,
					"sub2_status":        aStatus,
					"sub2_schedulable":   a.Schedulable,
				}).Error; err != nil {
					return err
				}
			}
		}

		// Mark channels no longer in sub2api group as unschedulable/disabled (do not delete historical probe runs).
		for _, ch := range allExisting {
			if _, ok := seen[fmt.Sprintf("%d:%d", ch.Sub2GroupID, ch.Sub2AccountID)]; !ok {
				if ch.Sub2Status != "removed" || ch.Sub2Schedulable {
					if err := tx.Model(&ch).Updates(map[string]any{
						"sub2_status":      "removed",
						"sub2_schedulable": false,
					}).Error; err != nil {
						return err
					}
				}
			}
		}

		return tx.Model(&src).Updates(map[string]any{
			"synced_groups":   len(groups),
			"synced_accounts": len(accounts),
			"last_sync_error": "",
			"last_synced_at":  now,
		}).Error
	})
	if err != nil {
		return nil, err
	}

	return &SyncResult{
		GroupsSynced:   len(groups),
		AccountsSynced: len(accounts),
		SyncedAt:       now,
	}, nil
}

func normalizeSub2Status(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return "active"
	}
	return s
}

// ChannelSkipReason returns an empty string if the channel should be probed,
// or a human-readable explanation if skipped (0 token cost).
func ChannelSkipReason(policy model.Sub2GroupPolicy, ch model.ChannelConfig) string {
	if strings.EqualFold(policy.Sub2Status, "removed") {
		return "分组已在 sub2api 中删除"
	}
	if strings.EqualFold(ch.Sub2Status, "removed") {
		return "已在 sub2api 中删除或移出分组"
	}
	if policy.OnlyAPIKey && !sub2.IsDirectAPIKeyType(ch.AccountType) {
		return "非 apikey 账号（规则跳过）"
	}
	if policy.OnlySchedulable && (!ch.Sub2Schedulable || !strings.EqualFold(ch.Sub2Status, "active")) {
		return "sub2 中已停用或不可调度"
	}
	for _, kw := range ParseStringSliceJSON(policy.ExcludeKeywordsJSON) {
		kw = strings.TrimSpace(kw)
		if kw != "" && strings.Contains(strings.ToLower(ch.Name), strings.ToLower(kw)) {
			return fmt.Sprintf("命中排除词「%s」", kw)
		}
	}
	if !ch.ProbeEnabled {
		return "未开启探测（0 消耗）"
	}
	return ""
}

// NormalizePandaSampleMode returns "all" or defaults safely to "rotate".
func NormalizePandaSampleMode(mode string) string {
	if strings.EqualFold(strings.TrimSpace(mode), "all") {
		return "all"
	}
	return "rotate"
}

// NormalizeCandyPacingMode returns "all" or defaults safely to "stagger".
func NormalizeCandyPacingMode(mode string) string {
	if strings.EqualFold(strings.TrimSpace(mode), "all") {
		return "all"
	}
	return "stagger"
}

func ParseStringSliceJSON(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return []string{}
	}
	var out []string
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return []string{}
	}
	if out == nil {
		return []string{}
	}
	return out
}

func MarshalStringSliceJSON(items []string) string {
	if items == nil {
		items = []string{}
	}
	b, err := json.Marshal(items)
	if err != nil {
		return "[]"
	}
	return string(b)
}
