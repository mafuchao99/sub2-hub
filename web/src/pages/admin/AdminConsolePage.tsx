import {
  Activity,
  Brain,
  Candy,
  CheckCircle2,
  Database,
  Eye,
  FileWarning,
  Layers,
  Loader2,
  Palette,
  RefreshCw,
  Server,
  ShieldCheck,
  Sparkles,
  Trash2,
} from 'lucide-react'
import { useEffect, useState } from 'react'
import { ScorePill, StatusBadge } from '@/components/ui/status-badge'
import { cn, formatDateTime, formatRelativeTime } from '@/lib/utils'
import type {
  ActiveManualProbeJob,
  GroupProbeConfig,
  MockSub2ErrorLog,
  ProbeRunRecord,
  PublicVirtualLineSummary,
  RunArtworkDTO,
  SVGPromptSelectionMode,
  SVGPromptsOverviewDTO,
  SVGReviewsResponseDTO,
  Sub2Group,
  Sub2SourceConfig,
  VirtualLineConfig,
  VisionJudgeConfigDTO,
} from '@/types/monitor'
import { GroupsManagementPanel } from './GroupsManagementPanel'
import { ProbeConfigModal } from './ProbeConfigModal'
import { ProbeSnapshotDrawer } from './ProbeSnapshotDrawer'
import { SvgPromptsPanel } from './SvgPromptsPanel'
import { SvgReviewPanel } from './SvgReviewPanel'
import { VirtualLinesPanel } from './VirtualLinesPanel'

type AdminTab =
  | 'groups'
  | 'virtual-lines'
  | 'svg-prompts'
  | 'svg-reviews'
  | 'runs'
  | 'sources'
  | 'error-logs'

interface AdminConsolePageProps {
  groups: Sub2Group[]
  virtualLines: VirtualLineConfig[]
  publicSummaries: PublicVirtualLineSummary[]
  probeRuns: ProbeRunRecord[]
  sources: Sub2SourceConfig[]
  visionJudge: VisionJudgeConfigDTO
  svgPrompts: SVGPromptsOverviewDTO
  pendingSvgReviewCount: number
  errorLogs: MockSub2ErrorLog[]
  probingJobs: Record<number, ActiveManualProbeJob>
  isLiveBackend: boolean
  onCreateSvgPrompt: (payload: {
    title?: string
    content: string
    enabled?: boolean
  }) => Promise<void>
  onUpdateSvgPrompt: (
    id: number,
    payload: {
      title?: string
      content?: string
      enabled?: boolean
    }
  ) => Promise<void>
  onDeleteSvgPrompt: (id: number) => Promise<void>
  onUpdateSvgPromptConfig: (payload: {
    selectionMode?: SVGPromptSelectionMode
    selectedPromptIds?: number[]
    fixedPromptId?: number
    resetCursor?: boolean
    reviewEnabled?: boolean
    autoApproveMinTokens?: number
    retryOnLowTokens?: boolean
    retryRequireManualReview?: boolean
  }) => Promise<void>
  onReorderSvgPrompts: (ids: number[]) => Promise<void>
  onResetDefaultSvgPrompts: () => Promise<void>
  onFetchSvgReviews: (
    status: 'pending_review' | 'approved' | 'rejected' | 'all',
    offset?: number,
    signal?: AbortSignal
  ) => Promise<SVGReviewsResponseDTO>
  onDecideSvgReview: (
    runUid: string,
    payload: {
      decision: 'approve' | 'reject'
      expectedStatus?: string
      rejectSiblings?: boolean
      note?: string
    }
  ) => Promise<void>
  onRejectSvgReviewGroup: (groupId: string) => Promise<void>
  onPendingSvgReviewCountChange?: (count: number) => void
  onFetchRunArtwork?: (
    runUid: string,
    signal?: AbortSignal
  ) => Promise<RunArtworkDTO | null>
  onDeleteProbeRun?: (runUid: string) => Promise<void>
  onBatchDeleteProbeRuns?: (payload: {
    runUids?: string[]
    suite?: 'candy' | 'panda'
    verdict?: string
    groupId?: number
    channelId?: number
  }) => Promise<{ deleted: number; affectedChannels: number }>
  onSaveSource?: (payload: {
    id?: number
    name: string
    baseUrl: string
    readonlyPgDsn: string
    createOnly?: boolean
  }) => Promise<{ id: number; name: string } | void>
  onSyncSource?: (sourceId: number) => Promise<void>
  onSaveVisionJudge?: (payload: {
    enabled: boolean
    baseUrl: string
    apiKey?: string
    model: string
    minScore: number
    timeoutSec: number
  }) => Promise<void>
  onCreateVirtualLine?: (payload: {
    slug: string
    name: string
    badge: string
    policyIds: number[]
    sub2GroupIds?: number[]
    visibleToPublic: boolean
  }) => Promise<void>
  onToggleChannelProbe: (groupId: number, channelId: number) => void
  onToggleChannelExcludePublic: (groupId: number, channelId: number) => void
  onToggleVirtualLinePublic: (lineId: number) => void
  onUpdateChannelWeight: (
    groupId: number,
    channelId: number,
    weight: number
  ) => void
  onUpdateGroupConfig: (
    policyId: number,
    config: GroupProbeConfig,
    enabled?: boolean
  ) => Promise<void> | void
  onToggleGroupEnabled?: (policyId: number) => void
  onTriggerChannelProbe: (
    groupId: number,
    channelId: number,
    suite?: 'candy' | 'panda',
    svgPromptId?: number
  ) => void
  onSwitchToEmbedPreview: () => void
}

const NAV_ITEMS: {
  id: AdminTab
  label: string
  badge?: string
  icon: typeof Server
}[] = [
  { id: 'groups', label: '分组与上游渠道', icon: Server },
  { id: 'virtual-lines', label: '企业线路聚合', icon: Layers },
  { id: 'svg-prompts', label: 'SVG 提示词库', icon: Sparkles },
  { id: 'svg-reviews', label: 'SVG 审核', icon: ShieldCheck },
  { id: 'runs', label: '探测流水与作品快照', icon: Activity },
  { id: 'sources', label: 'Sub2 只读源 & 视觉裁判', icon: Database },
  { id: 'error-logs', label: '错误日志分析', badge: 'Phase 2', icon: FileWarning },
]

export function AdminConsolePage({
  groups,
  virtualLines,
  publicSummaries,
  probeRuns,
  sources,
  visionJudge,
  svgPrompts,
  pendingSvgReviewCount,
  errorLogs,
  probingJobs,
  isLiveBackend,
  onCreateSvgPrompt,
  onUpdateSvgPrompt,
  onDeleteSvgPrompt,
  onUpdateSvgPromptConfig,
  onReorderSvgPrompts,
  onResetDefaultSvgPrompts,
  onFetchSvgReviews,
  onDecideSvgReview,
  onRejectSvgReviewGroup,
  onPendingSvgReviewCountChange,
  onFetchRunArtwork,
  onDeleteProbeRun,
  onBatchDeleteProbeRuns,
  onSaveSource,
  onSyncSource,
  onSaveVisionJudge,
  onCreateVirtualLine,
  onToggleChannelProbe,
  onToggleChannelExcludePublic,
  onToggleVirtualLinePublic,
  onUpdateChannelWeight,
  onUpdateGroupConfig,
  onToggleGroupEnabled,
  onTriggerChannelProbe,
  onSwitchToEmbedPreview,
}: AdminConsolePageProps) {
  const [activeTab, setActiveTab] = useState<AdminTab>('groups')
  const [selectedRun, setSelectedRun] = useState<ProbeRunRecord | null>(null)
  const [editingGroup, setEditingGroup] = useState<Sub2Group | null>(null)
  const [verdictFilter, setVerdictFilter] = useState<string>('all')
  const [suiteFilter, setSuiteFilter] = useState<'all' | 'candy' | 'panda'>(
    'all'
  )
  const [selectedRunIds, setSelectedRunIds] = useState<string[]>([])
  const [deletingRuns, setDeletingRuns] = useState(false)
  const [confirmDeleteRunId, setConfirmDeleteRunId] = useState<string | null>(
    null
  )
  const [confirmBatchAction, setConfirmBatchAction] = useState<
    'selected' | 'infra_error' | null
  >(null)
  const [syncing, setSyncing] = useState(false)
  const [syncToast, setSyncToast] = useState<string | null>(null)
  // P1-29: Explicitly track which source is being edited (or 'new' for adding another source).
  const [selectedSourceId, setSelectedSourceId] = useState<number | 'new'>(
    sources[0]?.id ?? 'new'
  )
  const [dsnInput, setDsnInput] = useState('')
  const [sourceNameInput, setSourceNameInput] = useState(
    sources[0]?.name ?? 'prod-sub2api'
  )
  const [sourceBaseInput, setSourceBaseInput] = useState(
    sources[0]?.baseUrl ?? 'http://sub2-bridge:8080'
  )
  const [judgeEnabled, setJudgeEnabled] = useState(visionJudge.enabled)
  const [judgeBaseUrl, setJudgeBaseUrl] = useState(visionJudge.baseUrl)
  const [judgeApiKey, setJudgeApiKey] = useState('')
  const [judgeModel, setJudgeModel] = useState(visionJudge.model)
  const [judgeMinScore, setJudgeMinScore] = useState(visionJudge.minScore)
  const [judgeTimeoutSec, setJudgeTimeoutSec] = useState(
    visionJudge.timeoutSec || 30
  )
  const [savingConfig, setSavingConfig] = useState(false)

  useEffect(() => {
    if (selectedSourceId === 'new') return
    const target = sources.find((s) => s.id === selectedSourceId) ?? sources[0]
    if (target) {
      if (target.id !== selectedSourceId) {
        setSelectedSourceId(target.id)
      }
      setSourceNameInput(target.name)
      setSourceBaseInput(target.baseUrl)
    } else if (sources.length === 0) {
      setSelectedSourceId('new')
    }
  }, [sources, selectedSourceId])

  useEffect(() => {
    setJudgeEnabled(visionJudge.enabled)
    setJudgeBaseUrl(visionJudge.baseUrl)
    setJudgeModel(visionJudge.model)
    setJudgeMinScore(visionJudge.minScore)
    setJudgeTimeoutSec(visionJudge.timeoutSec || 30)
  }, [
    visionJudge.enabled,
    visionJudge.baseUrl,
    visionJudge.model,
    visionJudge.minScore,
    visionJudge.timeoutSec,
  ])

  const showToast = (msg: string) => {
    setSyncToast(msg)
    setTimeout(() => {
      setSyncToast((cur) => (cur === msg ? null : cur))
    }, 4000)
  }

  const filteredRuns = probeRuns.filter((r) => {
    const suiteMatch =
      suiteFilter === 'all' ? true : (r.suite ?? 'candy') === suiteFilter
    const verdictMatch =
      verdictFilter === 'all' ? true : r.verdict === verdictFilter
    return suiteMatch && verdictMatch
  })

  useEffect(() => {
    const validIds = new Set(probeRuns.map((r) => r.id))
    setSelectedRunIds((prev) => {
      const next = prev.filter((id) => validIds.has(id))
      return next.length === prev.length ? prev : next
    })
  }, [probeRuns])

  const filteredRunIds = filteredRuns.map((r) => r.id)
  const selectedFilteredCount = filteredRunIds.filter((id) =>
    selectedRunIds.includes(id)
  ).length
  const allFilteredSelected =
    filteredRunIds.length > 0 && selectedFilteredCount === filteredRunIds.length

  const toggleRunSelected = (runId: string) => {
    setSelectedRunIds((prev) =>
      prev.includes(runId)
        ? prev.filter((id) => id !== runId)
        : [...prev, runId]
    )
  }

  const toggleSelectAllFiltered = () => {
    if (allFilteredSelected) {
      const drop = new Set(filteredRunIds)
      setSelectedRunIds((prev) => prev.filter((id) => !drop.has(id)))
    } else {
      setSelectedRunIds((prev) =>
        Array.from(new Set([...prev, ...filteredRunIds]))
      )
    }
  }

  const handleDeleteSingleRun = async (runUid: string): Promise<boolean> => {
    if (!onDeleteProbeRun) return false
    setDeletingRuns(true)
    try {
      await onDeleteProbeRun(runUid)
      setSelectedRunIds((prev) => prev.filter((id) => id !== runUid))
      setConfirmDeleteRunId(null)
      showToast('已删除该条探测记录并刷新时间线与渠道状态')
      return true
    } catch (err) {
      showToast(
        `删除失败：${err instanceof Error ? err.message : String(err)}`
      )
      return false
    } finally {
      setDeletingRuns(false)
    }
  }

  const handleConfirmBatchDelete = async () => {
    if (!onBatchDeleteProbeRuns || !confirmBatchAction) return
    setDeletingRuns(true)
    try {
      let res: { deleted: number; affectedChannels: number }
      if (confirmBatchAction === 'selected') {
        const targetIds = filteredRunIds.filter((id) =>
          selectedRunIds.includes(id)
        )
        res = await onBatchDeleteProbeRuns({ runUids: targetIds })
        setSelectedRunIds((prev) =>
          prev.filter((id) => !targetIds.includes(id))
        )
      } else {
        res = await onBatchDeleteProbeRuns({
          verdict: 'infra_error',
          suite: suiteFilter === 'all' ? undefined : suiteFilter,
        })
      }
      setConfirmBatchAction(null)
      showToast(
        res.deleted > 0
          ? `已清理 ${res.deleted} 条探测记录，并重新计算 ${res.affectedChannels} 个渠道状态与时间线`
          : '没有符合条件的记录需要清理'
      )
    } catch (err) {
      showToast(
        `批量删除失败：${err instanceof Error ? err.message : String(err)}`
      )
    } finally {
      setDeletingRuns(false)
    }
  }

  const handleSyncFromSub2 = async (sourceId?: number) => {
    setSyncing(true)
    try {
      if (isLiveBackend && onSyncSource && sourceId) {
        await onSyncSource(sourceId)
        showToast('已从 sub2api-postgres (只读) 完成最新分组状态与上游渠道同步')
      } else {
        await new Promise((r) => setTimeout(r, 450))
        showToast(
          '演示模式：已模拟从 sub2api-postgres (只读) 同步分组与上游渠道配置（不复制明文 Key）'
        )
      }
    } catch (err) {
      showToast(`同步失败：${err instanceof Error ? err.message : String(err)}`)
    } finally {
      setSyncing(false)
    }
  }

  const handleSaveSourceForm = async () => {
    if (!onSaveSource) return
    const isCreating = selectedSourceId === 'new'
    const trimmedName = sourceNameInput.trim()
    const trimmedDsn = dsnInput.trim()
    // R1-H06: Require explicit non-empty name & DSN when creating a new source so it can never overwrite an existing source.
    if (isCreating) {
      if (!trimmedName) {
        showToast('新增数据源必须填写数据源名称')
        return
      }
      if (!trimmedDsn) {
        showToast('新增数据源必须填写 sub2api-postgres 只读 DSN')
        return
      }
    }
    setSavingConfig(true)
    try {
      const saved = await onSaveSource({
        id: isCreating ? undefined : selectedSourceId,
        name: trimmedName || 'prod-sub2api',
        baseUrl: sourceBaseInput.trim() || 'http://sub2-bridge:8080',
        readonlyPgDsn: trimmedDsn,
        createOnly: isCreating,
      })
      if (isCreating && saved && typeof saved.id === 'number') {
        setSelectedSourceId(saved.id)
      }
      setDsnInput('')
      showToast('Sub2 只读数据源已加密保存（AES-256-GCM）')
    } catch (err) {
      showToast(`保存失败：${err instanceof Error ? err.message : String(err)}`)
    } finally {
      setSavingConfig(false)
    }
  }

  const handleSaveVisionJudgeForm = async () => {
    if (!onSaveVisionJudge) return
    setSavingConfig(true)
    try {
      await onSaveVisionJudge({
        enabled: judgeEnabled,
        baseUrl: judgeBaseUrl.trim() || 'https://api.openai.com',
        apiKey: judgeApiKey.trim() || undefined,
        model: judgeModel.trim() || 'gpt-4.1-mini',
        minScore: judgeMinScore,
        timeoutSec: judgeTimeoutSec || 30,
      })
      setJudgeApiKey('')
      showToast('方案 A 独立视觉裁判配置已加密保存')
    } catch (err) {
      showToast(`保存失败：${err instanceof Error ? err.message : String(err)}`)
    } finally {
      setSavingConfig(false)
    }
  }

  return (
    <div className='mx-auto flex w-full max-w-[1400px] flex-col gap-5 px-4 py-5 lg:flex-row lg:px-6'>
      {/* 左侧后台导航栏 */}
      <aside className='lg:w-52 lg:shrink-0'>
        <div className='bg-card-surface rounded-2xl border p-2.5 shadow-2xs lg:sticky lg:top-16'>
          <div className='text-muted-copy mb-2 px-2.5 pt-1 text-[10px] font-semibold tracking-wider uppercase'>
            Sub2 Hub 管理面
          </div>
          <nav className='flex gap-1 overflow-x-auto lg:flex-col'>
            {NAV_ITEMS.map((item) => {
              const Icon = item.icon
              const active = activeTab === item.id
              return (
                <button
                  key={item.id}
                  type='button'
                  onClick={() => setActiveTab(item.id)}
                  className={cn(
                    'flex items-center justify-between gap-2 rounded-xl px-3 py-2 text-xs font-medium whitespace-nowrap transition-colors',
                    active
                      ? 'bg-slate-900 text-white shadow-2xs dark:bg-slate-100 dark:text-slate-950'
                      : 'text-muted-copy hover:bg-muted-surface hover:text-foreground'
                  )}
                >
                  <span className='flex items-center gap-2'>
                    <Icon className='h-3.5 w-3.5 shrink-0' />
                    {item.label}
                  </span>
                  {item.id === 'svg-reviews' && pendingSvgReviewCount > 0 ? (
                    <span
                      className={cn(
                        'rounded-full px-1.5 py-0.5 font-mono text-[10px] font-semibold tabular-nums',
                        active
                          ? 'bg-amber-400 text-slate-950'
                          : 'bg-amber-500/20 text-amber-700 dark:text-amber-300'
                      )}
                    >
                      {pendingSvgReviewCount}
                    </span>
                  ) : (
                    item.badge && (
                      <span
                        className={cn(
                          'rounded px-1.5 py-0.5 text-[10px]',
                          active
                            ? 'bg-white/20 text-white dark:bg-slate-900/15 dark:text-slate-900'
                            : 'bg-muted-surface text-muted-copy'
                        )}
                      >
                        {item.badge}
                      </span>
                    )
                  )}
                </button>
              )
            })}
          </nav>

          {/* 快捷对照卡：对外线路汇总状态 */}
          <div className='mt-4 hidden border-t pt-3 lg:block'>
            <div className='text-muted-copy mb-2 px-2 text-[11px] font-medium'>
              对外企业线路状态
            </div>
            <div className='space-y-1.5'>
              {publicSummaries.length === 0 ? (
                <div className='text-muted-copy px-2 py-2 text-[11px]'>
                  暂无已公开线路
                </div>
              ) : (
                publicSummaries.map((line) => (
                  <button
                    key={line.slug}
                    type='button'
                    onClick={() => setActiveTab('virtual-lines')}
                    className='bg-muted-surface/60 hover:bg-muted-surface w-full rounded-lg border border-transparent px-2.5 py-2 text-left text-xs hover:border-slate-300/80 hover:shadow-2xs dark:hover:border-slate-700'
                  >
                    <div className='flex items-center justify-between gap-1'>
                      <span className='truncate font-medium'>{line.name}</span>
                      <ScorePill score={line.overallScore} />
                    </div>
                    <div className='text-muted-copy mt-1 flex items-center justify-between text-[11px]'>
                      <span>
                        健康 {Math.round(line.healthyWeightRatio * 100)}%
                      </span>
                      <span
                        className={cn(
                          'font-medium',
                          line.status === 'healthy'
                            ? 'text-emerald-600 dark:text-emerald-400'
                            : line.status === 'degraded'
                              ? 'text-amber-600'
                              : 'text-rose-500'
                        )}
                      >
                        {line.status === 'healthy'
                          ? '满血'
                          : line.status === 'degraded'
                            ? '波动'
                            : '异常'}
                      </span>
                    </div>
                  </button>
                ))
              )}
            </div>
            <button
              type='button'
              onClick={onSwitchToEmbedPreview}
              className='bg-card-surface mt-2.5 flex w-full items-center justify-center gap-1.5 rounded-lg border py-1.5 text-xs font-medium shadow-2xs hover:border-emerald-400/70 hover:bg-emerald-50 hover:text-emerald-700 hover:shadow-xs dark:hover:border-emerald-500/50 dark:hover:bg-emerald-500/15 dark:hover:text-emerald-300'
            >
              <Eye className='h-3.5 w-3.5' />
              预览用户嵌入视角
            </button>
          </div>
        </div>
      </aside>

      {/* 主内容区 */}
      <main className='min-w-0 flex-1 space-y-4'>
        {syncToast && (
          <div className='flex items-center gap-2 rounded-xl border border-emerald-500/30 bg-emerald-500/10 px-4 py-2.5 text-xs text-emerald-700 dark:text-emerald-300'>
            <CheckCircle2 className='h-4 w-4 shrink-0' />
            <span>{syncToast}</span>
          </div>
        )}

        {/* Tab 1: sub2 分组 → 组内上游渠道主从管理 */}
        {activeTab === 'groups' && (
          <GroupsManagementPanel
            groups={groups}
            sources={sources}
            probeRuns={probeRuns}
            svgPrompts={svgPrompts}
            probingJobs={probingJobs}
            isLiveBackend={isLiveBackend}
            syncing={syncing}
            onSyncFromSub2={handleSyncFromSub2}
            onSelectRun={setSelectedRun}
            onEditGroup={setEditingGroup}
            onToggleGroupEnabled={onToggleGroupEnabled}
            onToggleChannelProbe={onToggleChannelProbe}
            onToggleChannelExcludePublic={onToggleChannelExcludePublic}
            onTriggerChannelProbe={onTriggerChannelProbe}
          />
        )}

        {/* Tab 2: 企业线路聚合配置 */}
        {activeTab === 'virtual-lines' && (
          <VirtualLinesPanel
            groups={groups}
            virtualLines={virtualLines}
            publicSummaries={publicSummaries}
            isLiveBackend={isLiveBackend}
            savingConfig={savingConfig}
            onCreateVirtualLine={onCreateVirtualLine}
            onToggleVirtualLinePublic={onToggleVirtualLinePublic}
            onToggleChannelExcludePublic={onToggleChannelExcludePublic}
            onToggleChannelProbe={onToggleChannelProbe}
            onUpdateChannelWeight={onUpdateChannelWeight}
            onSwitchToEmbedPreview={onSwitchToEmbedPreview}
            onNotify={showToast}
          />
        )}

        {/* Tab 2.5: 自定义 SVG 提示词库与抽取规则 */}
        {activeTab === 'svg-prompts' && (
          <SvgPromptsPanel
            data={svgPrompts}
            onCreatePrompt={onCreateSvgPrompt}
            onUpdatePrompt={onUpdateSvgPrompt}
            onDeletePrompt={onDeleteSvgPrompt}
            onUpdateConfig={onUpdateSvgPromptConfig}
            onReorderPrompts={onReorderSvgPrompts}
            onResetDefaults={onResetDefaultSvgPrompts}
            onNotify={showToast}
          />
        )}

        {/* Tab 2.6: SVG 创作审核队列（低 Token / 复测关联对比） */}
        {activeTab === 'svg-reviews' && (
          <SvgReviewPanel
            isLiveBackend={isLiveBackend}
            onFetchReviews={onFetchSvgReviews}
            onDecideReview={onDecideSvgReview}
            onRejectGroup={onRejectSvgReviewGroup}
            onDeleteRun={onDeleteProbeRun}
            onFetchRunArtwork={onFetchRunArtwork}
            onUpdateReviewConfig={onUpdateSvgPromptConfig}
            onCountsChange={onPendingSvgReviewCountChange}
            onNotify={showToast}
          />
        )}

        {/* Tab 3: 探测流水与作品快照 */}
        {activeTab === 'runs' && (
          <div className='bg-card-surface overflow-hidden rounded-2xl border shadow-2xs'>
            <div className='flex flex-col gap-3 border-b px-5 py-4 sm:flex-row sm:items-center sm:justify-between'>
              <div>
                <h2 className='text-base font-semibold tracking-tight'>
                  点对点探测流水与作品快照
                </h2>
                <p className='text-muted-copy mt-0.5 text-xs'>
                  每条记录精确对应单个 sub2api 上游账号，点击任意一行查看动态糖果题或 SVG 创作与视觉裁判详情。
                </p>
              </div>
              <div className='flex flex-wrap items-center gap-2'>
                <div className='bg-muted-surface inline-flex gap-0.5 rounded-xl border p-1 text-xs'>
                  {(
                    [
                      { v: 'all', label: '全部套件' },
                      { v: 'candy', label: '糖果答题' },
                      { v: 'panda', label: 'SVG 创作' },
                    ] as const
                  ).map((opt) => (
                    <button
                      key={opt.v}
                      type='button'
                      onClick={() => {
                        setSuiteFilter(opt.v)
                        setConfirmBatchAction(null)
                        setConfirmDeleteRunId(null)
                      }}
                      className={cn(
                        'rounded-lg px-2.5 py-1 font-medium',
                        suiteFilter === opt.v
                          ? 'bg-card-surface text-foreground shadow-xs ring-1 ring-slate-900/5 dark:ring-white/10'
                          : 'text-muted-copy hover:bg-white/75 hover:text-foreground hover:shadow-2xs dark:hover:bg-slate-800/80'
                      )}
                    >
                      {opt.label}
                    </button>
                  ))}
                </div>
                <div className='bg-muted-surface inline-flex gap-0.5 rounded-xl border p-1 text-xs'>
                  {[
                    { v: 'all', label: '全部' },
                    { v: 'pass', label: '通过' },
                    { v: 'warn', label: '波动' },
                    { v: 'degraded', label: '降智告警' },
                    { v: 'infra_error', label: '异常' },
                  ].map((opt) => (
                    <button
                      key={opt.v}
                      type='button'
                      onClick={() => {
                        setVerdictFilter(opt.v)
                        setConfirmBatchAction(null)
                        setConfirmDeleteRunId(null)
                      }}
                      className={cn(
                        'rounded-lg px-2.5 py-1 font-medium',
                        verdictFilter === opt.v
                          ? 'bg-card-surface text-foreground shadow-xs ring-1 ring-slate-900/5 dark:ring-white/10'
                          : 'text-muted-copy hover:bg-white/75 hover:text-foreground hover:shadow-2xs dark:hover:bg-slate-800/80'
                      )}
                    >
                      {opt.label}
                    </button>
                  ))}
                </div>
              </div>
            </div>

            {(onBatchDeleteProbeRuns || onDeleteProbeRun) && (
              <div className='bg-muted-surface/40 flex flex-wrap items-center justify-between gap-2 border-b px-5 py-2.5 text-xs'>
                <div className='flex flex-wrap items-center gap-2'>
                  <span className='text-muted-copy'>
                    当前筛选共{' '}
                    <span className='text-foreground font-mono font-medium'>
                      {filteredRuns.length}
                    </span>{' '}
                    条
                    {selectedFilteredCount > 0
                      ? ` · 已勾选 ${selectedFilteredCount} 条`
                      : ''}
                  </span>
                  {selectedFilteredCount > 0 && onBatchDeleteProbeRuns && (
                    confirmBatchAction === 'selected' ? (
                      <div className='inline-flex items-center gap-1.5 rounded-lg border border-rose-500/40 bg-rose-500/10 px-2.5 py-1 text-[11px]'>
                        <span className='font-medium text-rose-700 dark:text-rose-300'>
                          确认删除所选 {selectedFilteredCount} 条记录？
                        </span>
                        <button
                          type='button'
                          disabled={deletingRuns}
                          onClick={() => void handleConfirmBatchDelete()}
                          className='rounded bg-rose-600 px-2 py-0.5 font-medium text-white hover:bg-rose-500 disabled:opacity-50'
                        >
                          {deletingRuns ? '删除中...' : '确认删除'}
                        </button>
                        <button
                          type='button'
                          disabled={deletingRuns}
                          onClick={() => setConfirmBatchAction(null)}
                          className='text-muted-copy hover:text-foreground px-1'
                        >
                          取消
                        </button>
                      </div>
                    ) : (
                      <button
                        type='button'
                        disabled={deletingRuns}
                        onClick={() => setConfirmBatchAction('selected')}
                        className='inline-flex items-center gap-1 rounded-lg border border-rose-500/35 bg-rose-500/10 px-2.5 py-1 text-[11px] font-medium text-rose-700 hover:bg-rose-500/20 disabled:opacity-50 dark:text-rose-300'
                      >
                        <Trash2 className='h-3 w-3' />
                        删除所选 ({selectedFilteredCount})
                      </button>
                    )
                  )}
                </div>

                {onBatchDeleteProbeRuns && (
                  confirmBatchAction === 'infra_error' ? (
                    <div className='inline-flex items-center gap-1.5 rounded-lg border border-rose-500/40 bg-rose-500/10 px-2.5 py-1 text-[11px]'>
                      <span className='font-medium text-rose-700 dark:text-rose-300'>
                        确认清理全部
                        {suiteFilter === 'panda'
                          ? ' SVG '
                          : suiteFilter === 'candy'
                            ? '糖果'
                            : ''}
                        异常（红色）记录？
                      </span>
                      <button
                        type='button'
                        disabled={deletingRuns}
                        onClick={() => void handleConfirmBatchDelete()}
                        className='rounded bg-rose-600 px-2 py-0.5 font-medium text-white hover:bg-rose-500 disabled:opacity-50'
                      >
                        {deletingRuns ? '清理中...' : '确认清理'}
                      </button>
                      <button
                        type='button'
                        disabled={deletingRuns}
                        onClick={() => setConfirmBatchAction(null)}
                        className='text-muted-copy hover:text-foreground px-1'
                      >
                        取消
                      </button>
                    </div>
                  ) : (
                    <button
                      type='button'
                      disabled={deletingRuns}
                      onClick={() => setConfirmBatchAction('infra_error')}
                      className='bg-card-surface text-muted-copy hover:border-rose-400/70 hover:bg-rose-50 hover:text-rose-700 dark:hover:bg-rose-500/15 dark:hover:text-rose-300 inline-flex items-center gap-1 rounded-lg border px-2.5 py-1 text-[11px] font-medium transition-colors disabled:opacity-50'
                      title='清理历史测试期间产生的全部红色异常（infra_error）记录，并重新计算时间线与渠道状态'
                    >
                      {deletingRuns ? (
                        <Loader2 className='h-3 w-3 animate-spin' />
                      ) : (
                        <Trash2 className='h-3 w-3 text-rose-500' />
                      )}
                      清理全部
                      {suiteFilter === 'panda'
                        ? ' SVG '
                        : suiteFilter === 'candy'
                          ? '糖果'
                          : ''}
                      异常记录
                    </button>
                  )
                )}
              </div>
            )}

            <div className='overflow-x-auto'>
              <table className='w-full text-left text-xs'>
                <thead>
                  <tr className='text-muted-copy border-b text-[11px]'>
                    {onBatchDeleteProbeRuns && (
                      <th className='w-10 py-2.5 pl-4 pr-1 font-medium'>
                        <input
                          type='checkbox'
                          aria-label='全选当前列表探测记录'
                          checked={allFilteredSelected}
                          onChange={toggleSelectAllFiltered}
                          className='h-3.5 w-3.5 cursor-pointer rounded border-slate-300 accent-emerald-600'
                        />
                      </th>
                    )}
                    <th className='px-4 py-2.5 font-medium'>时间</th>
                    <th className='px-4 py-2.5 font-medium'>探测套件</th>
                    <th className='px-4 py-2.5 font-medium'>上游渠道 / 分组</th>
                    <th className='px-4 py-2.5 font-medium'>请求 / 响应模型</th>
                    <th className='px-4 py-2.5 font-medium'>判定</th>
                    <th className='px-4 py-2.5 font-medium'>总分</th>
                    <th className='px-4 py-2.5 font-medium'>思考 Tokens</th>
                    <th className='px-4 py-2.5 font-medium'>首包 / 首字</th>
                    <th className='px-4 py-2.5 text-right font-medium'>操作</th>
                  </tr>
                </thead>
                <tbody className='divide-y'>
                  {filteredRuns.length === 0 ? (
                    <tr>
                      <td
                        colSpan={onBatchDeleteProbeRuns ? 10 : 9}
                        className='text-muted-copy px-4 py-10 text-center text-xs'
                      >
                        当前筛选条件下暂无探测记录。
                      </td>
                    </tr>
                  ) : (
                    filteredRuns.map((run) => {
                      const isPanda = run.suite === 'panda'
                      const isChecked = selectedRunIds.includes(run.id)
                      return (
                        <tr
                          key={run.id}
                          tabIndex={0}
                          onClick={() => setSelectedRun(run)}
                          onKeyDown={(e) => {
                            if (e.key === 'Enter' || e.key === ' ') {
                              e.preventDefault()
                              setSelectedRun(run)
                            }
                          }}
                          className={cn(
                            'group cursor-pointer transition-colors hover:bg-sky-50/60 focus-visible:bg-sky-50/80 focus-visible:outline-none dark:hover:bg-sky-500/[0.06]',
                            isChecked && 'bg-rose-500/[0.04]'
                          )}
                        >
                          {onBatchDeleteProbeRuns && (
                            <td
                              className='py-3 pl-4 pr-1'
                              onClick={(e) => e.stopPropagation()}
                            >
                              <input
                                type='checkbox'
                                aria-label={`选择记录 ${run.id}`}
                                checked={isChecked}
                                onChange={() => toggleRunSelected(run.id)}
                                className='h-3.5 w-3.5 cursor-pointer rounded border-slate-300 accent-emerald-600'
                              />
                            </td>
                          )}
                          <td className='text-muted-copy px-4 py-3 whitespace-nowrap tabular-nums'>
                            {formatDateTime(run.createdAt)}
                          </td>
                          <td className='px-4 py-3 whitespace-nowrap'>
                            {isPanda ? (
                              <div className='flex flex-wrap items-center gap-1'>
                                <span className='inline-flex items-center gap-1 rounded-md border border-indigo-500/30 bg-indigo-500/10 px-2 py-0.5 text-[11px] font-medium text-indigo-700 dark:text-indigo-300'>
                                  <Palette className='h-3 w-3' />
                                  SVG 创作{run.hasArtwork ? ' · 有记录' : ''}
                                </span>
                                {run.reviewStatus === 'pending_review' && (
                                  <span className='rounded border border-amber-500/35 bg-amber-500/10 px-1.5 py-0.5 text-[10px] font-medium text-amber-700 dark:text-amber-300'>
                                    待审核
                                  </span>
                                )}
                                {run.reviewStatus === 'rejected' && (
                                  <span className='rounded border border-slate-400/35 bg-slate-500/10 px-1.5 py-0.5 text-[10px] text-slate-600 dark:text-slate-300'>
                                    已驳回
                                  </span>
                                )}
                              </div>
                            ) : (
                              <span className='inline-flex items-center gap-1 rounded-md border border-amber-500/30 bg-amber-500/10 px-2 py-0.5 text-[11px] font-medium text-amber-700 dark:text-amber-300'>
                                <Candy className='h-3 w-3' />
                                糖果答题
                              </span>
                            )}
                          </td>
                          <td className='px-4 py-3'>
                            <div className='font-medium'>{run.channelName}</div>
                            <div className='text-muted-copy font-mono text-[11px]'>
                              Group #{run.sub2GroupId} · Account #
                              {run.sub2AccountId}
                            </div>
                          </td>
                          <td className='px-4 py-3 font-mono text-[11px]'>
                            <div>{run.model}</div>
                            <div
                              className={cn(
                                'text-muted-copy',
                                run.redFlags.includes('model_mismatch') &&
                                  'font-semibold text-rose-500'
                              )}
                            >
                              ↳ {run.responseModel || '(未返回)'}
                            </div>
                          </td>
                          <td className='px-4 py-3'>
                            <div className='flex flex-wrap items-center gap-1.5'>
                              <StatusBadge status={run.verdict} />
                              {run.httpStatus > 0 &&
                                (run.httpStatus < 200 ||
                                  run.httpStatus >= 300) && (
                                  <span className='rounded bg-rose-500/15 px-1.5 py-0.5 font-mono text-[10px] font-medium text-rose-700 dark:text-rose-300'>
                                    HTTP {run.httpStatus}
                                  </span>
                                )}
                            </div>
                            {run.errorMessage && (
                              <div
                                title={run.errorMessage}
                                className='text-muted-copy mt-1 max-w-[240px] truncate font-mono text-[10px]'
                              >
                                {run.errorMessage}
                              </div>
                            )}
                          </td>
                          <td className='px-4 py-3 text-sm'>
                            <ScorePill score={run.totalScore} />
                          </td>
                          <td className='px-4 py-3 tabular-nums'>
                            <span
                              className={cn(
                                'inline-flex items-center gap-1 font-medium',
                                run.reasoningTokens === 0
                                  ? 'text-rose-500'
                                  : 'text-emerald-600 dark:text-emerald-400'
                              )}
                            >
                              <Brain className='h-3.5 w-3.5' />
                              {run.reasoningTokens}
                            </span>
                          </td>
                          <td className='px-4 py-3 whitespace-nowrap tabular-nums'>
                            {run.firstTokenMs && run.firstTokenMs > 0 ? (
                              <span title={`首包响应头 ${run.ttftMs} ms / 首个内容 Token ${run.firstTokenMs} ms`}>
                                {run.ttftMs} /{' '}
                                <span className='text-foreground font-medium'>
                                  {run.firstTokenMs} ms
                                </span>
                              </span>
                            ) : run.ttftMs > 0 ? (
                              <span title='仅记录首包响应头耗时（历史记录未区分首字）'>
                                {run.ttftMs} ms
                              </span>
                            ) : run.totalMs > 0 ? (
                              `-- / ${(run.totalMs / 1000).toFixed(1)}s`
                            ) : (
                              '0 ms'
                            )}
                          </td>
                          <td
                            className='px-4 py-3 text-right whitespace-nowrap'
                            onClick={(e) => e.stopPropagation()}
                          >
                            <div className='inline-flex items-center justify-end gap-2'>
                              <button
                                type='button'
                                onClick={() => setSelectedRun(run)}
                                className='inline-flex items-center gap-0.5 font-medium text-sky-600 transition-transform group-hover:translate-x-0.5 group-hover:text-sky-700 dark:text-sky-400 dark:group-hover:text-sky-300'
                              >
                                {isPanda ? '查看 SVG →' : '查看详情 →'}
                              </button>
                              {onDeleteProbeRun &&
                                (confirmDeleteRunId === run.id ? (
                                  <span className='inline-flex items-center gap-1 rounded border border-rose-500/40 bg-rose-500/10 px-1.5 py-0.5 text-[10px]'>
                                    <button
                                      type='button'
                                      disabled={deletingRuns}
                                      onClick={() =>
                                        void handleDeleteSingleRun(run.id)
                                      }
                                      className='font-semibold text-rose-600 hover:underline disabled:opacity-50 dark:text-rose-400'
                                    >
                                      删
                                    </button>
                                    <button
                                      type='button'
                                      disabled={deletingRuns}
                                      onClick={() =>
                                        setConfirmDeleteRunId(null)
                                      }
                                      className='text-muted-copy hover:text-foreground'
                                    >
                                      取消
                                    </button>
                                  </span>
                                ) : (
                                  <button
                                    type='button'
                                    disabled={deletingRuns}
                                    onClick={() =>
                                      setConfirmDeleteRunId(run.id)
                                    }
                                    title='删除该条探测记录'
                                    aria-label={`删除探测记录 ${run.id}`}
                                    className='text-muted-copy hover:bg-rose-500/10 hover:text-rose-600 rounded p-1 transition-colors dark:hover:text-rose-400'
                                  >
                                    <Trash2 className='h-3.5 w-3.5' />
                                  </button>
                                ))}
                            </div>
                          </td>
                        </tr>
                      )
                    })
                  )}
                </tbody>
              </table>
            </div>
          </div>
        )}

        {/* Tab 4: Sub2 数据源与只读连接配置 */}
        {activeTab === 'sources' && (
          <div className='space-y-4'>
            {sources.map((src) => (
              <div
                key={src.id}
                className='bg-card-surface rounded-2xl border p-5 shadow-2xs'
              >
                <div className='flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between'>
                  <div className='space-y-1'>
                    <div className='flex items-center gap-2'>
                      <Database className='h-4 w-4 text-emerald-500' />
                      <h3 className='text-base font-semibold'>{src.name}</h3>
                      <StatusBadge
                        status={
                          src.lastSyncError || !src.readonlyPgConnected
                            ? 'offline'
                            : 'healthy'
                        }
                      />
                    </div>
                    <p className='text-muted-copy font-mono text-xs'>
                      只读 PG：{src.readonlyPgDsnMasked}
                    </p>
                    <p className='text-muted-copy font-mono text-xs'>
                      Admin API：{src.baseUrl}
                      {src.adminKeyMasked ? ` · Key：${src.adminKeyMasked}` : ''}
                    </p>
                  </div>
                  <button
                    type='button'
                    onClick={() => handleSyncFromSub2(src.id)}
                    disabled={syncing}
                    className='bg-card-surface inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-medium shadow-2xs hover:border-emerald-400/70 hover:bg-emerald-50 hover:text-emerald-700 hover:shadow-xs disabled:opacity-50 dark:hover:border-emerald-500/50 dark:hover:bg-emerald-500/15 dark:hover:text-emerald-300'
                  >
                    <RefreshCw
                      className={cn('h-3.5 w-3.5', syncing && 'animate-spin')}
                    />
                    {syncing ? '同步中...' : '同步分组与上游渠道'}
                  </button>
                </div>

                <div className='mt-4 grid gap-3 sm:grid-cols-3'>
                  <div className='bg-muted-surface/50 rounded-xl border p-3 text-xs'>
                    <div className='text-muted-copy'>凭证安全策略</div>
                    <div className='mt-1 font-medium text-emerald-600 dark:text-emerald-400'>
                      零落库复制 · 探测时内存实时只读
                    </div>
                  </div>
                  <div className='bg-muted-surface/50 rounded-xl border p-3 text-xs'>
                    <div className='text-muted-copy'>只读查询范围</div>
                    <div className='mt-1 font-mono text-[11px]'>
                      groups / account_groups / accounts / proxies
                    </div>
                  </div>
                  <div className='bg-muted-surface/50 rounded-xl border p-3 text-xs'>
                    <div className='text-muted-copy'>当前同步规模</div>
                    <div className='mt-1 font-medium'>
                      {src.syncedGroups} 个分组 · {src.syncedAccounts} 个上游 ·{' '}
                      {src.lastSyncedAt
                        ? formatRelativeTime(src.lastSyncedAt)
                        : '尚未同步'}
                    </div>
                  </div>
                </div>
              </div>
            ))}

            {/* 配置/更新 Sub2 只读 Postgres 连接 */}
            <div className='bg-card-surface space-y-3 rounded-2xl border p-5 text-xs shadow-2xs'>
              <div className='flex flex-wrap items-center justify-between gap-2'>
                <div className='text-sm font-semibold'>
                  配置 sub2api-postgres 只读连接（零写入 · 自动开启 READ ONLY 事务）
                </div>
                <div className='flex flex-wrap items-center gap-1.5'>
                  {sources.map((src) => (
                    <button
                      key={src.id}
                      type='button'
                      onClick={() => {
                        setSelectedSourceId(src.id)
                        setSourceNameInput(src.name)
                        setSourceBaseInput(src.baseUrl)
                        setDsnInput('')
                      }}
                      className={cn(
                        'rounded-lg border px-2.5 py-1 text-[11px] font-medium',
                        selectedSourceId === src.id
                          ? 'border-emerald-500/50 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300'
                          : 'text-muted-copy hover:bg-muted-surface'
                      )}
                    >
                      编辑：{src.name}
                    </button>
                  ))}
                  <button
                    type='button'
                    onClick={() => {
                      setSelectedSourceId('new')
                      setSourceNameInput('')
                      setSourceBaseInput('http://sub2-bridge:8080')
                      setDsnInput('')
                    }}
                    className={cn(
                      'rounded-lg border px-2.5 py-1 text-[11px] font-medium',
                      selectedSourceId === 'new'
                        ? 'border-sky-500/50 bg-sky-500/10 text-sky-700 dark:text-sky-300'
                        : 'text-muted-copy hover:bg-muted-surface'
                    )}
                  >
                    + 新增数据源
                  </button>
                </div>
              </div>
              <div className='grid gap-3 sm:grid-cols-2'>
                <div>
                  <label className='text-muted-copy mb-1 block text-[11px]'>
                    数据源名称
                  </label>
                  <input
                    type='text'
                    value={sourceNameInput}
                    onChange={(e) => setSourceNameInput(e.target.value)}
                    className='bg-surface w-full rounded-lg border px-3 py-2 text-xs'
                  />
                </div>
                <div>
                  <label className='text-muted-copy mb-1 block text-[11px]'>
                    内网网关参考地址
                  </label>
                  <input
                    type='text'
                    value={sourceBaseInput}
                    onChange={(e) => setSourceBaseInput(e.target.value)}
                    className='bg-surface w-full rounded-lg border px-3 py-2 font-mono text-xs'
                  />
                </div>
              </div>
              <div>
                <label className='text-muted-copy mb-1 block text-[11px]'>
                  sub2api-postgres 只读 DSN（留空保持不变，加密落库）
                </label>
                <input
                  type='password'
                  value={dsnInput}
                  onChange={(e) => setDsnInput(e.target.value)}
                  placeholder='postgres://sub2_hub_ro:password@sub2api-postgres:5432/sub2api?sslmode=disable'
                  className='bg-surface w-full rounded-lg border px-3 py-2 font-mono text-xs'
                />
              </div>
              <div className='flex justify-end'>
                <button
                  type='button'
                  disabled={savingConfig || !isLiveBackend}
                  onClick={handleSaveSourceForm}
                  className='rounded-lg bg-emerald-600 px-4 py-1.5 text-xs font-medium text-white hover:bg-emerald-500 disabled:opacity-50'
                >
                  {isLiveBackend
                    ? '加密保存只读数据源'
                    : '演示模式（接入后端后可保存）'}
                </button>
              </div>
            </div>

            {/* 方案 A 独立视觉裁判配置 */}
            <div className='bg-card-surface space-y-3 rounded-2xl border p-5 text-xs shadow-2xs'>
              <div className='flex items-center justify-between'>
                <div>
                  <div className='text-sm font-semibold'>
                    方案 A · 独立视觉裁判配置（动态 SVG 渲染 PNG 自动验图）
                  </div>
                  <p className='text-muted-copy mt-0.5 text-[11px]'>
                    请填写独立官方视觉模型 Key（绝不与被测上游共用），用于核验随机命题的主角、场景与配饰细节。
                  </p>
                </div>
                <input
                  type='checkbox'
                  checked={judgeEnabled}
                  onChange={(e) => setJudgeEnabled(e.target.checked)}
                  className='h-4 w-4 accent-emerald-600'
                />
              </div>
              <div className='grid gap-3 sm:grid-cols-3'>
                <div>
                  <label className='text-muted-copy mb-1 block text-[11px]'>
                    视觉裁判 Base URL
                  </label>
                  <input
                    type='text'
                    value={judgeBaseUrl}
                    onChange={(e) => setJudgeBaseUrl(e.target.value)}
                    className='bg-surface w-full rounded-lg border px-2.5 py-2 font-mono text-xs'
                  />
                </div>
                <div>
                  <label className='text-muted-copy mb-1 block text-[11px]'>
                    视觉裁判模型
                  </label>
                  <input
                    type='text'
                    value={judgeModel}
                    onChange={(e) => setJudgeModel(e.target.value)}
                    placeholder='gpt-4.1-mini / gemini-2.5-flash'
                    className='bg-surface w-full rounded-lg border px-2.5 py-2 font-mono text-xs'
                  />
                </div>
                <div>
                  <label className='text-muted-copy mb-1 block text-[11px]'>
                    及格视觉分（0-100）
                  </label>
                  <input
                    type='number'
                    min={40}
                    max={95}
                    value={judgeMinScore}
                    onChange={(e) => setJudgeMinScore(Number(e.target.value))}
                    className='bg-surface w-full rounded-lg border px-2.5 py-2 font-mono text-xs'
                  />
                </div>
              </div>
              <div>
                <label className='text-muted-copy mb-1 block text-[11px]'>
                  视觉裁判 API Key（当前：{visionJudge.apiKeyMasked || '未配置'}
                  ，留空保持不变）
                </label>
                <input
                  type='password'
                  value={judgeApiKey}
                  onChange={(e) => setJudgeApiKey(e.target.value)}
                  placeholder='sk-...'
                  className='bg-surface w-full rounded-lg border px-3 py-2 font-mono text-xs'
                />
              </div>
              <div className='flex justify-end'>
                <button
                  type='button'
                  disabled={savingConfig || !isLiveBackend}
                  onClick={handleSaveVisionJudgeForm}
                  className='rounded-lg bg-indigo-600 px-4 py-1.5 text-xs font-medium text-white hover:bg-indigo-500 disabled:opacity-50'
                >
                  {isLiveBackend
                    ? '加密保存视觉裁判配置'
                    : '演示模式（接入后端后可保存）'}
                </button>
              </div>
            </div>
          </div>
        )}

        {/* Tab 5: Phase 2 错误日志分析预览 */}
        {activeTab === 'error-logs' && (
          <div className='space-y-4'>
            <div className='rounded-2xl border border-sky-500/30 bg-sky-500/5 p-4 text-xs'>
              <div className='font-semibold text-sky-700 dark:text-sky-300'>
                Phase 2 扩展位预览：直连 sub2api 错误日志与模型失配事件
              </div>
              <p className='text-muted-copy mt-1 leading-relaxed'>
                复用同一条 <code className='font-mono'>sub2api-postgres</code>{' '}
                只读连接与{' '}
                <code className='font-mono'>/api/v1/admin/ops/errors</code>
                ，将主动降智探测与线上报错统一排障，绝不复制日志数据。
              </p>
            </div>

            <div className='bg-card-surface overflow-hidden rounded-2xl border shadow-2xs'>
              <div className='overflow-x-auto'>
                <table className='w-full text-left text-xs'>
                  <thead>
                    <tr className='text-muted-copy border-b text-[11px]'>
                      <th className='px-4 py-2.5 font-medium'>时间</th>
                      <th className='px-4 py-2.5 font-medium'>
                        sub2 分组 / 账号
                      </th>
                      <th className='px-4 py-2.5 font-medium'>模型</th>
                      <th className='px-4 py-2.5 font-medium'>阶段 / 状态码</th>
                      <th className='px-4 py-2.5 font-medium'>错误摘要</th>
                    </tr>
                  </thead>
                  <tbody className='divide-y'>
                    {errorLogs.map((log) => (
                      <tr key={log.id} className='hover:bg-muted-surface/40'>
                        <td className='text-muted-copy px-4 py-3 whitespace-nowrap'>
                          {formatRelativeTime(log.createdAt)}
                        </td>
                        <td className='px-4 py-3'>
                          <div className='font-mono text-[11px] font-medium'>
                            {log.groupName}
                          </div>
                          <div className='text-muted-copy text-[11px]'>
                            {log.accountAlias}
                          </div>
                        </td>
                        <td className='px-4 py-3 font-mono text-[11px]'>
                          {log.model}
                        </td>
                        <td className='px-4 py-3'>
                          <span
                            className={cn(
                              'rounded px-1.5 py-0.5 font-mono text-[11px] font-medium',
                              log.httpStatus >= 500 || log.httpStatus === 200
                                ? 'bg-rose-500/10 text-rose-600 dark:text-rose-400'
                                : 'bg-amber-500/10 text-amber-700 dark:text-amber-300'
                            )}
                          >
                            {log.phase} · {log.httpStatus}
                          </span>
                        </td>
                        <td className='max-w-md px-4 py-3 font-mono text-[11px]'>
                          {log.message}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            </div>
          </div>
        )}
      </main>

      <ProbeSnapshotDrawer
        run={selectedRun}
        onClose={() => setSelectedRun(null)}
        onFetchArtwork={onFetchRunArtwork}
        onDeleteRun={
          onDeleteProbeRun
            ? async (runUid) => {
                const ok = await handleDeleteSingleRun(runUid)
                if (!ok) {
                  throw new Error('delete failed')
                }
              }
            : undefined
        }
      />

      <ProbeConfigModal
        group={editingGroup}
        onClose={() => setEditingGroup(null)}
        onSave={onUpdateGroupConfig}
      />
    </div>
  )
}
