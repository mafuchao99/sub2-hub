import {
  Activity,
  AlertTriangle,
  Brain,
  Candy,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Database,
  Eye,
  FileWarning,
  Filter,
  Globe,
  Layers,
  Palette,
  Pause,
  Play,
  RefreshCw,
  Server,
  Settings2,
  ShieldAlert,
  ShieldCheck,
  SlidersHorizontal,
} from 'lucide-react'
import { useEffect, useState } from 'react'
import { ScorePill, StatusBadge } from '@/components/ui/status-badge'
import { UptimeBar } from '@/components/ui/uptime-bar'
import { cn, formatDateTime, formatRelativeTime } from '@/lib/utils'
import { getChannelSkipReason } from '@/mock/data'
import type {
  GroupProbeConfig,
  MockSub2ErrorLog,
  ProbeRunRecord,
  PublicVirtualLineSummary,
  RunArtworkDTO,
  Sub2Group,
  Sub2SourceConfig,
  VirtualLineConfig,
  VisionJudgeConfigDTO,
} from '@/types/monitor'
import {
  ProbeConfigModal,
  formatScheduleSummary,
} from './ProbeConfigModal'
import { ProbeSnapshotDrawer } from './ProbeSnapshotDrawer'

type AdminTab =
  | 'groups'
  | 'virtual-lines'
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
  errorLogs: MockSub2ErrorLog[]
  probingChannelId: number | null
  isLiveBackend: boolean
  onFetchRunArtwork?: (
    runUid: string,
    signal?: AbortSignal
  ) => Promise<RunArtworkDTO | null>
  onSaveSource?: (payload: {
    id?: number
    name: string
    baseUrl: string
    readonlyPgDsn: string
  }) => Promise<void>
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
    suite?: 'candy' | 'panda'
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
  errorLogs,
  probingChannelId,
  isLiveBackend,
  onFetchRunArtwork,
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
  const [expandedGroupIds, setExpandedGroupIds] = useState<number[]>(
    groups.map((g) => g.id)
  )
  const [showSkippedChannels, setShowSkippedChannels] = useState<boolean>(true)
  const [selectedRun, setSelectedRun] = useState<ProbeRunRecord | null>(null)
  const [editingGroup, setEditingGroup] = useState<Sub2Group | null>(null)
  const [verdictFilter, setVerdictFilter] = useState<string>('all')
  const [suiteFilter, setSuiteFilter] = useState<'all' | 'candy' | 'panda'>(
    'all'
  )
  const [syncing, setSyncing] = useState(false)
  const [syncToast, setSyncToast] = useState<string | null>(null)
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
  const [judgeTimeoutSec, setJudgeTimeoutSec] = useState(visionJudge.timeoutSec || 30)
  const [savingConfig, setSavingConfig] = useState(false)
  const [newLineName, setNewLineName] = useState('')
  const [newLineSlug, setNewLineSlug] = useState('')
  const [newLineBadge, setNewLineBadge] = useState('Pro · 不降智 · 企业级')
  const [newLinePolicyId, setNewLinePolicyId] = useState<number>(
    groups[0]?.id ?? 0
  )

  useEffect(() => {
    if (sources[0]) {
      setSourceNameInput(sources[0].name)
      setSourceBaseInput(sources[0].baseUrl)
    }
  }, [sources[0]?.id, sources[0]?.name, sources[0]?.baseUrl])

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

  useEffect(() => {
    if (!newLinePolicyId && groups[0]) {
      setNewLinePolicyId(groups[0].id)
    }
  }, [groups, newLinePolicyId])

  const resolveSkipReason = (
    g: Sub2Group,
    ch: Sub2Group['channels'][number]
  ): string | null => {
    if (isLiveBackend && typeof ch.skipReason === 'string') {
      return ch.skipReason.trim() ? ch.skipReason : null
    }
    return getChannelSkipReason(g, ch)
  }

  const allChannels = groups.flatMap((g) =>
    g.channels.map((ch) => ({
      group: g,
      channel: ch,
      skipReason: resolveSkipReason(g, ch),
    }))
  )

  const enabledSourceNames = new Set(
    sources.filter((s) => s.enabled !== false).map((s) => s.name)
  )
  const activeMonitoredChannels = allChannels.filter(
    (item) => item.skipReason === null
  )
  const autoScheduledChannels = activeMonitoredChannels.filter(
    (item) =>
      item.group.enabled !== false &&
      (!isLiveBackend ||
        sources.length === 0 ||
        enabledSourceNames.has(item.group.sourceName))
  )
  const skippedChannels = allChannels.filter((item) => item.skipReason !== null)
  const degradedChannels = activeMonitoredChannels.filter(
    (item) =>
      item.channel.lastStatus === 'suspected_degraded' ||
      item.channel.lastStatus === 'offline'
  )

  const filteredRuns = probeRuns.filter((r) => {
    const suiteMatch =
      suiteFilter === 'all' ? true : (r.suite ?? 'candy') === suiteFilter
    const verdictMatch =
      verdictFilter === 'all' ? true : r.verdict === verdictFilter
    return suiteMatch && verdictMatch
  })

  const toggleExpandGroup = (policyId: number) => {
    setExpandedGroupIds((prev) =>
      prev.includes(policyId)
        ? prev.filter((id) => id !== policyId)
        : [...prev, policyId]
    )
  }

  const handleSyncFromSub2 = async (sourceId?: number) => {
    setSyncing(true)
    try {
      if (isLiveBackend && onSyncSource && sourceId) {
        await onSyncSource(sourceId)
        setSyncToast('已从 sub2api-postgres (只读) 完成最新分组与上游渠道同步')
      } else {
        await new Promise((r) => setTimeout(r, 500))
        setSyncToast(
          '演示模式：已模拟从 sub2api-postgres (只读) 同步分组与上游渠道配置（不复制明文 Key）'
        )
      }
    } catch (err) {
      setSyncToast(`同步失败：${err instanceof Error ? err.message : String(err)}`)
    } finally {
      setSyncing(false)
      setTimeout(() => setSyncToast(null), 4000)
    }
  }

  const handleSaveSourceForm = async () => {
    if (!onSaveSource) return
    setSavingConfig(true)
    try {
      await onSaveSource({
        id: sources[0]?.id,
        name: sourceNameInput.trim() || 'prod-sub2api',
        baseUrl: sourceBaseInput.trim() || 'http://sub2-bridge:8080',
        readonlyPgDsn: dsnInput.trim(),
      })
      setDsnInput('')
      setSyncToast('Sub2 只读数据源已加密保存（AES-256-GCM）')
    } catch (err) {
      setSyncToast(`保存失败：${err instanceof Error ? err.message : String(err)}`)
    } finally {
      setSavingConfig(false)
      setTimeout(() => setSyncToast(null), 4000)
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
      setSyncToast('方案 A 独立视觉裁判配置已加密保存')
    } catch (err) {
      setSyncToast(`保存失败：${err instanceof Error ? err.message : String(err)}`)
    } finally {
      setSavingConfig(false)
      setTimeout(() => setSyncToast(null), 4000)
    }
  }

  return (
    <div className='mx-auto flex w-full max-w-7xl flex-col gap-5 px-4 py-5 lg:flex-row lg:px-6'>
      {/* 左侧后台导航栏 */}
      <aside className='lg:w-56 lg:shrink-0'>
        <div className='bg-card-surface rounded-2xl border p-2.5 shadow-xs'>
          <div className='text-muted-copy mb-2 px-2.5 pt-1 text-[11px] font-semibold uppercase tracking-wider'>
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
                      ? 'bg-slate-900 text-white dark:bg-slate-100 dark:text-slate-950'
                      : 'text-muted-copy hover:bg-muted-surface hover:text-foreground'
                  )}
                >
                  <span className='flex items-center gap-2'>
                    <Icon className='h-4 w-4 shrink-0' />
                    {item.label}
                  </span>
                  {item.badge && (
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
                  )}
                </button>
              )
            })}
          </nav>

          {/* 快捷对照卡：对外线路汇总状态 */}
          <div className='mt-4 hidden border-t pt-3 lg:block'>
            <div className='text-muted-copy mb-2 px-2 text-[11px] font-medium'>
              对外企业线路实时状态
            </div>
            <div className='space-y-1.5'>
              {publicSummaries.map((line) => (
                <div
                  key={line.slug}
                  className='bg-muted-surface/60 rounded-lg px-2.5 py-2 text-xs'
                >
                  <div className='flex items-center justify-between'>
                    <span className='truncate font-medium'>{line.name}</span>
                    <ScorePill score={line.overallScore} />
                  </div>
                  <div className='text-muted-copy mt-1 flex items-center justify-between text-[11px]'>
                    <span>
                      健康权重 {Math.round(line.healthyWeightRatio * 100)}%
                    </span>
                    <span
                      className={cn(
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
                </div>
              ))}
            </div>
            <button
              type='button'
              onClick={onSwitchToEmbedPreview}
              className='hover:bg-muted-surface mt-2.5 flex w-full items-center justify-center gap-1.5 rounded-lg border py-1.5 text-xs font-medium transition-colors'
            >
              <Eye className='h-3.5 w-3.5' />
              预览用户嵌入视角
            </button>
          </div>
        </div>
      </aside>

      {/* 主内容区 */}
      <main className='min-w-0 flex-1 space-y-5'>
        {/* Tab 1: sub2 分组 → 组内上游渠道树形管理 */}
        {activeTab === 'groups' && (
          <>
            {/* 降智告警横幅 */}
            {degradedChannels.map(({ group, channel }) => (
              <div
                key={channel.id}
                className={cn(
                  'flex flex-col gap-3 rounded-2xl border p-4 sm:flex-row sm:items-center sm:justify-between',
                  channel.excludedFromPublic
                    ? 'border-violet-500/30 bg-violet-500/5'
                    : 'border-rose-500/35 bg-rose-500/10'
                )}
              >
                <div className='flex items-start gap-3'>
                  <AlertTriangle
                    className={cn(
                      'mt-0.5 h-5 w-5 shrink-0',
                      channel.excludedFromPublic
                        ? 'text-violet-500'
                        : 'text-rose-500'
                    )}
                  />
                  <div className='space-y-1 text-xs'>
                    <div className='flex flex-wrap items-center gap-2 text-sm font-semibold'>
                      <span>
                        [{group.displayAlias} → {channel.name}] 点对点探测疑似降智
                      </span>
                      <StatusBadge
                        status={
                          channel.excludedFromPublic
                            ? 'isolated'
                            : channel.lastStatus
                        }
                      />
                    </div>
                    <p className='text-muted-copy leading-relaxed'>
                      直连{' '}
                      <code className='bg-muted-surface rounded px-1 py-0.5 font-mono text-[11px]'>
                        {channel.baseUrl}
                      </code>{' '}
                      探测模型{' '}
                      <code className='bg-muted-surface rounded px-1 py-0.5 font-mono text-[11px]'>
                        {group.probeConfig.targetModel}
                      </code>
                      ：触发告警{' '}
                      <span className='font-medium text-rose-600 dark:text-rose-400'>
                        {channel.redFlags.join(' / ') || '质量异常'}
                      </span>
                      。
                      {channel.excludedFromPublic
                        ? ' 已在监测侧排除出对外汇总（不修改 sub2api 数据库）。'
                        : ' 因组内其他健康上游权重充足，对外企业线路仍显示满血正常。'}
                    </p>
                  </div>
                </div>

                <div className='flex shrink-0 items-center gap-2'>
                  <button
                    type='button'
                    onClick={() => {
                      const latest = probeRuns.find(
                        (r) => r.channelId === channel.id
                      )
                      if (latest) setSelectedRun(latest)
                    }}
                    className='bg-card-surface hover:bg-muted-surface rounded-lg border px-3 py-1.5 text-xs font-medium'
                  >
                    看糖果题快照
                  </button>
                  <button
                    type='button'
                    onClick={() =>
                      onToggleChannelExcludePublic(group.id, channel.id)
                    }
                    className={cn(
                      'rounded-lg px-3 py-1.5 text-xs font-medium text-white transition-colors',
                      channel.excludedFromPublic
                        ? 'bg-violet-600 hover:bg-violet-500'
                        : 'bg-rose-600 hover:bg-rose-500'
                    )}
                  >
                    {channel.excludedFromPublic
                      ? '恢复计入汇总'
                      : '排除出对外汇总'}
                  </button>
                </div>
              </div>
            ))}

            {/* 顶部 4 格总览 */}
            <div className='bg-card-surface grid grid-cols-2 divide-y rounded-2xl border shadow-xs sm:grid-cols-4 sm:divide-x sm:divide-y-0'>
              <div className='px-4 py-3.5'>
                <div className='text-muted-copy text-xs'>纳管 sub2api 分组</div>
                <div className='mt-1 text-2xl font-bold tabular-nums'>
                  {groups.length}
                </div>
                <div className='text-muted-copy text-[11px]'>
                  按分组统一设旗舰模型与时间
                </div>
              </div>
              <div className='px-4 py-3.5'>
                <div className='text-muted-copy text-xs'>自动定时探测渠道</div>
                <div className='mt-1 text-2xl font-bold tabular-nums text-emerald-600 dark:text-emerald-400'>
                  {autoScheduledChannels.length}
                  <span className='text-muted-copy ml-1 text-xs font-normal'>
                    / {allChannels.length}
                  </span>
                </div>
                <div className='text-muted-copy text-[11px]'>
                  {activeMonitoredChannels.length > autoScheduledChannels.length
                    ? `另 ${activeMonitoredChannels.length - autoScheduledChannels.length} 个所在分组已暂停（仅手动）`
                    : '点对点直连各渠道 base_url'}
                </div>
              </div>
              <div className='px-4 py-3.5'>
                <div className='text-muted-copy text-xs'>已过滤 / 不测渠道</div>
                <div className='mt-1 text-2xl font-bold tabular-nums text-slate-500'>
                  {skippedChannels.length}
                </div>
                <div className='text-muted-copy text-[11px]'>
                  自动跳过 · 0 Token 消耗
                </div>
              </div>
              <div className='px-4 py-3.5'>
                <div className='text-muted-copy text-xs'>发现疑似降智上游</div>
                <div className='mt-1 text-2xl font-bold tabular-nums text-rose-500'>
                  {degradedChannels.length}
                </div>
                <div className='text-muted-copy text-[11px]'>
                  精准定位到 sub2 account_id
                </div>
              </div>
            </div>

            {/* 工具栏 */}
            <div className='flex flex-wrap items-center justify-between gap-2'>
              <div className='text-muted-copy text-xs'>
                从 <code className='font-mono'>sub2api-postgres</code>（只读）实时拉取分组下的上游配置，
                由 <code className='font-mono'>sub2-hub</code> 直接向各勾选渠道发请求测试。
              </div>
              <label className='text-muted-copy inline-flex cursor-pointer items-center gap-1.5 text-xs'>
                <input
                  type='checkbox'
                  checked={showSkippedChannels}
                  onChange={(e) => setShowSkippedChannels(e.target.checked)}
                  className='h-3.5 w-3.5 accent-emerald-600'
                />
                显示已过滤/不测渠道 ({skippedChannels.length})
              </label>
            </div>

            {/* 分组树形列表 */}
            <div className='space-y-4'>
              {groups.map((group) => {
                const expanded = expandedGroupIds.includes(group.id)
                const groupChannels = group.channels.map((ch) => ({
                  channel: ch,
                  skipReason: resolveSkipReason(group, ch),
                }))
                const monitoredCount = groupChannels.filter(
                  (c) => c.skipReason === null
                ).length
                const visibleChannels = showSkippedChannels
                  ? groupChannels
                  : groupChannels.filter((c) => c.skipReason === null)

                return (
                  <div
                    key={group.id}
                    className='bg-card-surface overflow-hidden rounded-2xl border shadow-xs'
                  >
                    {/* 分组头部：统一策略栏 */}
                    <div className='flex flex-col gap-3 border-b bg-slate-50/60 px-4 py-3.5 sm:flex-row sm:items-center sm:justify-between dark:bg-slate-900/40'>
                      <div className='flex items-start gap-2.5'>
                        <button
                          type='button'
                          onClick={() => toggleExpandGroup(group.id)}
                          className='text-muted-copy hover:bg-muted-surface mt-0.5 rounded p-1'
                          aria-label='展开或折叠分组'
                        >
                          {expanded ? (
                            <ChevronDown className='h-4 w-4' />
                          ) : (
                            <ChevronRight className='h-4 w-4' />
                          )}
                        </button>
                        <div className='space-y-1'>
                          <div className='flex flex-wrap items-center gap-2'>
                            <span className='font-semibold'>
                              {group.displayAlias}
                            </span>
                            <span className='bg-card-surface text-muted-copy rounded border px-1.5 py-0.5 font-mono text-[11px]'>
                              sub2 Group #{group.sub2GroupId} ({group.groupName})
                            </span>
                            <span className='rounded border border-emerald-500/25 bg-emerald-500/10 px-1.5 py-0.5 font-mono text-[11px] font-medium text-emerald-700 dark:text-emerald-400'>
                              探测模型：{group.probeConfig.targetModel}
                            </span>
                            {group.enabled === false && (
                              <span className='rounded border border-amber-500/35 bg-amber-500/10 px-1.5 py-0.5 text-[11px] font-medium text-amber-700 dark:text-amber-300'>
                                自动探测已暂停
                              </span>
                            )}
                          </div>
                          <div className='text-muted-copy flex flex-wrap items-center gap-3 text-xs'>
                            <span>
                              定时：
                              {formatScheduleSummary(
                                group.probeConfig,
                                group.enabled ?? true
                              )}
                            </span>
                            <span>
                              熊猫：
                              {group.probeConfig.enablePandaProbe
                                ? `${group.probeConfig.pandaIntervalMinutes >= 60 && group.probeConfig.pandaIntervalMinutes % 60 === 0 ? `每 ${group.probeConfig.pandaIntervalMinutes / 60} 小时` : `每 ${group.probeConfig.pandaIntervalMinutes} 分钟`} · ${(group.probeConfig.pandaSampleMode ?? 'rotate') === 'all' ? '全组' : '轮询 1 渠道'}`
                                : '已关闭'}
                            </span>
                            <span>
                              协议：
                              <code className='font-mono'>
                                {group.probeConfig.apiMode}
                              </code>
                              （reasoning: {group.probeConfig.reasoningEffort}）
                            </span>
                            <span className='inline-flex items-center gap-1'>
                              <Filter className='h-3 w-3' />
                              参与探测{' '}
                              <strong className='text-foreground'>
                                {monitoredCount}
                              </strong>{' '}
                              / {group.channels.length} 个上游
                            </span>
                          </div>
                        </div>
                      </div>

                      <div className='flex shrink-0 items-center gap-2 pl-8 sm:pl-0'>
                        {onToggleGroupEnabled && (
                          <button
                            type='button'
                            onClick={() => onToggleGroupEnabled(group.id)}
                            className={cn(
                              'inline-flex items-center gap-1.5 rounded-lg border px-2.5 py-1.5 text-xs font-medium transition-colors',
                              group.enabled === false
                                ? 'border-emerald-500/40 bg-emerald-500/10 text-emerald-700 hover:bg-emerald-500/20 dark:text-emerald-300'
                                : 'bg-card-surface hover:bg-muted-surface text-amber-700 dark:text-amber-300'
                            )}
                          >
                            {group.enabled === false ? (
                              <>
                                <Play className='h-3.5 w-3.5' />
                                恢复自动探测
                              </>
                            ) : (
                              <>
                                <Pause className='h-3.5 w-3.5' />
                                暂停自动探测
                              </>
                            )}
                          </button>
                        )}
                        <button
                          type='button'
                          onClick={() => setEditingGroup(group)}
                          className='bg-card-surface hover:bg-muted-surface inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-medium'
                        >
                          <Settings2 className='h-3.5 w-3.5 text-sky-500' />
                          模型 / 时间 / 过滤规则
                        </button>
                      </div>
                    </div>

                    {/* 分组底下展开的所有上游渠道行 */}
                    {expanded && (
                      <div className='divide-y'>
                        {visibleChannels.map(({ channel, skipReason }) => {
                          const isSkipped = skipReason !== null
                          const isProbing = probingChannelId === channel.id
                          return (
                            <div
                              key={channel.id}
                              className={cn(
                                'px-4 py-3.5 transition-colors',
                                isSkipped
                                  ? 'bg-muted-surface/25 opacity-75'
                                  : 'hover:bg-muted-surface/35',
                                !isSkipped &&
                                  channel.lastStatus === 'suspected_degraded' &&
                                  !channel.excludedFromPublic &&
                                  'bg-rose-500/[0.03]'
                              )}
                            >
                              <div className='flex flex-col gap-3 lg:flex-row lg:items-center lg:justify-between'>
                                {/* 左：单渠道开关 + 渠道基础信息 */}
                                <div className='flex items-start gap-3'>
                                  <button
                                    type='button'
                                    role='switch'
                                    aria-checked={channel.probeEnabled}
                                    title={
                                      channel.probeEnabled
                                        ? '点击关闭：不测试此渠道（0 消耗）'
                                        : '点击开启：纳入定时探测'
                                    }
                                    onClick={() =>
                                      onToggleChannelProbe(group.id, channel.id)
                                    }
                                    className={cn(
                                      'relative mt-0.5 inline-flex h-5 w-9 shrink-0 cursor-pointer items-center rounded-full transition-colors',
                                      channel.probeEnabled
                                        ? 'bg-emerald-600'
                                        : 'bg-slate-300 dark:bg-slate-700'
                                    )}
                                  >
                                    <span
                                      className={cn(
                                        'inline-block h-3.5 w-3.5 transform rounded-full bg-white shadow transition-transform',
                                        channel.probeEnabled
                                          ? 'translate-x-4.5'
                                          : 'translate-x-1'
                                      )}
                                    />
                                  </button>

                                  <div className='min-w-0 space-y-1'>
                                    <div className='flex flex-wrap items-center gap-2'>
                                      <span className='text-sm font-medium'>
                                        {channel.name}
                                      </span>
                                      <span className='bg-muted-surface text-muted-copy rounded px-1.5 py-0.5 font-mono text-[10px]'>
                                        Account #{channel.sub2AccountId}
                                      </span>
                                      <span
                                        className={cn(
                                          'rounded px-1.5 py-0.5 font-mono text-[10px] font-medium',
                                          channel.accountType === 'apikey'
                                            ? 'bg-sky-500/10 text-sky-700 dark:text-sky-300'
                                            : 'bg-amber-500/10 text-amber-700 dark:text-amber-300'
                                        )}
                                      >
                                        {channel.accountType}
                                      </span>
                                      <StatusBadge
                                        status={
                                          isSkipped
                                            ? 'skipped'
                                            : channel.lastStatus
                                        }
                                      />
                                      {!isSkipped &&
                                        channel.excludedFromPublic && (
                                          <StatusBadge status='isolated' />
                                        )}
                                    </div>

                                    <div className='text-muted-copy flex flex-wrap items-center gap-x-3 gap-y-1 text-[11px]'>
                                      <span className='inline-flex items-center gap-1 font-mono'>
                                        <Globe className='h-3 w-3' />
                                        {channel.baseUrl}
                                      </span>
                                      <span>代理：{channel.proxyLabel}</span>
                                      {channel.modelMappingHint && (
                                        <span>
                                          映射：{channel.modelMappingHint}
                                        </span>
                                      )}
                                      {isSkipped && (
                                        <span className='font-medium text-amber-600 dark:text-amber-400'>
                                          ↳ {skipReason}
                                        </span>
                                      )}
                                    </div>
                                  </div>
                                </div>

                                {/* 右：探测读数 + 操作按钮 */}
                                <div className='flex flex-wrap items-center gap-3 pl-12 lg:pl-0'>
                                  {!isSkipped ? (
                                    <>
                                      <div className='text-muted-copy flex items-center gap-3 text-xs'>
                                        <div>
                                          <span>得分 </span>
                                          <ScorePill score={channel.lastScore} />
                                        </div>
                                        <div>
                                          <span>思考 </span>
                                          <span
                                            className={cn(
                                              'font-medium tabular-nums',
                                              channel.avgReasoningTokens === 0
                                                ? 'text-rose-500'
                                                : 'text-foreground'
                                            )}
                                          >
                                            {channel.avgReasoningTokens}
                                          </span>
                                        </div>
                                        <div>
                                          <span>TTFT </span>
                                          <span className='text-foreground font-medium tabular-nums'>
                                            {channel.avgTtftMs}ms
                                          </span>
                                        </div>
                                      </div>

                                      <button
                                        type='button'
                                        disabled={isProbing}
                                        onClick={() =>
                                          onTriggerChannelProbe(
                                            group.id,
                                            channel.id,
                                            'candy'
                                          )
                                        }
                                        className='hover:bg-muted-surface inline-flex items-center gap-1 rounded-lg border px-2.5 py-1 text-xs font-medium disabled:opacity-60'
                                      >
                                        <Play
                                          className={cn(
                                            'h-3 w-3',
                                            isProbing && 'animate-spin'
                                          )}
                                        />
                                        {isProbing ? '探测中...' : '测糖果'}
                                      </button>

                                      <button
                                        type='button'
                                        disabled={isProbing}
                                        onClick={() =>
                                          onTriggerChannelProbe(
                                            group.id,
                                            channel.id,
                                            'panda'
                                          )
                                        }
                                        className='hover:bg-muted-surface inline-flex items-center gap-1 rounded-lg border px-2.5 py-1 text-xs font-medium disabled:opacity-60'
                                      >
                                        测熊猫
                                      </button>

                                      <button
                                        type='button'
                                        title='仅影响 sub2-hub 对外企业线路汇总分，绝不修改 sub2api 数据库'
                                        onClick={() =>
                                          onToggleChannelExcludePublic(
                                            group.id,
                                            channel.id
                                          )
                                        }
                                        className={cn(
                                          'inline-flex items-center gap-1 rounded-lg border px-2.5 py-1 text-xs font-medium',
                                          channel.excludedFromPublic
                                            ? 'border-violet-500/40 bg-violet-500/10 text-violet-700 dark:text-violet-300'
                                            : 'hover:bg-muted-surface'
                                        )}
                                      >
                                        {channel.excludedFromPublic ? (
                                          <>
                                            <ShieldCheck className='h-3 w-3' />
                                            恢复计入汇总
                                          </>
                                        ) : (
                                          <>
                                            <ShieldAlert className='h-3 w-3 text-amber-500' />
                                            排除出汇总
                                          </>
                                        )}
                                      </button>
                                    </>
                                  ) : (
                                    <span className='text-muted-copy text-xs'>
                                      定时调度已跳过 · 不消耗上游额度
                                    </span>
                                  )}
                                </div>
                              </div>

                              {/* 已开启探测渠道的迷你 24h 健康绿条 */}
                              {!isSkipped && channel.timeline24h.length > 0 && (
                                <div className='mt-2.5 pl-12'>
                                  <UptimeBar
                                    buckets={channel.timeline24h.slice(-32)}
                                    heightClass='h-4'
                                  />
                                </div>
                              )}
                            </div>
                          )
                        })}
                      </div>
                    )}
                  </div>
                )
              })}
            </div>
          </>
        )}

        {/* Tab 2: 企业线路聚合配置 */}
        {activeTab === 'virtual-lines' && (
          <div className='space-y-4'>
            <div className='bg-card-surface rounded-2xl border p-4 shadow-xs'>
              <div className='flex flex-col gap-2 sm:flex-row sm:items-center sm:justify-between'>
                <div>
                  <h2 className='text-base font-semibold'>
                    对外「企业线路」汇总规则（三层聚合实时演示）
                  </h2>
                  <p className='text-muted-copy mt-0.5 text-xs'>
                    对外汇总自动只统计「已开启探测且未排除出汇总」的上游渠道；你可以调整各渠道权重，实时观察对外得分变化。
                  </p>
                </div>
                <button
                  type='button'
                  onClick={onSwitchToEmbedPreview}
                  className='inline-flex items-center gap-1.5 rounded-lg bg-emerald-600 px-3 py-1.5 text-xs font-medium text-white hover:bg-emerald-500'
                >
                  <Eye className='h-3.5 w-3.5' />
                  去查看对外汇总效果
                </button>
              </div>
            </div>

            {/* 新建企业线路并绑定 sub2 分组（解决首次部署空库无法通过 UI 创建线路） */}
            {groups.length > 0 && onCreateVirtualLine && (
              <div className='bg-card-surface rounded-2xl border p-4 shadow-xs text-xs space-y-3'>
                <div className='font-semibold text-sm'>
                  新建对外「企业线路」并绑定 sub2 分组
                </div>
                <div className='grid gap-3 sm:grid-cols-4'>
                  <input
                    type='text'
                    value={newLineName}
                    onChange={(e) => setNewLineName(e.target.value)}
                    placeholder='线路名称，如：OpenAI 企业专线'
                    className='bg-surface rounded-lg border px-2.5 py-2 text-xs'
                  />
                  <input
                    type='text'
                    value={newLineSlug}
                    onChange={(e) => setNewLineSlug(e.target.value)}
                    placeholder='英文标识，如：openai-enterprise'
                    className='bg-surface rounded-lg border px-2.5 py-2 font-mono text-xs'
                  />
                  <input
                    type='text'
                    value={newLineBadge}
                    onChange={(e) => setNewLineBadge(e.target.value)}
                    placeholder='标签，如：Pro · 不降智 · 企业级'
                    className='bg-surface rounded-lg border px-2.5 py-2 text-xs'
                  />
                  <select
                    value={newLinePolicyId}
                    onChange={(e) => setNewLinePolicyId(Number(e.target.value))}
                    className='bg-surface rounded-lg border px-2.5 py-2 text-xs'
                  >
                    {groups.map((g) => (
                      <option key={g.id} value={g.id}>
                        绑定 [{g.sourceName}] Group #{g.sub2GroupId} (
                        {g.displayAlias})
                      </option>
                    ))}
                  </select>
                </div>
                <div className='flex justify-end'>
                  <button
                    type='button'
                    disabled={
                      !newLineName.trim() ||
                      !newLineSlug.trim() ||
                      !newLinePolicyId ||
                      savingConfig
                    }
                    onClick={async () => {
                      const selectedGroup = groups.find(
                        (g) => g.id === newLinePolicyId
                      )
                      if (!selectedGroup) return
                      setSavingConfig(true)
                      try {
                        await onCreateVirtualLine({
                          name: newLineName.trim(),
                          slug: newLineSlug.trim(),
                          badge: newLineBadge.trim() || '企业级',
                          policyIds: [selectedGroup.id],
                          sub2GroupIds: [selectedGroup.sub2GroupId],
                          visibleToPublic: true,
                        })
                        setNewLineName('')
                        setNewLineSlug('')
                        setSyncToast('企业线路创建并绑定成功')
                        setTimeout(() => setSyncToast(null), 3500)
                      } catch (err) {
                        setSyncToast(`创建失败：${err instanceof Error ? err.message : String(err)}`)
                      } finally {
                        setSavingConfig(false)
                      }
                    }}
                    className='rounded-lg bg-emerald-600 px-3.5 py-1.5 text-xs font-medium text-white hover:bg-emerald-500 disabled:opacity-50'
                  >
                    创建并公开至 new-api 嵌入页
                  </button>
                </div>
              </div>
            )}

            {virtualLines.map((line) => {
              const summary = publicSummaries.find((s) => s.id === line.id)
              const boundGroups = line.bindings
                .map((b) =>
                  b.policyId
                    ? groups.find((g) => g.id === b.policyId)
                    : groups.find((g) => g.sub2GroupId === b.sub2GroupId)
                )
                .filter((g): g is Sub2Group => Boolean(g))

              return (
                <div
                  key={line.id}
                  className='bg-card-surface rounded-2xl border p-5 shadow-xs'
                >
                  <div className='flex flex-col gap-3 border-b pb-4 sm:flex-row sm:items-center sm:justify-between'>
                    <div>
                      <div className='flex items-center gap-2'>
                        <h3 className='text-base font-semibold'>{line.name}</h3>
                        <span className='bg-muted-surface text-muted-copy rounded px-1.5 py-0.5 font-mono text-[11px]'>
                          绑定分组：
                          {boundGroups.map((g) => `#${g.sub2GroupId}`).join(', ')}
                        </span>
                        {summary && <StatusBadge status={summary.status} />}
                      </div>
                      <p className='text-muted-copy mt-1 text-xs'>
                        满血判定：在役健康上游权重占比 ≥{' '}
                        {Math.round(line.healthyWeightThreshold * 100)}% 且 加权分 ≥{' '}
                        {line.healthyScoreThreshold} 分
                      </p>
                    </div>

                    <div className='flex flex-wrap items-center gap-3'>
                      <button
                        type='button'
                        onClick={() => onToggleVirtualLinePublic(line.id)}
                        className={cn(
                          'rounded-lg border px-3 py-1.5 text-xs font-medium transition-colors',
                          line.visibleToPublic
                            ? 'border-emerald-500/40 bg-emerald-500/10 text-emerald-700 dark:text-emerald-400'
                            : 'hover:bg-muted-surface text-muted-copy'
                        )}
                      >
                        {line.visibleToPublic
                          ? '已公开至 new-api 嵌入页'
                          : '未公开（点击加入对外展示）'}
                      </button>

                      {summary && (
                        <div className='bg-muted-surface/70 flex items-center gap-4 rounded-xl border px-3.5 py-2 text-xs'>
                          <div>
                            <div className='text-muted-copy text-[11px]'>
                              对外汇总分
                            </div>
                            <div className='text-base'>
                              <ScorePill score={summary.overallScore} />
                            </div>
                          </div>
                          <div className='h-7 w-px bg-slate-300/60 dark:bg-slate-700' />
                          <div>
                            <div className='text-muted-copy text-[11px]'>
                              健康权重占比
                            </div>
                            <div className='text-base font-semibold tabular-nums'>
                              {Math.round(summary.healthyWeightRatio * 100)}%
                            </div>
                          </div>
                        </div>
                      )}
                    </div>
                  </div>

                  {boundGroups.map((group) => (
                    <div key={group.id} className='mt-4 overflow-x-auto'>
                      <table className='w-full text-left text-xs'>
                        <thead>
                          <tr className='text-muted-copy border-b text-[11px]'>
                            <th className='pb-2 font-medium'>组内上游渠道</th>
                            <th className='pb-2 font-medium'>探测状态</th>
                            <th className='pb-2 font-medium'>聚合权重</th>
                            <th className='pb-2 text-right font-medium'>
                              监测侧汇总控制
                            </th>
                          </tr>
                        </thead>
                        <tbody className='divide-y'>
                          {group.channels.map((ch) => {
                            const skipReason = resolveSkipReason(group, ch)
                            const isSkipped = skipReason !== null
                            return (
                              <tr
                                key={ch.id}
                                className={cn(isSkipped && 'opacity-60')}
                              >
                                <td className='py-3 pr-3'>
                                  <div className='font-medium'>{ch.name}</div>
                                  <div className='text-muted-copy font-mono text-[11px]'>
                                    Account #{ch.sub2AccountId} · {ch.baseUrl}
                                  </div>
                                </td>
                                <td className='py-3 pr-3'>
                                  <div className='flex items-center gap-2'>
                                    <StatusBadge
                                      status={
                                        isSkipped
                                          ? 'skipped'
                                          : ch.excludedFromPublic
                                            ? 'isolated'
                                            : ch.lastStatus
                                      }
                                    />
                                    {!isSkipped && (
                                      <ScorePill score={ch.lastScore} />
                                    )}
                                  </div>
                                </td>
                                <td className='py-3 pr-3'>
                                  {!isSkipped ? (
                                    <div className='flex items-center gap-2'>
                                      <SlidersHorizontal className='text-muted-copy h-3.5 w-3.5' />
                                      <input
                                        type='range'
                                        min={5}
                                        max={100}
                                        step={5}
                                        value={ch.weight}
                                        onChange={(e) =>
                                          onUpdateChannelWeight(
                                            group.id,
                                            ch.id,
                                            Number(e.target.value)
                                          )
                                        }
                                        className='w-24 accent-emerald-600'
                                      />
                                      <span className='w-7 font-mono tabular-nums'>
                                        {ch.weight}
                                      </span>
                                    </div>
                                  ) : (
                                    <span className='text-muted-copy text-[11px]'>
                                      {skipReason}
                                    </span>
                                  )}
                                </td>
                                <td className='py-3 text-right'>
                                  {!isSkipped ? (
                                    <button
                                      type='button'
                                      onClick={() =>
                                        onToggleChannelExcludePublic(
                                          group.id,
                                          ch.id
                                        )
                                      }
                                      className='hover:bg-muted-surface rounded-lg border px-2.5 py-1 text-[11px] font-medium'
                                    >
                                      {ch.excludedFromPublic
                                        ? '恢复计入汇总'
                                        : '排除出汇总'}
                                    </button>
                                  ) : (
                                    <button
                                      type='button'
                                      onClick={() =>
                                        onToggleChannelProbe(group.id, ch.id)
                                      }
                                      className='hover:bg-muted-surface rounded-lg border px-2.5 py-1 text-[11px] font-medium'
                                    >
                                      {ch.probeEnabled ? '规则过滤中' : '开启探测'}
                                    </button>
                                  )}
                                </td>
                              </tr>
                            )
                          })}
                        </tbody>
                      </table>
                    </div>
                  ))}
                </div>
              )
            })}
          </div>
        )}

        {/* Tab 3: 探测流水与作品快照 */}
        {activeTab === 'runs' && (
          <div className='bg-card-surface rounded-2xl border shadow-xs'>
            <div className='flex flex-col gap-3 border-b px-5 py-4 sm:flex-row sm:items-center sm:justify-between'>
              <div>
                <h2 className='text-base font-semibold'>
                  点对点探测流水与作品快照
                </h2>
                <p className='text-muted-copy mt-0.5 text-xs'>
                  每条记录精确对应单个 sub2api 上游账号（account_id），点击任意一行查看动态糖果题或熊猫 SVG 作品与视觉裁判详情。
                </p>
              </div>
              <div className='flex flex-wrap items-center gap-2'>
                <div className='bg-muted-surface inline-flex rounded-lg border p-0.5 text-xs'>
                  {(
                    [
                      { v: 'all', label: '全部套件' },
                      { v: 'candy', label: '糖果答题' },
                      { v: 'panda', label: '熊猫 SVG' },
                    ] as const
                  ).map((opt) => (
                    <button
                      key={opt.v}
                      type='button'
                      onClick={() => setSuiteFilter(opt.v)}
                      className={cn(
                        'rounded-md px-2.5 py-1 font-medium',
                        suiteFilter === opt.v
                          ? 'bg-card-surface shadow-xs'
                          : 'text-muted-copy'
                      )}
                    >
                      {opt.label}
                    </button>
                  ))}
                </div>
                <div className='bg-muted-surface inline-flex rounded-lg border p-0.5 text-xs'>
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
                      onClick={() => setVerdictFilter(opt.v)}
                      className={cn(
                        'rounded-md px-2.5 py-1 font-medium',
                        verdictFilter === opt.v
                          ? 'bg-card-surface shadow-xs'
                          : 'text-muted-copy'
                      )}
                    >
                      {opt.label}
                    </button>
                  ))}
                </div>
              </div>
            </div>

            <div className='overflow-x-auto'>
              <table className='w-full text-left text-xs'>
                <thead>
                  <tr className='text-muted-copy border-b text-[11px]'>
                    <th className='px-4 py-2.5 font-medium'>时间</th>
                    <th className='px-4 py-2.5 font-medium'>探测套件</th>
                    <th className='px-4 py-2.5 font-medium'>上游渠道 / 分组</th>
                    <th className='px-4 py-2.5 font-medium'>请求 / 响应模型</th>
                    <th className='px-4 py-2.5 font-medium'>判定</th>
                    <th className='px-4 py-2.5 font-medium'>总分</th>
                    <th className='px-4 py-2.5 font-medium'>思考 Tokens</th>
                    <th className='px-4 py-2.5 font-medium'>TTFT</th>
                    <th className='px-4 py-2.5 text-right font-medium'>快照</th>
                  </tr>
                </thead>
                <tbody className='divide-y'>
                  {filteredRuns.length === 0 ? (
                    <tr>
                      <td
                        colSpan={9}
                        className='text-muted-copy px-4 py-10 text-center text-xs'
                      >
                        当前筛选条件下暂无探测记录。
                      </td>
                    </tr>
                  ) : (
                    filteredRuns.map((run) => {
                      const isPanda = run.suite === 'panda'
                      return (
                        <tr
                          key={run.id}
                          onClick={() => setSelectedRun(run)}
                          className='hover:bg-muted-surface/50 cursor-pointer transition-colors'
                        >
                          <td className='text-muted-copy px-4 py-3 whitespace-nowrap tabular-nums'>
                            {formatDateTime(run.createdAt)}
                          </td>
                          <td className='px-4 py-3 whitespace-nowrap'>
                            {isPanda ? (
                              <span className='inline-flex items-center gap-1 rounded-md border border-indigo-500/30 bg-indigo-500/10 px-2 py-0.5 text-[11px] font-medium text-indigo-700 dark:text-indigo-300'>
                                <Palette className='h-3 w-3' />
                                熊猫 SVG{run.hasArtwork ? ' · 有图' : ''}
                              </span>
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
                          <td className='px-4 py-3 tabular-nums whitespace-nowrap'>
                            {run.ttftMs > 0
                              ? `${run.ttftMs} ms`
                              : run.totalMs > 0
                                ? `-- / ${(run.totalMs / 1000).toFixed(1)}s`
                                : '0 ms'}
                          </td>
                          <td className='px-4 py-3 text-right whitespace-nowrap'>
                            <span className='font-medium text-sky-600 dark:text-sky-400'>
                              {isPanda ? '查看 SVG →' : '查看详情 →'}
                            </span>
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
            {syncToast && (
              <div className='flex items-center gap-2 rounded-xl border border-emerald-500/30 bg-emerald-500/10 px-4 py-2.5 text-xs text-emerald-700 dark:text-emerald-300'>
                <CheckCircle2 className='h-4 w-4' />
                {syncToast}
              </div>
            )}

            {sources.map((src) => (
              <div
                key={src.id}
                className='bg-card-surface rounded-2xl border p-5 shadow-xs'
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
                      Admin API：{src.baseUrl} · Key：{src.adminKeyMasked}
                    </p>
                  </div>
                  <button
                    type='button'
                    onClick={() => handleSyncFromSub2(src.id)}
                    disabled={syncing}
                    className='hover:bg-muted-surface inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-medium'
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
                      {src.lastSyncedAt ? formatRelativeTime(src.lastSyncedAt) : '尚未同步'}
                    </div>
                  </div>
                </div>
              </div>
            ))}

            {/* 配置/更新 Sub2 只读 Postgres 连接 */}
            <div className='bg-card-surface space-y-3 rounded-2xl border p-5 shadow-xs text-xs'>
              <div className='font-semibold text-sm'>
                配置 sub2api-postgres 只读连接（零写入 · 自动开启 READ ONLY 事务）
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
                  {isLiveBackend ? '加密保存只读数据源' : '演示模式（接入后端后可保存）'}
                </button>
              </div>
            </div>

            {/* 方案 A 独立视觉裁判配置 */}
            <div className='bg-card-surface space-y-3 rounded-2xl border p-5 shadow-xs text-xs'>
              <div className='flex items-center justify-between'>
                <div>
                  <div className='text-sm font-semibold'>
                    方案 A · 独立视觉裁判配置（熊猫 SVG 渲染 PNG 自动验图）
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
                  视觉裁判 API Key（当前：{visionJudge.apiKeyMasked || '未配置'}，留空保持不变）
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
                  {isLiveBackend ? '加密保存视觉裁判配置' : '演示模式（接入后端后可保存）'}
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
                复用同一条 <code className='font-mono'>sub2api-postgres</code> 只读连接与{' '}
                <code className='font-mono'>/api/v1/admin/ops/errors</code>，将主动降智探测与线上报错统一排障，绝不复制日志数据。
              </p>
            </div>

            <div className='bg-card-surface overflow-hidden rounded-2xl border shadow-xs'>
              <div className='overflow-x-auto'>
                <table className='w-full text-left text-xs'>
                  <thead>
                    <tr className='text-muted-copy border-b text-[11px]'>
                      <th className='px-4 py-2.5 font-medium'>时间</th>
                      <th className='px-4 py-2.5 font-medium'>sub2 分组 / 账号</th>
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
      />

      <ProbeConfigModal
        group={editingGroup}
        onClose={() => setEditingGroup(null)}
        onSave={onUpdateGroupConfig}
      />
    </div>
  )
}
