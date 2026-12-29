import {
  AlertTriangle,
  Brain,
  Candy,
  CheckCircle2,
  ChevronDown,
  Clock,
  Cpu,
  Filter,
  Globe,
  Loader2,
  Palette,
  Pause,
  Play,
  Power,
  RefreshCw,
  Search,
  Server,
  Settings2,
  ShieldAlert,
  ShieldCheck,
  Shuffle,
  Sparkles,
  X,
} from 'lucide-react'
import { useEffect, useMemo, useRef, useState } from 'react'
import { ScorePill, StatusBadge } from '@/components/ui/status-badge'
import { UptimeBar } from '@/components/ui/uptime-bar'
import { cn } from '@/lib/utils'
import type {
  ActiveManualProbeJob,
  ProbeRunRecord,
  SVGPromptSelectionMode,
  SVGPromptsOverviewDTO,
  Sub2Group,
  Sub2SourceConfig,
  UpstreamChannel,
} from '@/types/monitor'
import { formatScheduleSummary } from './ProbeConfigModal'
import {
  type ChannelCategory,
  classifyChannel,
  getChannelRuleBlockReason,
  getSub2ChannelLabel,
  isSub2GroupActive,
  resolveChannelSkipReason,
} from './admin-helpers'

type GroupFilterTab = 'all' | 'sub2_active' | 'sub2_inactive' | 'probing'
type ChannelFilterTab = 'all' | 'active' | 'standby' | 'filtered'

interface GroupsManagementPanelProps {
  groups: Sub2Group[]
  sources: Sub2SourceConfig[]
  probeRuns: ProbeRunRecord[]
  svgPrompts: SVGPromptsOverviewDTO
  probingJobs: Record<number, ActiveManualProbeJob>
  isLiveBackend: boolean
  syncing: boolean
  onSyncFromSub2: (sourceId?: number) => void
  onSelectRun: (run: ProbeRunRecord) => void
  onEditGroup: (group: Sub2Group) => void
  onToggleGroupEnabled?: (policyId: number) => void
  onToggleChannelProbe: (groupId: number, channelId: number) => void
  onToggleChannelExcludePublic: (groupId: number, channelId: number) => void
  onTriggerChannelProbe: (
    groupId: number,
    channelId: number,
    suite?: 'candy' | 'panda',
    svgPromptId?: number
  ) => void
}

const SELECTED_GROUP_STORAGE_KEY = 'sub2_hub_admin_selected_group_id'

const SVG_MODE_LABELS: Record<SVGPromptSelectionMode, string> = {
  random_all: '完全随机',
  sequential: '顺序轮换',
  random_subset: '指定范围随机',
  fixed: '固定单条',
}

const CATEGORY_ORDER: Record<ChannelCategory, number> = {
  active: 0,
  standby: 1,
  filtered: 2,
}

export function GroupsManagementPanel({
  groups,
  sources,
  probeRuns,
  svgPrompts,
  probingJobs,
  isLiveBackend,
  syncing,
  onSyncFromSub2,
  onSelectRun,
  onEditGroup,
  onToggleGroupEnabled,
  onToggleChannelProbe,
  onToggleChannelExcludePublic,
  onTriggerChannelProbe,
}: GroupsManagementPanelProps) {
  const [groupFilter, setGroupFilter] = useState<GroupFilterTab>('all')
  const [groupSearch, setGroupSearch] = useState('')
  const [selectedGroupId, setSelectedGroupId] = useState<number>(() => {
    try {
      const saved = sessionStorage.getItem(SELECTED_GROUP_STORAGE_KEY)
      const parsed = saved ? Number(saved) : 0
      return Number.isFinite(parsed) && parsed > 0 ? parsed : 0
    } catch {
      return 0
    }
  })
  const [channelFilter, setChannelFilter] = useState<ChannelFilterTab>('all')
  const [channelSearch, setChannelSearch] = useState('')
  const [svgMenuChannelId, setSvgMenuChannelId] = useState<number | null>(null)
  const [svgMenuSearch, setSvgMenuSearch] = useState('')
  const svgMenuRef = useRef<HTMLDivElement | null>(null)

  const enabledSvgPrompts = useMemo(
    () => svgPrompts.items.filter((item) => item.enabled),
    [svgPrompts.items]
  )

  const filteredMenuPrompts = useMemo(() => {
    const q = svgMenuSearch.trim().toLowerCase()
    if (!q) return enabledSvgPrompts
    return enabledSvgPrompts.filter(
      (item) =>
        item.title.toLowerCase().includes(q) ||
        item.content.toLowerCase().includes(q)
    )
  }, [enabledSvgPrompts, svgMenuSearch])

  useEffect(() => {
    if (svgMenuChannelId === null) return
    const onPointerDown = (e: MouseEvent) => {
      if (
        svgMenuRef.current &&
        !svgMenuRef.current.contains(e.target as Node)
      ) {
        setSvgMenuChannelId(null)
        setSvgMenuSearch('')
      }
    }
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        setSvgMenuChannelId(null)
        setSvgMenuSearch('')
      }
    }
    document.addEventListener('mousedown', onPointerDown)
    window.addEventListener('keydown', onKeyDown)
    return () => {
      document.removeEventListener('mousedown', onPointerDown)
      window.removeEventListener('keydown', onKeyDown)
    }
  }, [svgMenuChannelId])

  const handleSelectGroup = (groupId: number) => {
    setSelectedGroupId(groupId)
    setChannelFilter('all')
    setChannelSearch('')
    setSvgMenuChannelId(null)
    setSvgMenuSearch('')
    try {
      sessionStorage.setItem(SELECTED_GROUP_STORAGE_KEY, String(groupId))
    } catch {
      // ignore storage errors in restricted contexts
    }
  }

  const enabledSourceNames = useMemo(
    () =>
      new Set(sources.filter((s) => s.enabled !== false).map((s) => s.name)),
    [sources]
  )

  const enrichedGroups = useMemo(() => {
    return groups.map((group) => {
      const sub2Active = isSub2GroupActive(group)
      const channels = group.channels.map((channel) => {
        const skipReason = resolveChannelSkipReason(
          group,
          channel,
          isLiveBackend
        )
        const category = classifyChannel(group, channel, skipReason)
        const ruleBlock = getChannelRuleBlockReason(group, channel)
        return { channel, skipReason, category, ruleBlock }
      })

      const activeCount = channels.filter((c) => c.category === 'active').length
      const standbyCount = channels.filter(
        (c) => c.category === 'standby'
      ).length
      const filteredCount = channels.filter(
        (c) => c.category === 'filtered'
      ).length
      const degradedCount = channels.filter(
        (c) =>
          c.category === 'active' &&
          (c.channel.lastStatus === 'suspected_degraded' ||
            c.channel.lastStatus === 'offline')
      ).length

      return {
        group,
        sub2Active,
        channels,
        activeCount,
        standbyCount,
        filteredCount,
        degradedCount,
      }
    })
  }, [groups, isLiveBackend])

  // Global KPI stats
  const kpi = useMemo(() => {
    let sub2ActiveGroups = 0
    let sub2InactiveGroups = 0
    let totalChannels = 0
    let activeMonitored = 0
    let autoScheduled = 0
    let standbyTotal = 0
    let filteredTotal = 0
    const degradedList: { group: Sub2Group; channel: UpstreamChannel }[] = []

    for (const item of enrichedGroups) {
      if (item.sub2Active) sub2ActiveGroups++
      else sub2InactiveGroups++

      const groupAutoOn =
        item.group.enabled !== false &&
        (!isLiveBackend ||
          sources.length === 0 ||
          enabledSourceNames.has(item.group.sourceName))

      for (const ch of item.channels) {
        totalChannels++
        if (ch.category === 'active') {
          activeMonitored++
          if (groupAutoOn) autoScheduled++
          if (
            ch.channel.lastStatus === 'suspected_degraded' ||
            ch.channel.lastStatus === 'offline'
          ) {
            degradedList.push({ group: item.group, channel: ch.channel })
          }
        } else if (ch.category === 'standby') {
          standbyTotal++
        } else {
          filteredTotal++
        }
      }
    }

    return {
      sub2ActiveGroups,
      sub2InactiveGroups,
      probingGroups: enrichedGroups.filter((g) => g.activeCount > 0).length,
      totalChannels,
      activeMonitored,
      autoScheduled,
      standbyTotal,
      filteredTotal,
      degradedList,
    }
  }, [enrichedGroups, enabledSourceNames, isLiveBackend, sources.length])

  // Filter & smart-sort groups in left rail
  const filteredGroups = useMemo(() => {
    const q = groupSearch.trim().toLowerCase()
    return enrichedGroups
      .filter((item) => {
        if (groupFilter === 'sub2_active' && !item.sub2Active) return false
        if (groupFilter === 'sub2_inactive' && item.sub2Active) return false
        if (groupFilter === 'probing' && item.activeCount === 0) return false
        if (!q) return true
        return (
          item.group.displayAlias.toLowerCase().includes(q) ||
          item.group.groupName.toLowerCase().includes(q) ||
          String(item.group.sub2GroupId).includes(q) ||
          item.group.probeConfig.targetModel.toLowerCase().includes(q)
        )
      })
      .sort((a, b) => {
        // 1. Groups with active probed channels first
        if ((a.activeCount > 0) !== (b.activeCount > 0)) {
          return a.activeCount > 0 ? -1 : 1
        }
        // 2. sub2 active groups before inactive groups
        if (a.sub2Active !== b.sub2Active) {
          return a.sub2Active ? -1 : 1
        }
        // 3. Stable order by sub2GroupId
        return a.group.sub2GroupId - b.group.sub2GroupId
      })
  }, [enrichedGroups, groupFilter, groupSearch])

  // Keep selectedGroupId synced with available filtered groups
  useEffect(() => {
    if (filteredGroups.length === 0) return
    const exists = filteredGroups.some((g) => g.group.id === selectedGroupId)
    if (!exists) {
      setSelectedGroupId(filteredGroups[0].group.id)
    }
  }, [filteredGroups, selectedGroupId])

  const activeItem = useMemo(
    () =>
      filteredGroups.find((g) => g.group.id === selectedGroupId) ??
      filteredGroups[0] ??
      null,
    [filteredGroups, selectedGroupId]
  )

  const visibleChannels = useMemo(() => {
    if (!activeItem) return []
    const q = channelSearch.trim().toLowerCase()
    return activeItem.channels
      .filter((c) => {
        if (channelFilter !== 'all' && c.category !== channelFilter) {
          return false
        }
        if (!q) return true
        return (
          c.channel.name.toLowerCase().includes(q) ||
          c.channel.baseUrl.toLowerCase().includes(q) ||
          String(c.channel.sub2AccountId).includes(q) ||
          c.channel.accountType.toLowerCase().includes(q)
        )
      })
      .sort((a, b) => {
        const diff = CATEGORY_ORDER[a.category] - CATEGORY_ORDER[b.category]
        if (diff !== 0) return diff
        return a.channel.sub2AccountId - b.channel.sub2AccountId
      })
  }, [activeItem, channelFilter, channelSearch])

  return (
    <div className='space-y-4'>
      {/* 降智告警横幅 */}
      {kpi.degradedList.length > 0 && (
        <div className='space-y-2'>
          {kpi.degradedList.map(({ group, channel }) => (
            <div
              key={channel.id}
              className={cn(
                'flex flex-col gap-3 rounded-xl border px-4 py-3 sm:flex-row sm:items-center sm:justify-between',
                channel.excludedFromPublic
                  ? 'border-violet-500/30 bg-violet-500/[0.06]'
                  : 'border-rose-500/35 bg-rose-500/[0.08]'
              )}
            >
              <div className='flex items-start gap-2.5'>
                <AlertTriangle
                  className={cn(
                    'mt-0.5 h-4 w-4 shrink-0',
                    channel.excludedFromPublic
                      ? 'text-violet-500'
                      : 'text-rose-500'
                  )}
                />
                <div className='space-y-0.5 text-xs'>
                  <div className='flex flex-wrap items-center gap-2 font-semibold'>
                    <span>
                      {group.displayAlias} · {channel.name}
                    </span>
                    <StatusBadge
                      status={
                        channel.excludedFromPublic
                          ? 'isolated'
                          : channel.lastStatus
                      }
                    />
                    <span className='font-mono text-[11px] font-normal text-rose-600 dark:text-rose-400'>
                      {channel.redFlags.join(' / ') || '质量异常'}
                    </span>
                  </div>
                  <p className='text-muted-copy'>
                    直连 <code className='font-mono'>{channel.baseUrl}</code> 探测{' '}
                    <code className='font-mono'>
                      {group.probeConfig.targetModel}
                    </code>
                    {channel.excludedFromPublic
                      ? '（已从对外汇总排除）'
                      : '（组内其他健康上游充足时对外线路仍保持满血）'}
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
                    if (latest) onSelectRun(latest)
                  }}
                  className='bg-card-surface hover:bg-muted-surface rounded-lg border px-2.5 py-1.5 text-xs font-medium'
                >
                  查看快照
                </button>
                <button
                  type='button'
                  onClick={() =>
                    onToggleChannelExcludePublic(group.id, channel.id)
                  }
                  className={cn(
                    'rounded-lg px-2.5 py-1.5 text-xs font-medium text-white transition-colors',
                    channel.excludedFromPublic
                      ? 'bg-violet-600 hover:bg-violet-500'
                      : 'bg-rose-600 hover:bg-rose-500'
                  )}
                >
                  {channel.excludedFromPublic ? '恢复汇总' : '排除汇总'}
                </button>
              </div>
            </div>
          ))}
        </div>
      )}

      {/* 顶部紧凑 KPI 条 + 快捷同步 */}
      <div className='grid grid-cols-2 gap-3 xl:grid-cols-4'>
        <div className='bg-card-surface rounded-xl border px-4 py-3 shadow-2xs'>
          <div className='flex items-center justify-between'>
            <span className='text-muted-copy text-xs font-medium'>
              sub2api 分组
            </span>
            <Server className='text-muted-copy h-3.5 w-3.5' />
          </div>
          <div className='mt-1.5 flex items-baseline gap-2'>
            <span className='text-2xl font-bold tracking-tight tabular-nums'>
              {groups.length}
            </span>
            <span className='inline-flex items-center gap-1 text-[11px] text-emerald-600 dark:text-emerald-400'>
              <span className='h-1.5 w-1.5 rounded-full bg-emerald-500' />
              开启 {kpi.sub2ActiveGroups}
            </span>
            {kpi.sub2InactiveGroups > 0 && (
              <span className='text-muted-copy inline-flex items-center gap-1 text-[11px]'>
                <span className='h-1.5 w-1.5 rounded-full bg-slate-400' />
                关闭 {kpi.sub2InactiveGroups}
              </span>
            )}
          </div>
        </div>

        <div className='bg-card-surface rounded-xl border px-4 py-3 shadow-2xs'>
          <div className='flex items-center justify-between'>
            <span className='text-muted-copy text-xs font-medium'>
              自动定时探测渠道
            </span>
            <Sparkles className='h-3.5 w-3.5 text-emerald-500' />
          </div>
          <div className='mt-1.5 flex items-baseline gap-1.5'>
            <span className='text-2xl font-bold tracking-tight tabular-nums text-emerald-600 dark:text-emerald-400'>
              {kpi.autoScheduled}
            </span>
            <span className='text-muted-copy text-xs tabular-nums'>
              / {kpi.totalChannels}
            </span>
            {kpi.activeMonitored > kpi.autoScheduled && (
              <span className='text-amber-600 dark:text-amber-400 text-[11px]'>
                +{kpi.activeMonitored - kpi.autoScheduled} 手动
              </span>
            )}
          </div>
        </div>

        <div className='bg-card-surface rounded-xl border px-4 py-3 shadow-2xs'>
          <div className='flex items-center justify-between'>
            <span className='text-muted-copy text-xs font-medium'>
              待开启 / 规则跳过
            </span>
            <Filter className='text-muted-copy h-3.5 w-3.5' />
          </div>
          <div className='mt-1.5 flex items-baseline gap-2'>
            <span className='text-2xl font-bold tracking-tight tabular-nums text-slate-600 dark:text-slate-300'>
              {kpi.standbyTotal}
            </span>
            <span className='text-muted-copy text-[11px]'>
              可开启 · {kpi.filteredTotal} 已过滤（0 消耗）
            </span>
          </div>
        </div>

        <div className='bg-card-surface rounded-xl border px-4 py-3 shadow-2xs'>
          <div className='flex items-center justify-between'>
            <span className='text-muted-copy text-xs font-medium'>
              疑似降智告警
            </span>
            <AlertTriangle
              className={cn(
                'h-3.5 w-3.5',
                kpi.degradedList.length > 0
                  ? 'text-rose-500'
                  : 'text-muted-copy'
              )}
            />
          </div>
          <div className='mt-1.5 flex items-center justify-between'>
            <div className='flex items-baseline gap-2'>
              <span
                className={cn(
                  'text-2xl font-bold tracking-tight tabular-nums',
                  kpi.degradedList.length > 0
                    ? 'text-rose-500'
                    : 'text-emerald-600 dark:text-emerald-400'
                )}
              >
                {kpi.degradedList.length}
              </span>
              <span className='text-muted-copy text-[11px]'>
                {kpi.degradedList.length > 0 ? '需关注上游' : '全部正常'}
              </span>
            </div>
            {(() => {
              const targetSource =
                (activeItem
                  ? sources.find((s) => s.name === activeItem.group.sourceName)
                  : undefined) ?? sources[0]
              return (
                <button
                  type='button'
                  disabled={syncing || (isLiveBackend && !targetSource)}
                  onClick={() => onSyncFromSub2(targetSource?.id)}
                  title={
                    targetSource
                      ? `从数据源「${targetSource.name}」只读同步最新分组与上游渠道`
                      : '请先在「Sub2 只读源」中配置数据源'
                  }
                  className='bg-card-surface inline-flex items-center gap-1 rounded-lg border px-2.5 py-1 text-[11px] font-medium shadow-2xs hover:border-emerald-400/70 hover:bg-emerald-50 hover:text-emerald-700 hover:shadow-xs disabled:opacity-50 dark:hover:border-emerald-500/50 dark:hover:bg-emerald-500/15 dark:hover:text-emerald-300'
                >
                  <RefreshCw
                    className={cn('h-3 w-3', syncing && 'animate-spin')}
                  />
                  {syncing
                    ? '同步中'
                    : targetSource && sources.length > 1
                      ? `同步 ${targetSource.name}`
                      : '同步 Sub2'}
                </button>
              )
            })()}
          </div>
        </div>
      </div>

      {/* 主从分栏工作台：左分组列表 · 右选中分组详情与上游渠道 */}
      <div className='grid grid-cols-1 items-start gap-4 lg:grid-cols-[296px_minmax(0,1fr)]'>
        {/* 左侧：分组目录 */}
        <section className='bg-card-surface flex flex-col overflow-hidden rounded-2xl border shadow-2xs lg:sticky lg:top-16'>
          <div className='space-y-2.5 border-b p-3'>
            <div className='relative'>
              <Search className='text-muted-copy pointer-events-none absolute top-1/2 left-2.5 h-3.5 w-3.5 -translate-y-1/2' />
              <input
                type='text'
                value={groupSearch}
                onChange={(e) => setGroupSearch(e.target.value)}
                placeholder='搜索分组名称 / #ID / 模型...'
                className='bg-surface w-full rounded-lg border py-1.5 pr-7 pl-8 text-xs outline-none focus:border-emerald-500'
              />
              {groupSearch && (
                <button
                  type='button'
                  onClick={() => setGroupSearch('')}
                  className='text-muted-copy hover:text-foreground absolute top-1/2 right-2 -translate-y-1/2'
                  aria-label='清空搜索'
                >
                  <X className='h-3.5 w-3.5' />
                </button>
              )}
            </div>

            <div className='grid grid-cols-4 gap-1 rounded-xl border bg-slate-100/80 p-1 text-[11px] dark:bg-slate-900/70'>
              {(
                [
                  { id: 'all', label: '全部', count: groups.length },
                  {
                    id: 'sub2_active',
                    label: '开启',
                    count: kpi.sub2ActiveGroups,
                  },
                  {
                    id: 'sub2_inactive',
                    label: '关闭',
                    count: kpi.sub2InactiveGroups,
                  },
                  { id: 'probing', label: '探测中', count: kpi.probingGroups },
                ] as { id: GroupFilterTab; label: string; count: number }[]
              ).map((tab) => (
                <button
                  key={tab.id}
                  type='button'
                  onClick={() => setGroupFilter(tab.id)}
                  className={cn(
                    'flex flex-col items-center justify-center rounded-lg py-1.5 leading-tight font-medium',
                    groupFilter === tab.id
                      ? 'bg-card-surface text-foreground shadow-xs ring-1 ring-slate-900/5 dark:ring-white/10'
                      : 'text-muted-copy hover:bg-white/75 hover:text-foreground hover:shadow-2xs dark:hover:bg-slate-800/80'
                  )}
                >
                  <span>{tab.label}</span>
                  <span className='mt-0.5 text-[10px] opacity-75 tabular-nums'>
                    {tab.count}
                  </span>
                </button>
              ))}
            </div>
          </div>

          <div className='max-h-[40vh] divide-y overflow-y-auto lg:max-h-[calc(100vh-270px)]'>
            {filteredGroups.length === 0 ? (
              <div className='text-muted-copy px-4 py-10 text-center text-xs'>
                没有匹配的 sub2 分组
              </div>
            ) : (
              filteredGroups.map((item) => {
                const selected = activeItem?.group.id === item.group.id
                const autoPaused = item.group.enabled === false
                return (
                  <button
                    key={item.group.id}
                    type='button'
                    onClick={() => handleSelectGroup(item.group.id)}
                    className={cn(
                      'group relative flex w-full flex-col gap-1.5 px-3.5 py-2.5 text-left',
                      selected
                        ? 'bg-emerald-500/[0.09] dark:bg-emerald-500/[0.14]'
                        : 'hover:bg-slate-100/80 dark:hover:bg-slate-800/50',
                      !item.sub2Active && !selected && 'opacity-70 hover:opacity-95'
                    )}
                  >
                    <span
                      className={cn(
                        'absolute inset-y-2 left-0 w-1 rounded-r-full transition-colors',
                        selected
                          ? 'bg-emerald-500'
                          : 'bg-transparent group-hover:bg-slate-300 dark:group-hover:bg-slate-600'
                      )}
                    />

                    <div className='flex items-center justify-between gap-2'>
                      <div className='flex min-w-0 items-center gap-2'>
                        <span
                          title={
                            item.sub2Active
                              ? 'sub2api 中已开启'
                              : 'sub2api 中已关闭'
                          }
                          className={cn(
                            'h-2 w-2 shrink-0 rounded-full',
                            item.sub2Active
                              ? 'bg-emerald-500 shadow-[0_0_0_3px_rgba(16,185,129,0.15)]'
                              : 'bg-slate-400/70 dark:bg-slate-600'
                          )}
                        />
                        <span className='truncate text-xs font-semibold'>
                          {item.group.displayAlias}
                        </span>
                      </div>

                      <span
                        className={cn(
                          'shrink-0 rounded-md px-1.5 py-0.5 font-mono text-[10px] font-medium tabular-nums',
                          item.activeCount > 0
                            ? 'bg-emerald-500/12 text-emerald-700 dark:text-emerald-300'
                            : 'bg-muted-surface text-muted-copy'
                        )}
                      >
                        {item.activeCount}/{item.channels.length}
                      </span>
                    </div>

                    <div className='flex flex-wrap items-center gap-1.5 pl-4 text-[10px]'>
                      <span className='text-muted-copy font-mono'>
                        #{item.group.sub2GroupId}
                      </span>
                      <span className='text-muted-copy truncate font-mono'>
                        · {item.group.probeConfig.targetModel}
                      </span>
                      {!item.sub2Active && (
                        <span className='rounded bg-slate-500/15 px-1.5 py-0.2 font-medium text-slate-600 dark:text-slate-300'>
                          sub2 已关闭
                        </span>
                      )}
                      {item.sub2Active && autoPaused && (
                        <span className='rounded bg-amber-500/12 px-1.5 py-0.2 font-medium text-amber-700 dark:text-amber-300'>
                          暂停定时
                        </span>
                      )}
                      {item.degradedCount > 0 && (
                        <span className='rounded bg-rose-500/15 px-1.5 py-0.2 font-medium text-rose-600 dark:text-rose-400'>
                          降智 {item.degradedCount}
                        </span>
                      )}
                    </div>
                  </button>
                )
              })
            )}
          </div>
        </section>

        {/* 右侧：选中分组策略 + 组内上游渠道工作区 */}
        <section className='min-w-0 space-y-3'>
          {!activeItem ? (
            <div className='bg-card-surface text-muted-copy rounded-2xl border p-12 text-center text-xs'>
              请从左侧选择一个 sub2 分组查看上游渠道，或点击上方「同步 Sub2」拉取最新配置。
            </div>
          ) : (
            <>
              {/* 分组头部策略卡 */}
              <div className='bg-card-surface rounded-2xl border p-4 shadow-2xs'>
                <div className='flex flex-col gap-3 sm:flex-row sm:items-start sm:justify-between'>
                  <div className='min-w-0 space-y-1.5'>
                    <div className='flex flex-wrap items-center gap-2'>
                      <h2 className='text-base font-semibold tracking-tight'>
                        {activeItem.group.displayAlias}
                      </h2>
                      <span className='bg-muted-surface text-muted-copy rounded-md px-1.5 py-0.5 font-mono text-[11px]'>
                        sub2 #{activeItem.group.sub2GroupId}
                        {activeItem.group.groupName !==
                          activeItem.group.displayAlias &&
                          ` · ${activeItem.group.groupName}`}
                      </span>

                      {/* 明确标识：sub2 侧开启/关闭状态 */}
                      <span
                        className={cn(
                          'inline-flex items-center gap-1.5 rounded-full border px-2 py-0.5 text-[11px] font-medium',
                          activeItem.sub2Active
                            ? 'border-emerald-500/30 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300'
                            : 'border-slate-400/30 bg-slate-500/10 text-slate-600 dark:text-slate-300'
                        )}
                      >
                        <span
                          className={cn(
                            'h-1.5 w-1.5 rounded-full',
                            activeItem.sub2Active
                              ? 'bg-emerald-500'
                              : 'bg-slate-400'
                          )}
                        />
                        {activeItem.sub2Active
                          ? 'sub2 已开启'
                          : `sub2 已关闭 (${activeItem.group.sub2Status ?? 'inactive'})`}
                      </span>

                      {/* 明确标识：sub2-hub 定时探测状态 */}
                      <span
                        className={cn(
                          'inline-flex items-center gap-1 rounded-full border px-2 py-0.5 text-[11px] font-medium',
                          activeItem.group.enabled === false
                            ? 'border-amber-500/30 bg-amber-500/10 text-amber-700 dark:text-amber-300'
                            : 'border-sky-500/25 bg-sky-500/10 text-sky-700 dark:text-sky-300'
                        )}
                      >
                        <Power className='h-3 w-3' />
                        {activeItem.group.enabled === false
                          ? '定时探测已暂停'
                          : '定时探测已开启'}
                      </span>
                    </div>

                    {!activeItem.sub2Active && (
                      <p className='text-muted-copy text-[11px]'>
                        该分组当前在 sub2api 中处于关闭状态；你可以照常管理探测策略或随时在左侧切换到「开启」视图隐藏已关闭分组。
                      </p>
                    )}
                  </div>

                  <div className='flex shrink-0 items-center gap-2'>
                    {onToggleGroupEnabled && (
                      <button
                        type='button'
                        onClick={() =>
                          onToggleGroupEnabled(activeItem.group.id)
                        }
                        className={cn(
                          'inline-flex items-center gap-1.5 rounded-lg border px-2.5 py-1.5 text-xs font-medium shadow-2xs hover:shadow-xs',
                          activeItem.group.enabled === false
                            ? 'border-emerald-500/40 bg-emerald-500/10 text-emerald-700 hover:border-emerald-500/70 hover:bg-emerald-500/20 dark:text-emerald-300'
                            : 'bg-card-surface text-amber-700 hover:border-amber-400/70 hover:bg-amber-50 dark:text-amber-300 dark:hover:border-amber-500/50 dark:hover:bg-amber-500/15'
                        )}
                      >
                        {activeItem.group.enabled === false ? (
                          <>
                            <Play className='h-3.5 w-3.5' />
                            恢复定时
                          </>
                        ) : (
                          <>
                            <Pause className='h-3.5 w-3.5' />
                            暂停定时
                          </>
                        )}
                      </button>
                    )}
                    <button
                      type='button'
                      onClick={() => onEditGroup(activeItem.group)}
                      className='bg-card-surface inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-medium shadow-2xs hover:border-sky-400/70 hover:bg-sky-50 hover:text-sky-700 hover:shadow-xs dark:hover:border-sky-500/50 dark:hover:bg-sky-500/15 dark:hover:text-sky-300'
                    >
                      <Settings2 className='h-3.5 w-3.5 text-sky-500' />
                      探测策略
                    </button>
                  </div>
                </div>

                {/* 策略概要网格 */}
                <div className='mt-3.5 grid grid-cols-2 gap-2 rounded-xl border bg-slate-50/70 p-2.5 text-xs sm:grid-cols-4 dark:bg-slate-900/40'>
                  <div className='space-y-0.5 px-1'>
                    <div className='text-muted-copy flex items-center gap-1 text-[10px]'>
                      <Cpu className='h-3 w-3' />
                      探测模型
                    </div>
                    <div className='truncate font-mono text-xs font-semibold text-emerald-700 dark:text-emerald-400'>
                      {activeItem.group.probeConfig.targetModel}
                    </div>
                  </div>
                  <div className='space-y-0.5 px-1'>
                    <div className='text-muted-copy flex items-center gap-1 text-[10px]'>
                      <Clock className='h-3 w-3' />
                      糖果定时
                    </div>
                    <div className='truncate text-xs font-medium'>
                      {formatScheduleSummary(
                        activeItem.group.probeConfig,
                        activeItem.group.enabled ?? true
                      )}
                    </div>
                  </div>
                  <div className='space-y-0.5 px-1'>
                    <div className='text-muted-copy flex items-center gap-1 text-[10px]'>
                      <Palette className='h-3 w-3' />
                      SVG 创作
                    </div>
                    <div className='truncate text-xs font-medium'>
                      {activeItem.group.probeConfig.enablePandaProbe
                        ? `${activeItem.group.probeConfig.pandaIntervalMinutes >= 60 && activeItem.group.probeConfig.pandaIntervalMinutes % 60 === 0 ? `每 ${activeItem.group.probeConfig.pandaIntervalMinutes / 60} 小时` : `每 ${activeItem.group.probeConfig.pandaIntervalMinutes} 分钟`} · ${(activeItem.group.probeConfig.pandaSampleMode ?? 'rotate') === 'all' ? '全组' : '轮询'}`
                        : '已关闭'}
                    </div>
                  </div>
                  <div className='space-y-0.5 px-1'>
                    <div className='text-muted-copy flex items-center gap-1 text-[10px]'>
                      <Brain className='h-3 w-3' />
                      协议与推理
                    </div>
                    <div className='truncate font-mono text-xs font-medium'>
                      {activeItem.group.probeConfig.apiMode} ·{' '}
                      {activeItem.group.probeConfig.reasoningEffort}
                    </div>
                  </div>
                </div>
              </div>

              {/* 组内上游渠道列表卡片 */}
              <div className='bg-card-surface rounded-2xl border shadow-2xs'>
                {/* 筛选与搜索工具栏 */}
                <div className='flex flex-col gap-2.5 border-b px-4 py-3 sm:flex-row sm:items-center sm:justify-between'>
                  <div className='flex flex-wrap items-center gap-1 rounded-xl border bg-slate-100/80 p-1 text-xs dark:bg-slate-900/70'>
                    {(
                      [
                        {
                          id: 'all',
                          label: '全部',
                          count: activeItem.channels.length,
                        },
                        {
                          id: 'active',
                          label: '探测中',
                          count: activeItem.activeCount,
                        },
                        {
                          id: 'standby',
                          label: '可开启',
                          count: activeItem.standbyCount,
                        },
                        {
                          id: 'filtered',
                          label: '停用/过滤',
                          count: activeItem.filteredCount,
                        },
                      ] as {
                        id: ChannelFilterTab
                        label: string
                        count: number
                      }[]
                    ).map((tab) => (
                      <button
                        key={tab.id}
                        type='button'
                        onClick={() => setChannelFilter(tab.id)}
                        className={cn(
                          'inline-flex items-center gap-1 rounded-lg px-2.5 py-1 text-[11px] font-medium',
                          channelFilter === tab.id
                            ? 'bg-card-surface text-foreground shadow-xs ring-1 ring-slate-900/5 dark:ring-white/10'
                            : 'text-muted-copy hover:bg-white/75 hover:text-foreground hover:shadow-2xs dark:hover:bg-slate-800/80'
                        )}
                      >
                        {tab.label}
                        <span className='font-mono text-[10px] opacity-75 tabular-nums'>
                          {tab.count}
                        </span>
                      </button>
                    ))}
                  </div>

                  <div className='relative sm:w-56'>
                    <Search className='text-muted-copy pointer-events-none absolute top-1/2 left-2.5 h-3.5 w-3.5 -translate-y-1/2' />
                    <input
                      type='text'
                      value={channelSearch}
                      onChange={(e) => setChannelSearch(e.target.value)}
                      placeholder='筛选渠道名 / 域名 / #ID...'
                      className='bg-surface w-full rounded-lg border py-1.5 pr-7 pl-8 text-xs outline-none focus:border-emerald-500'
                    />
                    {channelSearch && (
                      <button
                        type='button'
                        onClick={() => setChannelSearch('')}
                        className='text-muted-copy hover:text-foreground absolute top-1/2 right-2 -translate-y-1/2'
                      >
                        <X className='h-3.5 w-3.5' />
                      </button>
                    )}
                  </div>
                </div>

                {/* 渠道行 */}
                {visibleChannels.length === 0 ? (
                  <div className='text-muted-copy px-4 py-12 text-center text-xs'>
                    {activeItem.channels.length === 0
                      ? '该分组在 sub2api 中暂无活跃上游渠道。'
                      : '当前筛选条件下暂无上游渠道。'}
                  </div>
                ) : (
                  <div className='divide-y'>
                    {visibleChannels.map(
                      ({ channel, skipReason, category, ruleBlock }) => {
                        const isActive = category === 'active'
                        const isFiltered = category === 'filtered'
                        const activeJob = probingJobs[channel.id]
                        const isProbingAny = Boolean(activeJob)
                        const isProbingCandy = activeJob?.suite === 'candy'
                        const isProbingPanda = activeJob?.suite === 'panda'
                        const elapsedLabel =
                          activeJob?.elapsedSec && activeJob.elapsedSec > 0
                            ? `${activeJob.elapsedSec}s`
                            : '探测中'
                        const sub2Badge = getSub2ChannelLabel(channel)

                        return (
                          <div
                            key={channel.id}
                            className={cn(
                              'px-4 py-3 transition-colors',
                              isFiltered
                                ? 'bg-slate-50/40 opacity-70 dark:bg-slate-900/20'
                                : 'hover:bg-muted-surface/35',
                              isActive &&
                                channel.lastStatus === 'suspected_degraded' &&
                                !channel.excludedFromPublic &&
                                'bg-rose-500/[0.03]'
                            )}
                          >
                            <div className='flex flex-col gap-2.5 xl:flex-row xl:items-center xl:justify-between'>
                              {/* 左：开关 + 渠道核心信息 */}
                              <div className='flex min-w-0 items-start gap-3'>
                                <button
                                  type='button'
                                  role='switch'
                                  aria-checked={channel.probeEnabled}
                                  title={
                                    isFiltered
                                      ? `当前受规则限制（${ruleBlock}），可先预切开关`
                                      : channel.probeEnabled
                                        ? '点击关闭探测（0 消耗）'
                                        : '点击开启探测'
                                  }
                                  onClick={() =>
                                    onToggleChannelProbe(
                                      activeItem.group.id,
                                      channel.id
                                    )
                                  }
                                  className={cn(
                                    'relative mt-0.5 inline-flex h-5 w-9 shrink-0 cursor-pointer items-center rounded-full transition-colors',
                                    channel.probeEnabled
                                      ? isFiltered
                                        ? 'bg-emerald-600/45'
                                        : 'bg-emerald-600'
                                      : 'bg-slate-300 dark:bg-slate-700'
                                  )}
                                >
                                  <span
                                    className={cn(
                                      'inline-block h-3.5 w-3.5 transform rounded-full bg-white shadow-xs transition-transform',
                                      channel.probeEnabled
                                        ? 'translate-x-4.5'
                                        : 'translate-x-1'
                                    )}
                                  />
                                </button>

                                <div className='min-w-0 flex-1 space-y-1'>
                                  <div className='flex flex-wrap items-center gap-1.5'>
                                    <span className='truncate text-sm font-medium'>
                                      {channel.name}
                                    </span>
                                    <span className='bg-muted-surface text-muted-copy rounded px-1.5 py-0.5 font-mono text-[10px]'>
                                      #{channel.sub2AccountId}
                                    </span>
                                    <span
                                      className={cn(
                                        'rounded px-1.5 py-0.5 font-mono text-[10px] font-medium',
                                        channel.accountType === 'apikey' ||
                                          channel.accountType === 'api_key'
                                          ? 'bg-sky-500/10 text-sky-700 dark:text-sky-300'
                                          : 'bg-amber-500/10 text-amber-700 dark:text-amber-300'
                                      )}
                                    >
                                      {channel.accountType}
                                    </span>

                                    {/* 清晰区分 sub2 状态 */}
                                    <span
                                      className={cn(
                                        'inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-[10px] font-medium',
                                        sub2Badge.active
                                          ? 'bg-emerald-500/8 text-emerald-700 dark:text-emerald-400'
                                          : 'bg-amber-500/12 text-amber-700 dark:text-amber-300'
                                      )}
                                    >
                                      {sub2Badge.active && (
                                        <CheckCircle2 className='h-2.5 w-2.5' />
                                      )}
                                      {sub2Badge.label}
                                    </span>

                                    {isActive && (
                                      <StatusBadge status={channel.lastStatus} />
                                    )}
                                    {isActive && channel.excludedFromPublic && (
                                      <StatusBadge status='isolated' />
                                    )}
                                  </div>

                                  <div className='text-muted-copy flex flex-wrap items-center gap-x-3 gap-y-0.5 text-[11px]'>
                                    <span className='inline-flex items-center gap-1 font-mono'>
                                      <Globe className='h-3 w-3 shrink-0' />
                                      {channel.baseUrl}
                                    </span>
                                    <span className='whitespace-nowrap'>
                                      代理：{channel.proxyLabel}
                                    </span>
                                    {channel.modelMappingHint && (
                                      <span
                                        title={`模型映射：${channel.modelMappingHint}`}
                                        className='max-w-[260px] truncate rounded bg-slate-100 px-1.5 py-0.2 font-mono text-[10px] dark:bg-slate-800/80'
                                      >
                                        映射：{channel.modelMappingHint}
                                      </span>
                                    )}
                                  </div>
                                </div>
                              </div>

                              {/* 右：只读指标区 + 可交互操作按钮 */}
                              <div className='flex shrink-0 flex-wrap items-center gap-2 pl-12 xl:flex-nowrap xl:pl-0'>
                                {isActive ? (
                                  <>
                                    <div className='flex items-center gap-3 rounded-lg bg-slate-100/80 px-2.5 py-1.5 text-[11px] whitespace-nowrap select-none dark:bg-slate-800/60'>
                                      <span>
                                        <span className='text-muted-copy'>
                                          分{' '}
                                        </span>
                                        <ScorePill score={channel.lastScore} />
                                      </span>
                                      <span className='h-3 w-px bg-slate-300/70 dark:bg-slate-700' />
                                      <span>
                                        <span className='text-muted-copy'>
                                          思考{' '}
                                        </span>
                                        <span
                                          className={cn(
                                            'font-mono font-medium tabular-nums',
                                            channel.avgReasoningTokens === 0
                                              ? 'text-rose-500'
                                              : 'text-foreground'
                                          )}
                                        >
                                          {channel.avgReasoningTokens}
                                        </span>
                                      </span>
                                      <span className='h-3 w-px bg-slate-300/70 dark:bg-slate-700' />
                                      <span className='text-muted-copy font-mono tabular-nums'>
                                        {channel.avgTtftMs}ms
                                      </span>
                                    </div>

                                    <div className='flex items-center gap-1.5'>
                                      <button
                                        type='button'
                                        disabled={isProbingAny}
                                        title='立即发起一次糖果动态推理探测'
                                        onClick={() =>
                                          onTriggerChannelProbe(
                                            activeItem.group.id,
                                            channel.id,
                                            'candy'
                                          )
                                        }
                                        className={cn(
                                          'bg-card-surface inline-flex items-center gap-1 rounded-lg border px-2.5 py-1.5 text-[11px] font-medium whitespace-nowrap shadow-2xs',
                                          isProbingCandy
                                            ? 'border-amber-400/70 bg-amber-50 text-amber-700 dark:bg-amber-500/15 dark:text-amber-300'
                                            : 'hover:border-amber-400/80 hover:bg-amber-50 hover:text-amber-700 hover:shadow-xs dark:hover:border-amber-500/50 dark:hover:bg-amber-500/15 dark:hover:text-amber-300',
                                          'disabled:opacity-55'
                                        )}
                                      >
                                        {isProbingCandy ? (
                                          <Loader2 className='h-3 w-3 animate-spin text-amber-500' />
                                        ) : (
                                          <Candy className='h-3 w-3 text-amber-500' />
                                        )}
                                        {isProbingCandy ? elapsedLabel : '测糖果'}
                                      </button>

                                      <div
                                        ref={
                                          svgMenuChannelId === channel.id
                                            ? svgMenuRef
                                            : undefined
                                        }
                                        className='relative inline-flex items-stretch'
                                      >
                                        <button
                                          type='button'
                                          disabled={isProbingAny}
                                          title={`立即发起一次动态 SVG 创作探测（当前策略：${SVG_MODE_LABELS[svgPrompts.config.selectionMode] ?? '完全随机'}）`}
                                          onClick={() => {
                                            setSvgMenuChannelId(null)
                                            setSvgMenuSearch('')
                                            onTriggerChannelProbe(
                                              activeItem.group.id,
                                              channel.id,
                                              'panda'
                                            )
                                          }}
                                          className={cn(
                                            'bg-card-surface inline-flex items-center gap-1 rounded-l-lg border px-2.5 py-1.5 text-[11px] font-medium whitespace-nowrap shadow-2xs',
                                            isProbingPanda
                                              ? 'border-indigo-400/70 bg-indigo-50 text-indigo-700 dark:bg-indigo-500/15 dark:text-indigo-300'
                                              : 'hover:border-indigo-400/80 hover:bg-indigo-50 hover:text-indigo-700 hover:shadow-xs dark:hover:border-indigo-500/50 dark:hover:bg-indigo-500/15 dark:hover:text-indigo-300',
                                            'disabled:opacity-55'
                                          )}
                                        >
                                          {isProbingPanda ? (
                                            <Loader2 className='h-3 w-3 animate-spin text-indigo-500' />
                                          ) : (
                                            <Palette className='h-3 w-3 text-indigo-500' />
                                          )}
                                          {isProbingPanda ? elapsedLabel : '测 SVG'}
                                        </button>

                                        <button
                                          type='button'
                                          disabled={isProbingAny}
                                          aria-label='选择指定词库提示词进行 SVG 探测'
                                          aria-expanded={
                                            svgMenuChannelId === channel.id
                                          }
                                          title='指定词库提示词探测 SVG'
                                          onClick={() => {
                                            setSvgMenuChannelId((prev) =>
                                              prev === channel.id
                                                ? null
                                                : channel.id
                                            )
                                            setSvgMenuSearch('')
                                          }}
                                          className={cn(
                                            'bg-card-surface inline-flex items-center justify-center rounded-r-lg border border-l-0 px-1.5 py-1.5 text-slate-500 shadow-2xs transition-colors',
                                            svgMenuChannelId === channel.id
                                              ? 'border-indigo-400/80 bg-indigo-50 text-indigo-700 dark:border-indigo-500/60 dark:bg-indigo-500/15 dark:text-indigo-300'
                                              : 'hover:border-indigo-400/80 hover:bg-indigo-50 hover:text-indigo-700 dark:hover:border-indigo-500/50 dark:hover:bg-indigo-500/15 dark:hover:text-indigo-300',
                                            'disabled:opacity-55'
                                          )}
                                        >
                                          <ChevronDown className='h-3 w-3' />
                                        </button>

                                        {svgMenuChannelId === channel.id && (
                                          <div className='bg-card-surface absolute top-full right-0 z-40 mt-1.5 w-72 overflow-hidden rounded-xl border shadow-xl'>
                                            <div className='border-b p-1.5'>
                                              <button
                                                type='button'
                                                onClick={() => {
                                                  setSvgMenuChannelId(null)
                                                  setSvgMenuSearch('')
                                                  onTriggerChannelProbe(
                                                    activeItem.group.id,
                                                    channel.id,
                                                    'panda'
                                                  )
                                                }}
                                                className='hover:bg-muted-surface flex w-full items-center justify-between gap-2 rounded-lg px-2.5 py-2 text-left text-xs transition-colors'
                                              >
                                                <span className='inline-flex items-center gap-1.5 font-medium'>
                                                  <Shuffle className='h-3.5 w-3.5 text-indigo-500' />
                                                  按当前词库策略探测
                                                </span>
                                                <span className='text-muted-copy rounded bg-slate-100 px-1.5 py-0.5 text-[10px] dark:bg-slate-800'>
                                                  {SVG_MODE_LABELS[
                                                    svgPrompts.config
                                                      .selectionMode
                                                  ] ?? '完全随机'}
                                                </span>
                                              </button>
                                            </div>

                                            {enabledSvgPrompts.length > 5 && (
                                              <div className='border-b px-2 py-1.5'>
                                                <div className='relative'>
                                                  <Search className='text-muted-copy pointer-events-none absolute top-1/2 left-2 h-3 w-3 -translate-y-1/2' />
                                                  <input
                                                    type='text'
                                                    value={svgMenuSearch}
                                                    onChange={(e) =>
                                                      setSvgMenuSearch(
                                                        e.target.value
                                                      )
                                                    }
                                                    placeholder='筛选词库提示词...'
                                                    className='bg-muted-surface/60 w-full rounded-lg border py-1 pr-2 pl-6.5 text-[11px] outline-none focus:border-indigo-400'
                                                  />
                                                </div>
                                              </div>
                                            )}

                                            <div className='max-h-60 overflow-y-auto p-1.5'>
                                              <div className='text-muted-copy px-2 py-1 text-[10px] font-medium'>
                                                指定词库提示词（共{' '}
                                                {enabledSvgPrompts.length}{' '}
                                                条已启用）
                                              </div>
                                              {filteredMenuPrompts.length ===
                                              0 ? (
                                                <div className='text-muted-copy px-2 py-4 text-center text-[11px]'>
                                                  {enabledSvgPrompts.length ===
                                                  0
                                                    ? '词库暂无已启用提示词'
                                                    : '没有匹配的提示词'}
                                                </div>
                                              ) : (
                                                filteredMenuPrompts.map(
                                                  (prompt) => {
                                                    const title =
                                                      prompt.title.trim() ||
                                                      prompt.content.slice(
                                                        0,
                                                        20
                                                      )
                                                    return (
                                                      <button
                                                        key={prompt.id}
                                                        type='button'
                                                        onClick={() => {
                                                          setSvgMenuChannelId(
                                                            null
                                                          )
                                                          setSvgMenuSearch('')
                                                          onTriggerChannelProbe(
                                                            activeItem.group.id,
                                                            channel.id,
                                                            'panda',
                                                            prompt.id
                                                          )
                                                        }}
                                                        className='hover:bg-indigo-50/80 dark:hover:bg-indigo-500/15 flex w-full flex-col gap-0.5 rounded-lg px-2.5 py-2 text-left transition-colors'
                                                      >
                                                        <span className='truncate text-xs font-medium'>
                                                          {title}
                                                        </span>
                                                        <span className='text-muted-copy line-clamp-1 text-[10px]'>
                                                          {prompt.content}
                                                        </span>
                                                      </button>
                                                    )
                                                  }
                                                )
                                              )}
                                            </div>
                                          </div>
                                        )}
                                      </div>

                                      <button
                                        type='button'
                                        title='仅影响 sub2-hub 对外企业线路汇总分，绝不修改 sub2api 数据库'
                                        onClick={() =>
                                          onToggleChannelExcludePublic(
                                            activeItem.group.id,
                                            channel.id
                                          )
                                        }
                                        className={cn(
                                          'inline-flex items-center gap-1 rounded-lg border px-2.5 py-1.5 text-[11px] font-medium whitespace-nowrap shadow-2xs hover:shadow-xs',
                                          channel.excludedFromPublic
                                            ? 'border-violet-500/40 bg-violet-500/10 text-violet-700 hover:border-violet-500/70 hover:bg-violet-500/20 dark:text-violet-300'
                                            : 'bg-card-surface text-muted-copy hover:border-amber-400/80 hover:bg-amber-50 hover:text-amber-700 dark:hover:border-amber-500/50 dark:hover:bg-amber-500/15 dark:hover:text-amber-300'
                                        )}
                                      >
                                        {channel.excludedFromPublic ? (
                                          <>
                                            <ShieldCheck className='h-3 w-3' />
                                            恢复汇总
                                          </>
                                        ) : (
                                          <>
                                            <ShieldAlert className='h-3 w-3 text-amber-500' />
                                            排除汇总
                                          </>
                                        )}
                                      </button>
                                    </div>
                                  </>
                                ) : isFiltered ? (
                                  <span className='rounded-full border border-slate-300/60 bg-slate-500/8 px-2.5 py-0.5 text-[11px] whitespace-nowrap text-slate-500 dark:border-slate-700 dark:text-slate-400'>
                                    {ruleBlock ?? skipReason}
                                  </span>
                                ) : (
                                  <button
                                    type='button'
                                    title='点击立即开启此渠道探测'
                                    onClick={() =>
                                      onToggleChannelProbe(
                                        activeItem.group.id,
                                        channel.id
                                      )
                                    }
                                    className='bg-card-surface text-muted-copy inline-flex items-center gap-1 rounded-lg border border-dashed px-2.5 py-1 text-[11px] font-medium whitespace-nowrap hover:border-solid hover:border-emerald-500/60 hover:bg-emerald-50 hover:text-emerald-700 hover:shadow-2xs dark:hover:bg-emerald-500/15 dark:hover:text-emerald-300'
                                  >
                                    <Play className='h-3 w-3 text-emerald-500' />
                                    开启探测
                                  </button>
                                )}
                              </div>
                            </div>

                            {isActive && channel.timeline24h.length > 0 && (
                              <div className='mt-2.5 pl-12'>
                                <UptimeBar
                                  buckets={channel.timeline24h.slice(-32)}
                                  heightClass='h-3.5'
                                />
                              </div>
                            )}
                          </div>
                        )
                      }
                    )}
                  </div>
                )}
              </div>
            </>
          )}
        </section>
      </div>
    </div>
  )
}
