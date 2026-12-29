export type ApiMode = 'responses' | 'chat_completions'
export type ReasoningEffort = 'none' | 'low' | 'medium' | 'high'
export type ProbeVerdict = 'pass' | 'warn' | 'degraded' | 'infra_error'
export type CheckDotStatus = 'pass' | 'fail' | 'error'
export type UpstreamStatus =
  | 'healthy'
  | 'degraded'
  | 'suspected_degraded'
  | 'offline'
  | 'skipped'
  | 'pending'
export type LineStatus = 'healthy' | 'degraded' | 'unhealthy'
export type ScheduleMode = 'interval' | 'window' | 'fixed_times'
export type PandaSampleMode = 'rotate' | 'all'
export type CandyPacingMode = 'stagger' | 'all'
export type AccountType = 'apikey' | 'api_key' | 'upstream' | 'oauth'
export type NewChannelPolicy = 'auto' | 'manual'
export type PandaThemeKey = 'coastal' | 'sunset' | 'studio'

export interface ScoreBreakdown {
  meta: number
  logic: number
  panda: number
  tool: number
}

export interface TimelineBucket {
  bucketLabel: string
  score: number
  verdict: ProbeVerdict
  passRate: number
  avgTtftMs: number
  avgReasoningTokens: number
  sampleCount: number
}

export interface SuiteCheckRecord {
  id: string
  timeLabel: string
  fullTime: string
  status: CheckDotStatus
  score: number
  reasoningTokens: number
  summary: string
  sampleId?: string
}

export interface PandaVerificationCheck {
  label: string
  passed: boolean
  detail: string
}

export interface PandaArtworkSample {
  id: string
  label: string
  createdAt: string
  timeShort: string
  fullTime: string
  model: string
  passed: boolean
  score: number
  themeKey?: PandaThemeKey
  title: string
  subtitle: string
  edition?: string
  requiredProps?: string
  reasoningTokens: number
  outputTokens: number
  svgElementsCount: number
  sanitizedSvg?: string
  judgeUsed?: boolean
  judgeModel?: string
  judgeReason?: string
  statusReason?: string
  checks: PandaVerificationCheck[]
  codeSnippet?: string
}

export interface SanitizedCandySample {
  seed: string
  timeLabel: string
  fullTime: string
  prompt: string
  expectedJson: Record<string, unknown>
  actualJson: Record<string, unknown>
  reasoningTokens: number
  passed: boolean
  note: string
}

export interface GroupFilterRules {
  onlyApiKey: boolean
  onlySchedulable: boolean
  newChannelPolicy: NewChannelPolicy
  excludeKeywords: string[]
}

export interface GroupProbeConfig {
  targetModel: string
  apiMode: ApiMode
  reasoningEffort: ReasoningEffort
  minReasoningTokens: number
  scheduleMode: ScheduleMode
  intervalMinutes: number
  windowStart: string
  windowEnd: string
  fixedTimes: string[]
  candyPacingMode?: CandyPacingMode
  effectivePaceSeconds?: number
  estimatedCycleMinutes?: number
  paceClamped?: boolean
  enablePandaProbe: boolean
  pandaIntervalMinutes: number
  pandaSampleMode?: PandaSampleMode
  pandaCustomTheme?: string
  filterRules: GroupFilterRules
}

export interface UpstreamChannel {
  id: number
  sub2AccountId: number
  groupId: number
  name: string
  accountType: AccountType | string
  baseUrl: string
  proxyLabel: string
  modelMappingHint?: string
  sub2Status?: string
  sub2Schedulable: boolean
  weight: number
  probeEnabled: boolean
  excludedFromPublic: boolean
  skipReason?: string
  lastStatus: UpstreamStatus
  lastScore: number
  breakdown: ScoreBreakdown
  avgReasoningTokens: number
  avgTtftMs: number
  avgTotalMs: number
  modelMatchRate: number
  lastProbedAt: string
  redFlags: string[]
  timeline24h: TimelineBucket[]
}

export interface Sub2Group {
  id: number
  sourceName: string
  sub2GroupId: number
  groupName: string
  displayAlias: string
  platform: 'openai'
  sub2Status?: string
  enabled?: boolean
  probeConfig: GroupProbeConfig
  newapiChannelIds: number[]
  channels: UpstreamChannel[]
}

export interface VirtualLineGroupBinding {
  policyId?: number
  sub2GroupId: number
  weight: number
  includeInPublic: boolean
}

export interface VirtualLineConfig {
  id: number
  slug: string
  name: string
  tagline: string
  description: string
  badge: string
  visibleToPublic: boolean
  healthyWeightThreshold: number
  healthyScoreThreshold: number
  newapiRouteLineId: number
  bindings: VirtualLineGroupBinding[]
}

export interface PublicModelSummary {
  model: string
  apiMode: ApiMode
  reasoningEffort: ReasoningEffort
  status: LineStatus
  score: number
  recentAvgScore: number
  breakdown: ScoreBreakdown
  reasoningIntegrityRate: number
  modelConsistencyRate: number
  logicPassRate: number
  pandaPassRate: number
  avgReasoningTokens: number
  scheduleSummary: string
  pandaScheduleSummary: string
  lastCheckedAt: string
  lastCheckedFullTime: string
  qualityTrend24: {
    time: string
    score: number
    reasoningTokens: number
  }[]
  candyPassCount: number
  candyTotalCount: number
  candyTimeline60: SuiteCheckRecord[]
  pandaPassCount: number
  pandaTotalCount: number
  pandaFailCount: number
  pandaTimeline60: SuiteCheckRecord[]
  pandaSamples: PandaArtworkSample[]
  pandaSamplesWindow?: '24h' | 'recent'
  latestCandySample?: SanitizedCandySample
}

export interface PublicVirtualLineSummary {
  id: number
  slug: string
  name: string
  tagline: string
  description: string
  badge: string
  status: LineStatus
  overallScore: number
  healthyWeightRatio: number
  reasoningIntegrityRate: number
  modelConsistencyRate: number
  lastCheckedAt: string
  models: PublicModelSummary[]
}

export interface CandyProblemSnapshot {
  seed: string
  prompt: string
  expectedJson: Record<string, unknown>
  actualJson: Record<string, unknown> | null
  matched: boolean
  note: string
}

export interface ToolCallSnapshot {
  scenario: string
  expectedTool: string
  expectedArgs: Record<string, unknown>
  actualTool: string | null
  actualArgs: Record<string, unknown> | null
  matched: boolean
  note: string
}

export interface PandaProbeSnapshot {
  seed?: string
  sceneTitle?: string
  sceneSubtitle?: string
  requiredProps?: string
  elementsCount?: number
  judgeUsed?: boolean
  judgeModel?: string
  judgeReason?: string
  note?: string
  checks?: PandaVerificationCheck[]
}

export interface RunArtworkDTO {
  runUid: string
  model: string
  title: string
  subtitle: string
  requiredProps?: string
  passed: boolean
  score: number
  svgElementsCount: number
  reasoningTokens: number
  outputTokens: number
  sanitizedSvg: string
  judgeUsed: boolean
  judgeModel?: string
  judgeReason?: string
  checks: PandaVerificationCheck[]
  prompt?: string
  rawOutput?: string
  finishReason?: string
  auditError?: string
  createdAt: string
}

export interface ProbeRunRecord {
  id: string
  channelId: number
  sub2AccountId: number
  channelName: string
  sub2GroupId: number
  groupName: string
  baseUrl: string
  suite?: 'candy' | 'panda'
  hasArtwork?: boolean
  model: string
  effectiveModel?: string
  responseModel: string
  apiMode: ApiMode
  reasoningEffort: ReasoningEffort
  verdict: ProbeVerdict
  totalScore: number
  breakdown: ScoreBreakdown
  reasoningTokens: number
  inputTokens: number
  outputTokens: number
  ttftMs: number
  firstTokenMs?: number
  totalMs: number
  httpStatus: number
  redFlags: string[]
  errorMessage?: string
  promptId?: number
  promptTitle?: string
  reviewGroupId?: string
  attemptNo?: number
  parentRunUid?: string
  reviewStatus?: SVGReviewStatus
  reviewReason?: string
  reviewedAt?: string
  createdAt: string
  candySnapshot: CandyProblemSnapshot
  toolSnapshot: ToolCallSnapshot
  pandaSnapshot?: PandaProbeSnapshot
}

export interface Sub2SourceConfig {
  id: number
  name: string
  baseUrl: string
  adminKeyMasked?: string
  readonlyPgDsnMasked: string
  readonlyPgConnected: boolean
  enabled?: boolean
  status: 'connected' | 'error'
  syncedGroups: number
  syncedAccounts: number
  lastSyncedAt: string
  lastSyncError?: string
}

export interface VisionJudgeConfigDTO {
  enabled: boolean
  baseUrl: string
  apiKeyMasked: string
  hasApiKey: boolean
  model: string
  minScore: number
  timeoutSec: number
}

export type SVGPromptSelectionMode =
  | 'random_all'
  | 'sequential'
  | 'random_subset'
  | 'fixed'

export interface SVGPromptItem {
  id: number
  title: string
  content: string
  enabled: boolean
  sortOrder: number
  createdAt: string
  updatedAt: string
}

export interface SVGPromptConfigDTO {
  selectionMode: SVGPromptSelectionMode
  selectedPromptIds: number[]
  fixedPromptId: number
  sequentialCursor: number
  reviewEnabled?: boolean
  autoApproveMinTokens?: number
  retryOnLowTokens?: boolean
  retryRequireManualReview?: boolean
}

export interface SVGPromptsOverviewDTO {
  config: SVGPromptConfigDTO
  items: SVGPromptItem[]
}

export type SVGReviewStatus =
  | 'auto_approved'
  | 'pending_review'
  | 'approved'
  | 'rejected'

export interface SVGReviewConfigDTO {
  reviewEnabled: boolean
  autoApproveMinTokens: number
  retryOnLowTokens: boolean
  retryRequireManualReview: boolean
}

export interface SVGReviewAttemptDTO {
  runUid: string
  attemptNo: number
  parentRunUid?: string
  triggerType?: string
  channelId: number
  channelName: string
  sub2AccountId: number
  sub2GroupId: number
  groupName: string
  baseUrl: string
  model: string
  effectiveModel?: string
  responseModel?: string
  promptId?: number
  promptTitle?: string
  prompt?: string
  verdict: ProbeVerdict
  totalScore: number
  metaScore: number
  pandaScore: number
  httpStatus: number
  errorMessage?: string
  redFlags: string[]
  inputTokens: number
  outputTokens: number
  reasoningTokens: number
  ttftMs: number
  firstTokenMs?: number
  totalMs: number
  finishReason?: string
  auditError?: string
  hasArtwork: boolean
  svgElementsCount: number
  sanitizedSvg?: string
  svgBytes: number
  judgeUsed: boolean
  judgeModel?: string
  judgeReason?: string
  checks: PandaVerificationCheck[]
  reviewStatus: SVGReviewStatus
  reviewReason?: string
  reviewedAt?: string
  createdAt: string
}

export interface SVGReviewGroupDTO {
  reviewGroupId: string
  groupName: string
  sub2GroupId: number
  model: string
  status: 'pending_review' | 'approved' | 'rejected'
  attemptCount: number
  createdAt: string
  updatedAt: string
  attempts: SVGReviewAttemptDTO[]
}

export interface SVGReviewsResponseDTO {
  config: SVGReviewConfigDTO
  counts: {
    pending: number
    approved: number
    rejected: number
    total: number
  }
  pagination?: {
    offset: number
    limit: number
    total: number
    hasMore: boolean
    nextOffset: number
  }
  groups: SVGReviewGroupDTO[]
}

export interface ActiveManualProbeJob {
  channelId: number
  suite: 'candy' | 'panda'
  svgPromptId?: number
  svgPromptTitle?: string
  jobId?: string
  elapsedSec?: number
}

export interface MockSub2ErrorLog {
  id: number
  createdAt: string
  groupName: string
  accountAlias: string
  model: string
  phase: 'upstream' | 'auth' | 'rate_limit' | 'stream'
  httpStatus: number
  errorOwner: 'upstream' | 'client' | 'platform'
  message: string
  requestId: string
}
