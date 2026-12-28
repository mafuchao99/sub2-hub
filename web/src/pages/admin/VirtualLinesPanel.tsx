import {
  ChevronDown,
  ChevronRight,
  Eye,
  EyeOff,
  Globe,
  Layers,
  Plus,
  ShieldAlert,
  ShieldCheck,
  SlidersHorizontal,
  X,
} from 'lucide-react'
import { useEffect, useState } from 'react'
import { ScorePill, StatusBadge } from '@/components/ui/status-badge'
import { cn } from '@/lib/utils'
import type {
  PublicVirtualLineSummary,
  Sub2Group,
  UpstreamChannel,
  VirtualLineConfig,
} from '@/types/monitor'
import {
  classifyChannel,
  getChannelRuleBlockReason,
  getSub2ChannelLabel,
  isSub2GroupActive,
  resolveChannelSkipReason,
} from './admin-helpers'

interface VirtualLinesPanelProps {
  groups: Sub2Group[]
  virtualLines: VirtualLineConfig[]
  publicSummaries: PublicVirtualLineSummary[]
  isLiveBackend: boolean
  savingConfig: boolean
  onCreateVirtualLine?: (payload: {
    slug: string
    name: string
    badge: string
    policyIds: number[]
    sub2GroupIds?: number[]
    visibleToPublic: boolean
  }) => Promise<void>
  onToggleVirtualLinePublic: (lineId: number) => void
  onToggleChannelExcludePublic: (groupId: number, channelId: number) => void
  onToggleChannelProbe: (groupId: number, channelId: number) => void
  onUpdateChannelWeight: (
    groupId: number,
    channelId: number,
    weight: number
  ) => void
  onSwitchToEmbedPreview: () => void
  onNotify: (msg: string) => void
}

interface EnrichedLineChannel {
  group: Sub2Group
  channel: UpstreamChannel
  skipReason: string | null
  ruleBlock: string | null
  category: 'active' | 'standby' | 'filtered'
}

export function VirtualLinesPanel({
  groups,
  virtualLines,
  publicSummaries,
  isLiveBackend,
  savingConfig,
  onCreateVirtualLine,
  onToggleVirtualLinePublic,
  onToggleChannelExcludePublic,
  onToggleChannelProbe,
  onUpdateChannelWeight,
  onSwitchToEmbedPreview,
  onNotify,
}: VirtualLinesPanelProps) {
  const [showCreateForm, setShowCreateForm] = useState(
    virtualLines.length === 0
  )
  const [newLineName, setNewLineName] = useState('')
  const [newLineSlug, setNewLineSlug] = useState('')
  const [newLineBadge, setNewLineBadge] = useState('Pro · 不降智 · 企业级')
  const [newLinePolicyId, setNewLinePolicyId] = useState<number>(
    groups[0]?.id ?? 0
  )
  const [creating, setCreating] = useState(false)
  const [expandedInactiveLines, setExpandedInactiveLines] = useState<
    Record<number, boolean>
  >({})
  const [inactiveFilterByLine, setInactiveFilterByLine] = useState<
    Record<number, 'standby' | 'all'>
  >({})

  useEffect(() => {
    if (!newLinePolicyId && groups[0]) {
      setNewLinePolicyId(groups[0].id)
    }
  }, [groups, newLinePolicyId])

  const toggleInactiveDrawer = (lineId: number) => {
    setExpandedInactiveLines((prev) => ({
      ...prev,
      [lineId]: !prev[lineId],
    }))
  }

  const handleCreate = async () => {
    if (!onCreateVirtualLine) return
    const selectedGroup = groups.find((g) => g.id === newLinePolicyId)
    if (!selectedGroup || !newLineName.trim() || !newLineSlug.trim()) return

    setCreating(true)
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
      setShowCreateForm(false)
      onNotify('企业线路创建并绑定成功')
    } catch (err) {
      onNotify(
        `创建失败：${err instanceof Error ? err.message : String(err)}`
      )
    } finally {
      setCreating(false)
    }
  }

  return (
    <div className='space-y-4'>
      {/* 顶部工具栏 */}
      <div className='bg-card-surface flex flex-col gap-3 rounded-2xl border px-5 py-4 shadow-2xs sm:flex-row sm:items-center sm:justify-between'>
        <div>
          <h2 className='text-base font-semibold tracking-tight'>
            企业线路聚合配置
          </h2>
          <p className='text-muted-copy mt-0.5 text-xs'>
            仅展示正在参与聚合探测的在役上游（已删除账号自动剔除，未开启或已过滤渠道默认折叠）。
          </p>
        </div>

        <div className='flex shrink-0 flex-wrap items-center gap-2'>
          {groups.length > 0 && onCreateVirtualLine && (
            <button
              type='button'
              onClick={() => setShowCreateForm((v) => !v)}
              className={cn(
                'inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-medium shadow-2xs hover:shadow-xs',
                showCreateForm
                  ? 'bg-muted-surface text-foreground hover:border-slate-300 dark:hover:border-slate-600'
                  : 'bg-card-surface hover:border-emerald-400/70 hover:bg-emerald-50 hover:text-emerald-700 dark:hover:border-emerald-500/50 dark:hover:bg-emerald-500/15 dark:hover:text-emerald-300'
              )}
            >
              {showCreateForm ? (
                <>
                  <X className='h-3.5 w-3.5' />
                  收起表单
                </>
              ) : (
                <>
                  <Plus className='h-3.5 w-3.5 text-emerald-500' />
                  新建企业线路
                </>
              )}
            </button>
          )}
          <button
            type='button'
            onClick={onSwitchToEmbedPreview}
            className='inline-flex items-center gap-1.5 rounded-lg bg-emerald-600 px-3 py-1.5 text-xs font-medium text-white transition-colors hover:bg-emerald-500'
          >
            <Eye className='h-3.5 w-3.5' />
            预览对外嵌入页
          </button>
        </div>
      </div>

      {/* 可折叠：新建企业线路表单 */}
      {showCreateForm && groups.length > 0 && onCreateVirtualLine && (
        <div className='bg-card-surface space-y-3 rounded-2xl border border-emerald-500/30 p-4 text-xs shadow-2xs'>
          <div className='flex items-center justify-between'>
            <div className='flex items-center gap-1.5 text-sm font-semibold'>
              <Layers className='h-4 w-4 text-emerald-500' />
              新建对外「企业线路」并绑定 sub2 分组
            </div>
          </div>
          <div className='grid gap-3 sm:grid-cols-2 lg:grid-cols-4'>
            <div>
              <label className='text-muted-copy mb-1 block text-[11px]'>
                线路名称
              </label>
              <input
                type='text'
                value={newLineName}
                onChange={(e) => setNewLineName(e.target.value)}
                placeholder='如：OpenAI 企业专线'
                className='bg-surface w-full rounded-lg border px-2.5 py-2 text-xs outline-none focus:border-emerald-500'
              />
            </div>
            <div>
              <label className='text-muted-copy mb-1 block text-[11px]'>
                英文标识 (Slug)
              </label>
              <input
                type='text'
                value={newLineSlug}
                onChange={(e) => setNewLineSlug(e.target.value)}
                placeholder='如：openai-enterprise'
                className='bg-surface w-full rounded-lg border px-2.5 py-2 font-mono text-xs outline-none focus:border-emerald-500'
              />
            </div>
            <div>
              <label className='text-muted-copy mb-1 block text-[11px]'>
                对外标签
              </label>
              <input
                type='text'
                value={newLineBadge}
                onChange={(e) => setNewLineBadge(e.target.value)}
                placeholder='Pro · 不降智 · 企业级'
                className='bg-surface w-full rounded-lg border px-2.5 py-2 text-xs outline-none focus:border-emerald-500'
              />
            </div>
            <div>
              <label className='text-muted-copy mb-1 block text-[11px]'>
                绑定 sub2 分组
              </label>
              <select
                value={newLinePolicyId}
                onChange={(e) => setNewLinePolicyId(Number(e.target.value))}
                className='bg-surface w-full rounded-lg border px-2.5 py-2 text-xs outline-none focus:border-emerald-500'
              >
                {groups.map((g) => (
                  <option key={g.id} value={g.id}>
                    #{g.sub2GroupId} {g.displayAlias} (
                    {isSub2GroupActive(g) ? 'sub2 开启' : 'sub2 关闭'})
                  </option>
                ))}
              </select>
            </div>
          </div>
          <div className='flex justify-end gap-2'>
            <button
              type='button'
              onClick={() => setShowCreateForm(false)}
              className='hover:bg-muted-surface rounded-lg border px-3 py-1.5 text-xs font-medium'
            >
              取消
            </button>
            <button
              type='button'
              disabled={
                !newLineName.trim() ||
                !newLineSlug.trim() ||
                !newLinePolicyId ||
                savingConfig ||
                creating
              }
              onClick={() => void handleCreate()}
              className='rounded-lg bg-emerald-600 px-3.5 py-1.5 text-xs font-medium text-white hover:bg-emerald-500 disabled:opacity-50'
            >
              {creating ? '创建中...' : '创建并公开至嵌入页'}
            </button>
          </div>
        </div>
      )}

      {/* 企业线路卡片列表 */}
      {virtualLines.length === 0 ? (
        <div className='bg-card-surface text-muted-copy rounded-2xl border p-12 text-center text-xs'>
          尚未配置任何企业线路，点击上方「新建企业线路」即可将 sub2 分组聚合展示到对外嵌入页。
        </div>
      ) : (
        virtualLines.map((line) => {
          const summary = publicSummaries.find((s) => s.id === line.id)
          const boundGroups = line.bindings
            .map((b) =>
              b.policyId
                ? groups.find((g) => g.id === b.policyId)
                : groups.find((g) => g.sub2GroupId === b.sub2GroupId)
            )
            .filter((g): g is Sub2Group => Boolean(g))

          const allItems: EnrichedLineChannel[] = boundGroups.flatMap((group) =>
            group.channels.map((channel) => {
              const skipReason = resolveChannelSkipReason(
                group,
                channel,
                isLiveBackend
              )
              const category = classifyChannel(group, channel, skipReason)
              const ruleBlock = getChannelRuleBlockReason(group, channel)
              return { group, channel, skipReason, ruleBlock, category }
            })
          )

          const activeItems = allItems
            .filter((item) => item.category === 'active')
            .sort((a, b) => {
              if (
                a.channel.excludedFromPublic !== b.channel.excludedFromPublic
              ) {
                return a.channel.excludedFromPublic ? 1 : -1
              }
              return b.channel.weight - a.channel.weight
            })

          const standbyItems = allItems.filter(
            (item) => item.category === 'standby'
          )
          const filteredItems = allItems.filter(
            (item) => item.category === 'filtered'
          )
          const inactiveItems = [...standbyItems, ...filteredItems]

          const includedWeightSum = activeItems
            .filter((item) => !item.channel.excludedFromPublic)
            .reduce((sum, item) => sum + Math.max(1, item.channel.weight), 0)

          const isInactiveExpanded = Boolean(expandedInactiveLines[line.id])
          const currentInactiveFilter =
            inactiveFilterByLine[line.id] ??
            (standbyItems.length > 0 ? 'standby' : 'all')
          const displayedInactive =
            currentInactiveFilter === 'standby' ? standbyItems : inactiveItems

          return (
            <div
              key={line.id}
              className='bg-card-surface overflow-hidden rounded-2xl border shadow-2xs'
            >
              {/* 卡片头部 */}
              <div className='flex flex-col gap-3 border-b bg-slate-50/60 px-5 py-4 lg:flex-row lg:items-center lg:justify-between dark:bg-slate-900/40'>
                <div className='min-w-0 space-y-1.5'>
                  <div className='flex flex-wrap items-center gap-2'>
                    <h3 className='text-base font-semibold tracking-tight'>
                      {line.name}
                    </h3>
                    {summary && <StatusBadge status={summary.status} />}
                    {boundGroups.map((g) => {
                      const gActive = isSub2GroupActive(g)
                      return (
                        <span
                          key={g.id}
                          className='bg-card-surface text-muted-copy inline-flex items-center gap-1.5 rounded-md border px-2 py-0.5 font-mono text-[11px]'
                        >
                          <span
                            className={cn(
                              'h-1.5 w-1.5 rounded-full',
                              gActive ? 'bg-emerald-500' : 'bg-slate-400'
                            )}
                          />
                          #{g.sub2GroupId} {g.displayAlias}
                          {!gActive && (
                            <span className='text-[10px] text-slate-500'>
                              (sub2 已关)
                            </span>
                          )}
                        </span>
                      )
                    })}
                  </div>
                  <p className='text-muted-copy text-xs'>
                    满血判定：在役健康上游权重占比 ≥{' '}
                    {Math.round(line.healthyWeightThreshold * 100)}% 且加权分 ≥{' '}
                    {line.healthyScoreThreshold} 分
                  </p>
                </div>

                <div className='flex flex-wrap items-center gap-2.5'>
                  {summary && (
                    <div className='bg-card-surface flex items-center gap-3.5 rounded-xl border px-3.5 py-2 text-xs'>
                      <div>
                        <div className='text-muted-copy text-[10px]'>
                          对外汇总分
                        </div>
                        <div className='text-base leading-tight'>
                          <ScorePill score={summary.overallScore} />
                        </div>
                      </div>
                      <div className='h-6 w-px bg-slate-200 dark:bg-slate-800' />
                      <div>
                        <div className='text-muted-copy text-[10px]'>
                          健康权重
                        </div>
                        <div className='text-base leading-tight font-semibold tabular-nums'>
                          {Math.round(summary.healthyWeightRatio * 100)}%
                        </div>
                      </div>
                      <div className='h-6 w-px bg-slate-200 dark:bg-slate-800' />
                      <div>
                        <div className='text-muted-copy text-[10px]'>
                          参与上游
                        </div>
                        <div className='text-base leading-tight font-semibold tabular-nums'>
                          {
                            activeItems.filter(
                              (i) => !i.channel.excludedFromPublic
                            ).length
                          }
                          <span className='text-muted-copy text-[11px] font-normal'>
                            /{activeItems.length}
                          </span>
                        </div>
                      </div>
                    </div>
                  )}

                  <button
                    type='button'
                    onClick={() => onToggleVirtualLinePublic(line.id)}
                    className={cn(
                      'inline-flex items-center gap-1.5 rounded-xl border px-3 py-2 text-xs font-medium shadow-2xs hover:shadow-xs',
                      line.visibleToPublic
                        ? 'border-emerald-500/35 bg-emerald-500/10 text-emerald-700 hover:border-emerald-500/65 hover:bg-emerald-500/20 dark:text-emerald-300'
                        : 'bg-card-surface text-muted-copy hover:border-slate-400/70 hover:bg-muted-surface hover:text-foreground'
                    )}
                  >
                    {line.visibleToPublic ? (
                      <>
                        <Eye className='h-3.5 w-3.5' />
                        已公开至嵌入页
                      </>
                    ) : (
                      <>
                        <EyeOff className='h-3.5 w-3.5' />
                        未公开
                      </>
                    )}
                  </button>
                </div>
              </div>

              {/* 主体：仅展示参与聚合的在役上游 */}
              <div className='px-5 py-4'>
                <div className='mb-2.5 flex items-center justify-between'>
                  <span className='text-muted-copy text-xs font-medium'>
                    参与聚合的在役上游（{activeItems.length}）
                  </span>
                  {activeItems.length > 0 && (
                    <span className='text-muted-copy text-[11px]'>
                      拖动权重滑块实时调整加权占比
                    </span>
                  )}
                </div>

                {activeItems.length === 0 ? (
                  <div className='text-muted-copy rounded-xl border border-dashed py-8 text-center text-xs'>
                    当前绑定分组暂无已开启探测的上游渠道。
                    {standbyItems.length > 0
                      ? '可展开下方「未参与聚合的组内渠道」一键开启探测。'
                      : '请先在「分组与上游渠道」中检查分组规则或开启探测。'}
                  </div>
                ) : (
                  <div className='overflow-x-auto'>
                    <table className='w-full text-left text-xs'>
                      <thead>
                        <tr className='text-muted-copy border-b text-[11px]'>
                          <th className='pb-2 font-medium'>上游渠道</th>
                          <th className='pb-2 font-medium'>探测状态</th>
                          <th className='pb-2 font-medium'>聚合权重与占比</th>
                          <th className='pb-2 text-right font-medium'>
                            监测侧汇总控制
                          </th>
                        </tr>
                      </thead>
                      <tbody className='divide-y'>
                        {activeItems.map(({ group, channel }) => {
                          const sharePct =
                            !channel.excludedFromPublic &&
                            includedWeightSum > 0
                              ? Math.round(
                                  (Math.max(1, channel.weight) /
                                    includedWeightSum) *
                                    100
                                )
                              : 0
                          return (
                            <tr
                              key={channel.id}
                              className={cn(
                                'transition-colors hover:bg-muted-surface/35',
                                channel.excludedFromPublic && 'opacity-70'
                              )}
                            >
                              <td className='py-3 pr-4'>
                                <div className='flex items-center gap-2'>
                                  <span className='font-medium'>
                                    {channel.name}
                                  </span>
                                  {boundGroups.length > 1 && (
                                    <span className='bg-muted-surface text-muted-copy rounded px-1.5 py-0.5 font-mono text-[10px]'>
                                      #{group.sub2GroupId}
                                    </span>
                                  )}
                                </div>
                                <div className='text-muted-copy mt-0.5 flex items-center gap-1.5 font-mono text-[11px]'>
                                  <span>#{channel.sub2AccountId}</span>
                                  <span>·</span>
                                  <Globe className='h-3 w-3 shrink-0' />
                                  <span>{channel.baseUrl}</span>
                                </div>
                              </td>

                              <td className='py-3 pr-4 whitespace-nowrap'>
                                <div className='flex items-center gap-2'>
                                  <StatusBadge
                                    status={
                                      channel.excludedFromPublic
                                        ? 'isolated'
                                        : channel.lastStatus
                                    }
                                  />
                                  <ScorePill score={channel.lastScore} />
                                </div>
                              </td>

                              <td className='py-3 pr-4 whitespace-nowrap'>
                                <div className='flex items-center gap-2.5'>
                                  <SlidersHorizontal className='text-muted-copy h-3.5 w-3.5 shrink-0' />
                                  <input
                                    type='range'
                                    min={1}
                                    max={100}
                                    step={1}
                                    disabled={channel.excludedFromPublic}
                                    value={Math.min(100, Math.max(1, channel.weight))}
                                    onChange={(e) =>
                                      onUpdateChannelWeight(
                                        group.id,
                                        channel.id,
                                        Number(e.target.value)
                                      )
                                    }
                                    className='w-24 accent-emerald-600 disabled:opacity-40'
                                  />
                                  <input
                                    type='number'
                                    min={1}
                                    max={1000}
                                    disabled={channel.excludedFromPublic}
                                    value={channel.weight}
                                    onChange={(e) => {
                                      const v = Number(e.target.value)
                                      if (!Number.isNaN(v) && v >= 1 && v <= 1000) {
                                        onUpdateChannelWeight(
                                          group.id,
                                          channel.id,
                                          Math.round(v)
                                        )
                                      }
                                    }}
                                    aria-label={`${channel.name} 权重`}
                                    className='bg-surface w-14 rounded-md border px-1.5 py-0.5 text-center font-mono text-xs font-medium tabular-nums outline-none focus:border-emerald-500 disabled:opacity-40'
                                  />
                                  <span className='bg-muted-surface text-muted-copy rounded px-1.5 py-0.5 font-mono text-[10px] tabular-nums'>
                                    {channel.excludedFromPublic
                                      ? '不计入'
                                      : `${sharePct}%`}
                                  </span>
                                </div>
                              </td>

                              <td className='py-3 text-right whitespace-nowrap'>
                                <button
                                  type='button'
                                  onClick={() =>
                                    onToggleChannelExcludePublic(
                                      group.id,
                                      channel.id
                                    )
                                  }
                                  className={cn(
                                    'inline-flex items-center gap-1 rounded-lg border px-2.5 py-1.5 text-[11px] font-medium shadow-2xs hover:shadow-xs',
                                    channel.excludedFromPublic
                                      ? 'border-violet-500/40 bg-violet-500/10 text-violet-700 hover:border-violet-500/70 hover:bg-violet-500/20 dark:text-violet-300'
                                      : 'bg-card-surface text-muted-copy hover:border-amber-400/80 hover:bg-amber-50 hover:text-amber-700 dark:hover:border-amber-500/50 dark:hover:bg-amber-500/15 dark:hover:text-amber-300'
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
                              </td>
                            </tr>
                          )
                        })}
                      </tbody>
                    </table>
                  </div>
                )}
              </div>

              {/* 底部可折叠抽屉：未参与聚合的组内渠道（默认折叠，彻底告别满屏灰行） */}
              {inactiveItems.length > 0 && (
                <div className='border-t bg-slate-50/40 dark:bg-slate-900/25'>
                  <button
                    type='button'
                    onClick={() => toggleInactiveDrawer(line.id)}
                    className='group text-muted-copy hover:text-foreground flex w-full items-center justify-between px-5 py-2.5 text-xs hover:bg-slate-100/80 dark:hover:bg-slate-800/50'
                  >
                    <span className='inline-flex items-center gap-1.5 font-medium'>
                      {isInactiveExpanded ? (
                        <ChevronDown className='h-3.5 w-3.5' />
                      ) : (
                        <ChevronRight className='h-3.5 w-3.5 transition-transform group-hover:translate-x-0.5' />
                      )}
                      未参与聚合的组内渠道（{inactiveItems.length}）
                      <span className='text-muted-copy font-normal'>
                        · {standbyItems.length} 个可开启 ·{' '}
                        {filteredItems.length} 个 sub2 停用/过滤
                      </span>
                    </span>
                    <span className='bg-card-surface group-hover:border-slate-300 dark:group-hover:border-slate-600 rounded-md border px-2 py-0.5 text-[11px] font-medium shadow-2xs'>
                      {isInactiveExpanded ? '收起' : '展开管理'}
                    </span>
                  </button>

                  {isInactiveExpanded && (
                    <div className='border-t px-5 py-3'>
                      <div className='mb-2.5 flex items-center justify-between gap-2'>
                        <div className='inline-flex gap-0.5 rounded-xl border bg-slate-200/70 p-1 text-[11px] dark:bg-slate-800/80'>
                          <button
                            type='button'
                            onClick={() =>
                              setInactiveFilterByLine((prev) => ({
                                ...prev,
                                [line.id]: 'standby',
                              }))
                            }
                            className={cn(
                              'rounded-lg px-2.5 py-1 font-medium',
                              currentInactiveFilter === 'standby'
                                ? 'bg-card-surface text-foreground shadow-xs ring-1 ring-slate-900/5 dark:ring-white/10'
                                : 'text-muted-copy hover:bg-white/75 hover:text-foreground hover:shadow-2xs dark:hover:bg-slate-700/80'
                            )}
                          >
                            仅看可开启 ({standbyItems.length})
                          </button>
                          <button
                            type='button'
                            onClick={() =>
                              setInactiveFilterByLine((prev) => ({
                                ...prev,
                                [line.id]: 'all',
                              }))
                            }
                            className={cn(
                              'rounded-lg px-2.5 py-1 font-medium',
                              currentInactiveFilter === 'all'
                                ? 'bg-card-surface text-foreground shadow-xs ring-1 ring-slate-900/5 dark:ring-white/10'
                                : 'text-muted-copy hover:bg-white/75 hover:text-foreground hover:shadow-2xs dark:hover:bg-slate-700/80'
                            )}
                          >
                            全部未参与 ({inactiveItems.length})
                          </button>
                        </div>
                        <span className='text-muted-copy text-[11px]'>
                          未开启探测的渠道不消耗任何上游额度
                        </span>
                      </div>

                      {displayedInactive.length === 0 ? (
                        <div className='text-muted-copy py-6 text-center text-xs'>
                          当前没有符合条件的可开启渠道。
                        </div>
                      ) : (
                        <div className='divide-y rounded-xl border bg-white/70 dark:bg-slate-950/30'>
                          {displayedInactive.map(
                            ({ group, channel, category, ruleBlock }) => {
                              const sub2Badge = getSub2ChannelLabel(channel)
                              const canEnable = category === 'standby'
                              return (
                                <div
                                  key={channel.id}
                                  className='flex flex-col gap-2 px-3.5 py-2.5 text-xs sm:flex-row sm:items-center sm:justify-between'
                                >
                                  <div className='min-w-0'>
                                    <div className='flex flex-wrap items-center gap-1.5'>
                                      <span className='font-medium'>
                                        {channel.name}
                                      </span>
                                      <span className='bg-muted-surface text-muted-copy rounded px-1.5 py-0.5 font-mono text-[10px]'>
                                        #{channel.sub2AccountId}
                                      </span>
                                      <span className='bg-muted-surface text-muted-copy rounded px-1.5 py-0.5 font-mono text-[10px]'>
                                        {channel.accountType}
                                      </span>
                                      <span
                                        className={cn(
                                          'rounded px-1.5 py-0.5 text-[10px] font-medium',
                                          sub2Badge.active
                                            ? 'bg-emerald-500/10 text-emerald-700 dark:text-emerald-400'
                                            : 'bg-amber-500/12 text-amber-700 dark:text-amber-300'
                                        )}
                                      >
                                        {sub2Badge.label}
                                      </span>
                                    </div>
                                    <div className='text-muted-copy mt-0.5 font-mono text-[11px]'>
                                      {channel.baseUrl}
                                    </div>
                                  </div>

                                  <div className='flex shrink-0 items-center gap-2'>
                                    {canEnable ? (
                                      <button
                                        type='button'
                                        onClick={() =>
                                          onToggleChannelProbe(
                                            group.id,
                                            channel.id
                                          )
                                        }
                                        className='rounded-lg border border-emerald-500/35 bg-emerald-500/10 px-2.5 py-1 text-[11px] font-medium text-emerald-700 shadow-2xs hover:border-emerald-500/70 hover:bg-emerald-500/20 hover:shadow-xs dark:text-emerald-300'
                                      >
                                        开启探测并加入聚合
                                      </button>
                                    ) : (
                                      <span className='text-muted-copy rounded-full border px-2.5 py-0.5 text-[11px]'>
                                        {ruleBlock ?? '规则过滤'}
                                      </span>
                                    )}
                                  </div>
                                </div>
                              )
                            }
                          )}
                        </div>
                      )}
                    </div>
                  )}
                </div>
              )}
            </div>
          )
        })
      )}
    </div>
  )
}
