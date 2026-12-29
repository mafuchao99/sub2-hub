package model

import (
	"time"
)

// Sub2Source stores read-only connection info to a sub2api instance.
// Credentials are encrypted with AES-256-GCM. sub2-hub NEVER writes to sub2api-postgres.
type Sub2Source struct {
	ID               uint       `gorm:"primaryKey" json:"id"`
	Name             string     `gorm:"size:100;uniqueIndex;not null" json:"name"`
	BaseURL          string     `gorm:"size:255" json:"base_url"`
	ReadonlyPGDSNEnc string     `gorm:"type:text" json:"-"`
	Enabled          bool       `gorm:"not null" json:"enabled"`
	SyncedGroups     int        `json:"synced_groups"`
	SyncedAccounts   int        `json:"synced_accounts"`
	LastSyncError    string     `gorm:"type:text" json:"last_sync_error"`
	LastSyncedAt     *time.Time `json:"last_synced_at"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
}

// Sub2GroupPolicy holds the group-level probe strategy & channel filter rules for one sub2api group.
type Sub2GroupPolicy struct {
	ID                     uint       `gorm:"primaryKey" json:"id"`
	SourceID               uint       `gorm:"uniqueIndex:idx_source_group;not null" json:"source_id"`
	Sub2GroupID            int64      `gorm:"uniqueIndex:idx_source_group;not null" json:"sub2_group_id"`
	GroupName              string     `gorm:"size:120;not null" json:"group_name"`
	DisplayAlias           string     `gorm:"size:120;not null" json:"display_alias"`
	Platform               string     `gorm:"size:50;not null" json:"platform"`
	Sub2Status             string     `gorm:"size:32;not null;default:'active'" json:"sub2_status"` // active | inactive | disabled | removed
	DefaultMappedModel     string     `gorm:"size:120" json:"default_mapped_model"`
	TargetModel            string     `gorm:"size:120;not null" json:"target_model"`
	APIMode                string     `gorm:"size:32;not null" json:"api_mode"`          // "responses" | "chat_completions"
	ReasoningEffort        string     `gorm:"size:20;not null" json:"reasoning_effort"`  // "none" | "low" | "medium" | "high"
	MinReasoningTokens     int        `gorm:"not null" json:"min_reasoning_tokens"`
	ScheduleMode           string     `gorm:"size:20;not null" json:"schedule_mode"`     // "interval" | "window" | "fixed_times"
	IntervalMinutes        int        `gorm:"not null" json:"interval_minutes"`          // candy probe interval
	WindowStart            string     `gorm:"size:8;not null" json:"window_start"`       // "09:00"
	WindowEnd              string     `gorm:"size:8;not null" json:"window_end"`         // "23:00"
	FixedTimesJSON         string     `gorm:"type:text;not null" json:"-"`                                  // JSON []string e.g. ["09:00","14:00","20:00"]
	CandyPacingMode        string     `gorm:"size:16;not null;default:'stagger'" json:"candy_pacing_mode"`  // "stagger" | "all"
	EnablePandaProbe       bool       `gorm:"not null" json:"enable_panda_probe"`
	PandaIntervalMinutes   int        `gorm:"not null" json:"panda_interval_minutes"`
	PandaSampleMode        string     `gorm:"size:16;not null;default:'rotate'" json:"panda_sample_mode"` // "rotate" | "all"
	PandaCustomTheme       string     `gorm:"size:120" json:"panda_custom_theme"`                         // optional custom theme override, default "大熊猫"
	OnlyAPIKey             bool       `gorm:"not null" json:"only_api_key"`
	OnlySchedulable        bool       `gorm:"not null" json:"only_schedulable"`
	NewChannelPolicy       string     `gorm:"size:16;not null" json:"new_channel_policy"` // "manual" | "auto"
	ExcludeKeywordsJSON    string     `gorm:"type:text;not null" json:"-"`                // JSON []string
	NewAPIChannelIDsJSON   string     `gorm:"type:text;not null" json:"-"`                // JSON []int64 (reserved for Phase 3)
	Enabled                bool       `gorm:"not null" json:"enabled"`
	LastCandyScheduledAt   *time.Time `json:"last_candy_scheduled_at"`
	LastPandaScheduledAt   *time.Time `json:"last_panda_scheduled_at"`
	CreatedAt              time.Time  `json:"created_at"`
	UpdatedAt              time.Time  `json:"updated_at"`
}

// ChannelConfig stores non-secret metadata & per-channel probe switches synced from sub2api.
// IMPORTANT: API keys are NEVER stored in this table. Live credentials are read in memory
// from sub2api-postgres (READ ONLY) at probe execution time.
type ChannelConfig struct {
	ID                 uint       `gorm:"primaryKey" json:"id"`
	SourceID           uint       `gorm:"uniqueIndex:idx_source_group_acc;not null" json:"source_id"`
	Sub2GroupID        int64      `gorm:"uniqueIndex:idx_source_group_acc;index;not null" json:"sub2_group_id"`
	Sub2AccountID      int64      `gorm:"uniqueIndex:idx_source_group_acc;index;not null" json:"sub2_account_id"`
	Name               string     `gorm:"size:160;not null" json:"name"`
	AccountType        string     `gorm:"size:32;not null" json:"account_type"`
	BaseURLDisplay     string     `gorm:"size:255" json:"base_url"`           // sanitized scheme+host only
	ProxyLabel         string     `gorm:"size:120" json:"proxy_label"`
	ModelMappingHint   string     `gorm:"size:255" json:"model_mapping_hint"`
	Sub2Status         string     `gorm:"size:32;not null" json:"sub2_status"`
	Sub2Schedulable    bool       `gorm:"not null" json:"sub2_schedulable"`
	Weight             int        `gorm:"not null" json:"weight"`
	ProbeEnabled       bool       `gorm:"not null" json:"probe_enabled"`
	ExcludedFromPublic bool       `gorm:"not null" json:"excluded_from_public"`
	LastStatus         string     `gorm:"size:32;not null" json:"last_status"` // healthy | degraded | suspected_degraded | offline | skipped
	LastScore          float64    `json:"last_score"`
	LastMetaScore      float64    `json:"last_meta_score"`
	LastLogicScore     float64    `json:"last_logic_score"`
	LastPandaScore     float64    `json:"last_panda_score"`
	LastToolScore      float64    `json:"last_tool_score"`
	AvgReasoningTokens int        `json:"avg_reasoning_tokens"`
	AvgTtftMs          int        `json:"avg_ttft_ms"`
	ModelMatchRate     float64    `json:"model_match_rate"`
	RedFlagsJSON       string     `gorm:"type:text;not null" json:"-"`
	LastProbedModel    string     `gorm:"size:120" json:"last_probed_model"`
	LastProbedAt       *time.Time `json:"last_probed_at"`
	LastCandyProbedAt  *time.Time `json:"last_candy_probed_at"`
	LastPandaProbedAt  *time.Time `json:"last_panda_probed_at"`
	CreatedAt          time.Time  `json:"created_at"`
	UpdatedAt          time.Time  `json:"updated_at"`
}

// VirtualLine defines a public-facing enterprise line shown in the new-api embed iframe.
type VirtualLine struct {
	ID                     uint      `gorm:"primaryKey" json:"id"`
	Slug                   string    `gorm:"size:64;uniqueIndex;not null" json:"slug"`
	Name                   string    `gorm:"size:120;not null" json:"name"`
	Tagline                string    `gorm:"size:255" json:"tagline"`
	Description            string    `gorm:"type:text" json:"description"`
	Badge                  string    `gorm:"size:80" json:"badge"`
	DisplayOrder           int       `gorm:"not null" json:"display_order"`
	VisibleToPublic        bool      `gorm:"not null" json:"visible_to_public"`
	HealthyWeightThreshold float64   `gorm:"not null" json:"healthy_weight_threshold"`
	HealthyScoreThreshold  float64   `gorm:"not null" json:"healthy_score_threshold"`
	NewAPIRouteLineID      int64     `json:"newapi_route_line_id"`
	CreatedAt              time.Time `json:"created_at"`
	UpdatedAt              time.Time `json:"updated_at"`
}

// VirtualLineBinding maps a VirtualLine to one or more sub2api groups.
type VirtualLineBinding struct {
	ID              uint      `gorm:"primaryKey" json:"id"`
	VirtualLineID   uint      `gorm:"uniqueIndex:idx_vl_group;not null" json:"virtual_line_id"`
	PolicyID        uint      `gorm:"index;not null;default:0" json:"policy_id"`
	Sub2GroupID     int64     `gorm:"uniqueIndex:idx_vl_group;not null" json:"sub2_group_id"`
	Weight          int       `gorm:"not null" json:"weight"`
	IncludeInPublic bool      `gorm:"not null" json:"include_in_public"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// ProbeRun stores each completed candy or panda verification run.
type ProbeRun struct {
	ID               uint      `gorm:"primaryKey" json:"id"`
	RunUID           string    `gorm:"size:64;uniqueIndex;not null" json:"run_uid"`
	SourceID         uint      `gorm:"index;not null" json:"source_id"`
	Sub2GroupID      int64     `gorm:"index:idx_group_suite_created;not null" json:"sub2_group_id"`
	ChannelID        uint      `gorm:"index:idx_channel_suite_created;index:idx_ch_model_created,priority:1;index:idx_ch_suite_model_created,priority:1;not null" json:"channel_id"`
	Sub2AccountID    int64     `gorm:"index;not null" json:"sub2_account_id"`
	ChannelName      string    `gorm:"size:160" json:"channel_name"`
	GroupName        string    `gorm:"size:120" json:"group_name"`
	BaseURLDisplay   string    `gorm:"size:255" json:"base_url"`
	Suite            string    `gorm:"size:24;index:idx_channel_suite_created;index:idx_group_suite_created;index:idx_ch_suite_model_created,priority:2;index:idx_suite_created,priority:1;not null" json:"suite"` // "candy" | "panda"
	CycleID          string    `gorm:"size:64;index" json:"cycle_id,omitempty"`
	TriggerType      string    `gorm:"size:16" json:"trigger_type,omitempty"` // "scheduled" | "manual" | "fallback"
	RequestedModel   string    `gorm:"size:120;index:idx_ch_model_created,priority:2;index:idx_ch_suite_model_created,priority:3;not null" json:"requested_model"`
	EffectiveModel   string    `gorm:"size:120" json:"effective_model"`
	ResponseModel    string    `gorm:"size:120" json:"response_model"`
	APIMode          string    `gorm:"size:32" json:"api_mode"`
	ReasoningEffort  string    `gorm:"size:20" json:"reasoning_effort"`
	Verdict          string    `gorm:"size:24;index;not null" json:"verdict"` // "pass" | "warn" | "degraded" | "infra_error"
	TotalScore       float64   `json:"total_score"`
	MetaScore        float64   `json:"meta_score"`
	LogicScore       float64   `json:"logic_score"`
	PandaScore       float64   `json:"panda_score"`
	ToolScore        float64   `json:"tool_score"`
	ReasoningTokens  int       `json:"reasoning_tokens"`
	InputTokens      int       `json:"input_tokens"`
	OutputTokens     int       `json:"output_tokens"`
	TtftMs           int       `json:"ttft_ms"`
	FirstTokenMs     int       `json:"first_token_ms"`
	TotalMs          int       `json:"total_ms"`
	HTTPStatus       int       `json:"http_status"`
	RedFlagsJSON     string     `gorm:"type:text;not null" json:"-"`
	SnapshotJSON     string     `gorm:"type:text;not null" json:"-"`
	ErrorMessage     string     `gorm:"type:text" json:"error_message"`
	PromptID         uint       `gorm:"index" json:"prompt_id,omitempty"`
	PromptTitle      string     `gorm:"size:120" json:"prompt_title,omitempty"`
	ReviewGroupID    string     `gorm:"size:64;index" json:"review_group_id,omitempty"`
	AttemptNo        int        `gorm:"not null;default:1" json:"attempt_no"`
	ParentRunUID     string     `gorm:"size:64;index" json:"parent_run_uid,omitempty"`
	ReviewStatus     string     `gorm:"size:24;index;not null;default:'auto_approved'" json:"review_status"` // "auto_approved" | "pending_review" | "approved" | "rejected"
	ReviewReason     string     `gorm:"type:text" json:"review_reason,omitempty"`
	ReviewedAt       *time.Time `json:"reviewed_at,omitempty"`
	CreatedAt        time.Time  `gorm:"index:idx_channel_suite_created;index:idx_group_suite_created;index:idx_ch_model_created,priority:3;index:idx_ch_suite_model_created,priority:4;index:idx_suite_created,priority:2;index" json:"created_at"`
}

// PandaArtwork stores sanitized SVG artworks generated by the flagship model for the public Creation Gallery.
type PandaArtwork struct {
	ID               uint      `gorm:"primaryKey" json:"id"`
	RunUID           string    `gorm:"size:64;uniqueIndex;not null" json:"run_uid"`
	Sub2GroupID      int64     `gorm:"index:idx_artwork_group_created;not null" json:"sub2_group_id"`
	ChannelID        uint      `gorm:"index;index:idx_art_ch_model_created,priority:1;not null" json:"channel_id"`
	Model            string    `gorm:"size:120;index:idx_art_ch_model_created,priority:2;not null" json:"model"`
	SceneTitle       string    `gorm:"type:text;not null" json:"scene_title"`
	SceneSubtitle    string    `gorm:"type:text;not null" json:"scene_subtitle"`
	RequiredProps    string    `gorm:"type:text;not null" json:"required_props"`
	PromptSeed       string    `gorm:"size:64" json:"prompt_seed"`
	Passed           bool      `gorm:"index;not null" json:"passed"`
	Score            float64   `json:"score"`
	SVGElementsCount int       `json:"svg_elements_count"`
	ReasoningTokens  int       `json:"reasoning_tokens"`
	OutputTokens     int       `json:"output_tokens"`
	SanitizedSVG     string    `gorm:"type:text;not null" json:"sanitized_svg"`
	ChecksJSON       string    `gorm:"type:text;not null" json:"-"`
	JudgeUsed        bool       `json:"judge_used"`
	JudgeModel       string     `gorm:"size:120" json:"judge_model"`
	JudgeReason      string     `gorm:"type:text" json:"judge_reason"`
	PromptID         uint       `gorm:"index" json:"prompt_id,omitempty"`
	PromptTitle      string     `gorm:"size:120" json:"prompt_title,omitempty"`
	ReviewGroupID    string     `gorm:"size:64;index" json:"review_group_id,omitempty"`
	AttemptNo        int        `gorm:"not null;default:1" json:"attempt_no"`
	ParentRunUID     string     `gorm:"size:64;index" json:"parent_run_uid,omitempty"`
	ReviewStatus     string     `gorm:"size:24;index;not null;default:'auto_approved'" json:"review_status"` // "auto_approved" | "pending_review" | "approved" | "rejected"
	ReviewReason     string     `gorm:"type:text" json:"review_reason,omitempty"`
	ReviewedAt       *time.Time `json:"reviewed_at,omitempty"`
	CreatedAt        time.Time  `gorm:"index:idx_artwork_group_created;index:idx_art_ch_model_created,priority:3;index" json:"created_at"`
}

// ProbeArtifact stores complete raw diagnostic payloads for graphic (panda) probes
// (prompt, raw upstream output including partial stream output on timeout, finish_reason, and audit error)
// for admin inspection and post-mortem analysis without polluting the public gallery or overview payloads.
type ProbeArtifact struct {
	ID           uint      `gorm:"primaryKey" json:"id"`
	RunUID       string    `gorm:"size:64;uniqueIndex;not null" json:"run_uid"`
	ChannelID    uint      `gorm:"index;not null" json:"channel_id"`
	Suite        string    `gorm:"size:24;not null" json:"suite"`
	Prompt       string    `gorm:"type:text;not null" json:"prompt"`
	RawOutput    string    `gorm:"type:text;not null" json:"raw_output"`
	FinishReason string    `gorm:"size:64" json:"finish_reason"`
	AuditError   string    `gorm:"type:text" json:"audit_error"`
	CreatedAt    time.Time `gorm:"index" json:"created_at"`
}

// SVGPrompt stores a customizable SVG creation probe prompt that admins can add, edit, disable, or delete.
type SVGPrompt struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	Title     string    `gorm:"size:120" json:"title"`
	Content   string    `gorm:"type:text;not null" json:"content"`
	Enabled   bool      `gorm:"not null" json:"enabled"`
	SortOrder int       `gorm:"not null;default:0" json:"sort_order"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// SVGPromptConfig stores the global selection rule and review gate settings for SVG creation probes.
// SelectionMode: "random_all" | "sequential" | "random_subset" | "fixed"
type SVGPromptConfig struct {
	ID                       uint      `gorm:"primaryKey" json:"id"`
	SelectionMode            string    `gorm:"size:32;not null" json:"selection_mode"`
	SelectedPromptIDsJSON    string    `gorm:"type:text;not null" json:"-"`
	FixedPromptID            uint      `gorm:"not null;default:0" json:"fixed_prompt_id"`
	SequentialCursor         int       `gorm:"not null;default:0" json:"sequential_cursor"`
	SeededDefaults           bool      `gorm:"not null;default:false" json:"seeded_defaults"`
	ReviewEnabled            bool      `gorm:"not null;default:true" json:"review_enabled"`
	AutoApproveMinTokens     int       `gorm:"not null;default:2000" json:"auto_approve_min_tokens"`
	RetryOnLowTokens         bool      `gorm:"not null;default:true" json:"retry_on_low_tokens"`
	RetryRequireManualReview bool      `gorm:"not null;default:true" json:"retry_require_manual_review"`
	UpdatedAt                time.Time `json:"updated_at"`
}

// VisionJudgeConfig stores the independent official vision judge settings (Plan A).
// Kept completely separate from probed upstream pools so judge integrity can never be compromised.
type VisionJudgeConfig struct {
	ID         uint      `gorm:"primaryKey" json:"id"`
	Enabled    bool      `gorm:"not null" json:"enabled"`
	BaseURL    string    `gorm:"size:255;not null" json:"base_url"`
	APIKeyEnc  string    `gorm:"type:text" json:"-"`
	Model      string    `gorm:"size:120;not null" json:"model"` // e.g. "gpt-4.1-mini" or "gemini-2.5-flash"
	MinScore   int       `gorm:"not null" json:"min_score"`     // default 70
	TimeoutSec int       `gorm:"not null" json:"timeout_sec"`   // default 30
	UpdatedAt  time.Time `json:"updated_at"`
}
