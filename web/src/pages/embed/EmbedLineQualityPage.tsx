import {
  ArrowUpRight,
  Brain,
  Candy,
  CheckCircle2,
  Eye,
  Layers,
  Loader2,
  Palette,
  ShieldCheck,
  Sparkles,
} from 'lucide-react'
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  Line,
  LineChart,
  ResponsiveContainer,
  Tooltip,
  YAxis,
} from 'recharts'
import { PandaArtworkCanvas } from '@/components/panda/PandaArtworkCanvas'
import { PandaArtworkModal } from '@/components/panda/PandaArtworkModal'
import { StatusBadge } from '@/components/ui/status-badge'
import { cn } from '@/lib/utils'
import type {
  PandaArtworkSample,
  PublicVirtualLineSummary,
  SuiteCheckRecord,
} from '@/types/monitor'
import { ModelDetailDrawer } from './ModelDetailDrawer'

interface EmbedLineQualityPageProps {
  lines: PublicVirtualLineSummary[]
  embedded?: boolean
  onFetchArtwork?: (
    slug: string,
    runUid: string,
    signal?: AbortSignal
  ) => Promise<PandaArtworkSample | null>
}

type TimelineSuiteTab = 'candy' | 'panda'

export function EmbedLineQualityPage({
  lines,
  embedded = false,
  onFetchArtwork,
}: EmbedLineQualityPageProps) {
  // P1-23: Prefer the first public line that actually has probed model data so an empty first line
  // never traps users out of switching to populated lines.
  const defaultSlug = useMemo(
    () => (lines.find((l) => l.models.length > 0) ?? lines[0])?.slug ?? '',
    [lines]
  )
  const [selectedSlug, setSelectedSlug] = useState<string>(defaultSlug)
  const [selectedModelIdx, setSelectedModelIdx] = useState<number>(0)
  const [activeSuite, setActiveSuite] = useState<TimelineSuiteTab>('candy')
  const [selectedSampleId, setSelectedSampleId] = useState<string>('')
  const [hoveredDot, setHoveredDot] = useState<{
    record: SuiteCheckRecord
    anchorPct: number
  } | null>(null)
  const [previewArtwork, setPreviewArtwork] =
    useState<PandaArtworkSample | null>(null)
  const [loadedArtworks, setLoadedArtworks] = useState<
    Record<string, PandaArtworkSample>
  >({})
  const [loadingArtworkId, setLoadingArtworkId] = useState<string | null>(null)
  const [artworkError, setArtworkError] = useState<string>('')
  const artworkAbortRef = useRef<AbortController | null>(null)
  const [detailOpen, setDetailOpen] = useState(false)

  useEffect(() => {
    if (lines.length === 0) return
    const current = lines.find((l) => l.slug === selectedSlug)
    if (!current) {
      setSelectedSlug(defaultSlug)
    }
  }, [lines, selectedSlug, defaultSlug])

  const activeLine = useMemo(
    () =>
      lines.find((l) => l.slug === selectedSlug) ??
      lines.find((l) => l.models.length > 0) ??
      lines[0] ??
      null,
    [lines, selectedSlug]
  )

  useEffect(() => {
    artworkAbortRef.current?.abort()
    setLoadingArtworkId(null)
    setSelectedModelIdx(0)
    setHoveredDot(null)
    setArtworkError('')
  }, [activeLine?.slug])

  // P1-24: Support multi-model lines deterministically while keeping single-model layout unchanged.
  const activeModel =
    activeLine?.models[selectedModelIdx] ?? activeLine?.models[0] ?? null

  useEffect(() => {
    if (activeModel?.pandaSamples[0]) {
      setSelectedSampleId(activeModel.pandaSamples[0].id)
    } else {
      setSelectedSampleId('')
    }
    setArtworkError('')
  }, [activeLine?.slug, selectedModelIdx, activeModel?.model, activeModel?.pandaSamples.length])

  useEffect(() => {
    return () => {
      artworkAbortRef.current?.abort()
    }
  }, [])

  const fetchFullArtwork = useCallback(
    async (
      slug: string,
      sampleId: string,
      openModal: boolean,
      localFallback?: PandaArtworkSample
    ) => {
      const cached = loadedArtworks[sampleId]
      if (cached && cached.sanitizedSvg) {
        setArtworkError('')
        if (openModal) setPreviewArtwork(cached)
        return
      }
      if (localFallback && (localFallback.sanitizedSvg || !onFetchArtwork)) {
        setArtworkError('')
        if (openModal) setPreviewArtwork(localFallback)
        return
      }
      if (!onFetchArtwork) {
        if (openModal && localFallback) setPreviewArtwork(localFallback)
        return
      }

      artworkAbortRef.current?.abort()
      const ctrl = new AbortController()
      artworkAbortRef.current = ctrl
      setLoadingArtworkId(sampleId)
      setArtworkError('')
      try {
        const fetched = await onFetchArtwork(slug, sampleId, ctrl.signal)
        if (ctrl.signal.aborted) return
        if (fetched) {
          setLoadedArtworks((prev) => ({ ...prev, [sampleId]: fetched }))
          if (openModal) setPreviewArtwork(fetched)
        } else {
          setArtworkError('该次探测未找到可展示的完整作品')
        }
      } catch (err) {
        if (ctrl.signal.aborted) return
        setArtworkError(
          err instanceof Error ? `作品加载失败：${err.message}` : '作品加载失败'
        )
      } finally {
        if (!ctrl.signal.aborted) {
          setLoadingArtworkId((prev) => (prev === sampleId ? null : prev))
        }
      }
    },
    [loadedArtworks, onFetchArtwork]
  )

  useEffect(() => {
    if (!hoveredDot) return
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setHoveredDot(null)
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [hoveredDot])

  if (!activeLine) {
    return (
      <div className='mx-auto max-w-5xl px-4 py-12 text-center text-sm text-slate-500'>
        暂无已公开的企业线路观测对象，请在管理后台配置数据源、同步分组并开启对外展示。
      </div>
    )
  }

  const lineSwitcher =
    lines.length > 1 ? (
      <div className='bg-muted-surface inline-flex self-start rounded-xl border p-1 sm:self-auto'>
        {lines.map((line) => (
          <button
            key={line.slug}
            type='button'
            onClick={() => setSelectedSlug(line.slug)}
            className={cn(
              'inline-flex items-center gap-1.5 rounded-lg px-3 py-1.5 text-xs font-medium',
              line.slug === activeLine.slug
                ? 'bg-card-surface text-foreground shadow-xs ring-1 ring-slate-900/5 dark:ring-white/10'
                : 'text-muted-copy hover:bg-white/75 hover:text-foreground hover:shadow-2xs dark:hover:bg-slate-800/80'
            )}
          >
            <Layers className='h-3.5 w-3.5 text-emerald-500' />
            {line.name}
          </button>
        ))}
      </div>
    ) : null

  if (!activeModel) {
    return (
      <div
        className={cn(
          'mx-auto w-full max-w-5xl space-y-6',
          embedded ? 'px-4 py-5 sm:px-6' : 'px-4 py-7 sm:px-6'
        )}
      >
        <header className='flex flex-col gap-3 sm:flex-row sm:items-end sm:justify-between'>
          <div className='space-y-1.5'>
            <div className='text-muted-copy text-xs font-medium tracking-wide'>
              当前观测对象
            </div>
            <h1 className='text-2xl font-bold tracking-tight sm:text-[28px]'>
              {activeLine.name}
            </h1>
          </div>
          {lineSwitcher}
        </header>
        <div className='bg-card-surface text-muted-copy rounded-2xl border p-10 text-center text-xs'>
          当前线路暂无已完成的模型探测记录，请等待首次探测完成或切换查看其他企业线路。
        </div>
      </div>
    )
  }

  const activeTimeline =
    activeSuite === 'candy'
      ? activeModel.candyTimeline60
      : activeModel.pandaTimeline60

  const rawSelectedSample =
    activeModel.pandaSamples.find((s) => s.id === selectedSampleId) ??
    activeModel.pandaSamples[0] ??
    null
  const selectedSample = rawSelectedSample
    ? loadedArtworks[rawSelectedSample.id]
      ? {
          ...rawSelectedSample,
          ...loadedArtworks[rawSelectedSample.id],
          label: rawSelectedSample.label,
        }
      : rawSelectedSample
    : null

  const firstTrendTime = activeModel.qualityTrend24[0]?.time ?? '--:--'
  const lastTrendTime =
    activeModel.qualityTrend24[activeModel.qualityTrend24.length - 1]?.time ??
    '--:--'

  return (
    <div
      className={cn(
        'mx-auto w-full max-w-5xl space-y-7',
        embedded ? 'px-4 py-5 sm:px-6' : 'px-4 py-7 sm:px-6'
      )}
    >
      {/* 顶部观测对象标题区 */}
      <header className='flex flex-col gap-3 sm:flex-row sm:items-end sm:justify-between'>
        <div className='space-y-2'>
          <div className='text-muted-copy text-xs font-medium tracking-wide'>
            当前观测对象
          </div>
          <div className='flex flex-wrap items-center gap-3'>
            <h1 className='text-2xl font-bold tracking-tight sm:text-[28px]'>
              {activeLine.name}
            </h1>
            <StatusBadge status={activeLine.status} size='md' pulse />
          </div>
          <div className='flex flex-wrap items-center gap-2 pt-0.5'>
            <span className='bg-muted-surface text-foreground rounded-md border px-2 py-0.5 text-xs font-medium'>
              {activeLine.badge}
            </span>
            <span className='text-muted-copy font-mono text-xs'>
              {activeModel.model}
            </span>
            <span className='text-muted-copy hidden text-xs sm:inline'>·</span>
            <span className='text-muted-copy hidden text-xs sm:inline'>
              reasoning: {activeModel.reasoningEffort} · 多节点冗余守护
            </span>
          </div>
          {activeLine.models.length > 1 && (
            <div className='flex flex-wrap items-center gap-1.5 pt-1'>
              {activeLine.models.map((m, idx) => (
                <button
                  key={`${m.model}-${idx}`}
                  type='button'
                  onClick={() => setSelectedModelIdx(idx)}
                  className={cn(
                    'rounded-lg border px-2.5 py-1 font-mono text-[11px] font-medium transition-colors',
                    idx === selectedModelIdx
                      ? 'border-emerald-500/50 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300'
                      : 'bg-card-surface text-muted-copy hover:bg-muted-surface hover:text-foreground'
                  )}
                >
                  {m.model}
                  {activeLine.models.filter((x) => x.model === m.model).length > 1
                    ? ` #${idx + 1}`
                    : ''}
                </button>
              ))}
            </div>
          )}
        </div>

        {lineSwitcher}
      </header>

      {/* Hero 双列观测区：左「满血综合指数曲线」，右「糖果答题 + SVG 创作」 */}
      <section className='grid gap-4 lg:grid-cols-2'>
        <div className='bg-card-surface flex flex-col justify-between rounded-2xl border p-5 shadow-[0_1px_2px_rgba(15,23,42,0.03)]'>
          <div>
            <div className='flex items-center justify-between text-xs'>
              <span className='text-muted-copy inline-flex items-center gap-1.5 font-medium'>
                <Sparkles className='h-3.5 w-3.5 text-emerald-600 dark:text-emerald-400' />
                满血综合指数
              </span>
              <span className='text-muted-copy'>防降智双维核验</span>
            </div>

            <div className='mt-3 flex flex-wrap items-end justify-between gap-3'>
              <div className='flex items-baseline gap-2.5'>
                <span className='text-4xl font-bold tracking-tight tabular-nums text-emerald-600 dark:text-emerald-400'>
                  {activeModel.recentAvgScore.toFixed(1)}
                </span>
                <div className='leading-tight'>
                  <div className='text-muted-copy text-xs font-medium'>分</div>
                  <div className='text-muted-copy text-[11px]'>
                    近 5 次核验均值
                  </div>
                </div>
              </div>

              <div className='flex flex-wrap items-center gap-1.5 text-[11px]'>
                <span className='inline-flex items-center gap-1 rounded-full border border-emerald-500/20 bg-emerald-500/8 px-2 py-0.5 font-medium text-emerald-700 dark:text-emerald-400'>
                  <Brain className='h-3 w-3' />
                  思考链 {activeModel.reasoningIntegrityRate}%
                </span>
                <span className='bg-muted-surface text-muted-copy inline-flex items-center gap-1 rounded-full border px-2 py-0.5 font-medium'>
                  <ShieldCheck className='h-3 w-3 text-emerald-500' />
                  指纹一致 {activeModel.modelConsistencyRate}%
                </span>
              </div>
            </div>
          </div>

          <div className='mt-4'>
            <div className='h-24 w-full'>
              {activeModel.qualityTrend24.length > 0 ? (
                <ResponsiveContainer width='100%' height='100%'>
                  <LineChart
                    data={activeModel.qualityTrend24}
                    margin={{ top: 8, right: 6, left: 6, bottom: 4 }}
                  >
                    <YAxis domain={[70, 100]} hide />
                    <Tooltip
                      cursor={{ stroke: 'rgba(16,185,129,0.25)', strokeWidth: 1 }}
                      content={({ active, payload }) => {
                        if (!active || !payload?.length) return null
                        const d = payload[0].payload as {
                          time: string
                          score: number
                          reasoningTokens: number
                        }
                        return (
                          <div className='bg-card-surface rounded-lg border px-2.5 py-1.5 text-[11px] shadow-md'>
                            <div className='font-medium'>{d.time}</div>
                            <div className='text-emerald-600 dark:text-emerald-400'>
                              综合指数：{d.score} 分
                            </div>
                            <div className='text-muted-copy'>
                              思考深度：{d.reasoningTokens} tokens
                            </div>
                          </div>
                        )
                      }}
                    />
                    <Line
                      type='monotone'
                      dataKey='score'
                      stroke='#0d9488'
                      strokeWidth={2}
                      dot={{
                        r: 2.5,
                        fill: '#0d9488',
                        stroke: '#ffffff',
                        strokeWidth: 1,
                      }}
                      activeDot={{
                        r: 4.5,
                        fill: '#10b981',
                        stroke: '#ffffff',
                        strokeWidth: 1.5,
                      }}
                    />
                  </LineChart>
                </ResponsiveContainer>
              ) : (
                <div className='text-muted-copy flex h-full items-center justify-center text-xs'>
                  等待首次探测完成生成走势曲线
                </div>
              )}
            </div>

            <div className='text-muted-copy mt-1 flex items-center justify-between text-[11px] tabular-nums'>
              <span>{firstTrendTime}</span>
              <span>
                最近 {activeModel.qualityTrend24.length} 次 · {lastTrendTime}
              </span>
            </div>
          </div>
        </div>

        {/* 右侧堆叠双卡：糖果答题 + SVG 创作 */}
        <div className='flex flex-col justify-between gap-3'>
          <div className='grid flex-1 gap-3'>
            <div
              role='button'
              tabIndex={0}
              onClick={() => setActiveSuite('candy')}
              onKeyDown={(e) => {
                if (e.key === 'Enter' || e.key === ' ') setActiveSuite('candy')
              }}
              className={cn(
                'bg-card-surface group flex cursor-pointer items-center justify-between rounded-2xl border px-5 py-4 transition-all',
                activeSuite === 'candy'
                  ? 'border-amber-500/45 shadow-xs'
                  : 'hover:border-slate-300 dark:hover:border-slate-700'
              )}
            >
              <div className='flex items-center gap-3.5'>
                <div className='flex h-11 w-11 shrink-0 items-center justify-center rounded-full border border-amber-500/30 bg-amber-500/10 text-amber-600 dark:text-amber-400'>
                  <Candy className='h-5 w-5' />
                </div>
                <div>
                  <div className='flex items-center gap-2'>
                    <span className='text-sm font-semibold'>糖果答题</span>
                    <span className='bg-muted-surface text-muted-copy rounded border px-1.5 py-0.5 font-mono text-[10px]'>
                      动态逻辑
                    </span>
                  </div>
                  <div className='text-muted-copy mt-0.5 text-xs tabular-nums'>
                    {activeModel.candyPassCount} / {activeModel.candyTotalCount}{' '}
                    次正常 · 每次随机参数防缓存
                  </div>
                </div>
              </div>

              <div className='text-right'>
                <div className='text-2xl font-bold tracking-tight tabular-nums'>
                  {activeModel.logicPassRate}
                  <span className='text-muted-copy ml-0.5 text-xs font-medium'>
                    %
                  </span>
                </div>
                <button
                  type='button'
                  onClick={(e) => {
                    e.stopPropagation()
                    setDetailOpen(true)
                  }}
                  className='text-muted-copy hover:text-foreground mt-0.5 inline-flex items-center gap-0.5 text-[11px] underline-offset-2 hover:underline'
                >
                  看最新原题
                  <ArrowUpRight className='h-3 w-3' />
                </button>
              </div>
            </div>

            <div
              role='button'
              tabIndex={0}
              onClick={() => setActiveSuite('panda')}
              onKeyDown={(e) => {
                if (e.key === 'Enter' || e.key === ' ') setActiveSuite('panda')
              }}
              className={cn(
                'bg-card-surface group flex cursor-pointer items-center justify-between rounded-2xl border px-5 py-4 transition-all',
                activeSuite === 'panda'
                  ? 'border-indigo-500/45 shadow-xs'
                  : 'hover:border-slate-300 dark:hover:border-slate-700'
              )}
            >
              <div className='flex items-center gap-3.5'>
                <div className='flex h-11 w-11 shrink-0 items-center justify-center rounded-full border border-indigo-500/30 bg-indigo-500/10 text-indigo-600 dark:text-indigo-400'>
                  <Palette className='h-5 w-5' />
                </div>
                <div>
                  <div className='flex items-center gap-2'>
                    <span className='text-sm font-semibold'>SVG 创作</span>
                    <span className='bg-muted-surface text-muted-copy rounded border px-1.5 py-0.5 font-mono text-[10px]'>
                      SVG + 视觉裁判
                    </span>
                  </div>
                  <div className='text-muted-copy mt-0.5 text-xs tabular-nums'>
                    {activeModel.pandaPassCount} / {activeModel.pandaTotalCount}{' '}
                    次正常
                    {activeModel.pandaFailCount > 0
                      ? ` · ${activeModel.pandaFailCount} 次未通过`
                      : ''}
                  </div>
                </div>
              </div>

              <div className='text-right'>
                <div className='text-2xl font-bold tracking-tight tabular-nums'>
                  {activeModel.pandaPassRate}
                  <span className='text-muted-copy ml-0.5 text-xs font-medium'>
                    %
                  </span>
                </div>
                <button
                  type='button'
                  onClick={(e) => {
                    e.stopPropagation()
                    document
                      .getElementById('panda-gallery')
                      ?.scrollIntoView({ behavior: 'smooth' })
                  }}
                  className='text-muted-copy hover:text-foreground mt-0.5 inline-flex items-center gap-0.5 text-[11px] underline-offset-2 hover:underline'
                >
                  看生成作品
                  <ArrowUpRight className='h-3 w-3' />
                </button>
              </div>
            </div>
          </div>

          <div className='text-muted-copy flex flex-wrap items-center justify-between gap-2 px-1 text-[11px]'>
            <span className='inline-flex items-center gap-1.5'>
              <span className='h-1.5 w-1.5 rounded-full bg-emerald-500' />
              自动观测已开启 · 仅校验满血智能（连通与延迟见「性能健康」）
            </span>
            <span className='tabular-nums'>
              平均思考 {activeModel.avgReasoningTokens} tokens
            </span>
          </div>
        </div>
      </section>

      {/* 01 检测时间线 */}
      <section className='space-y-3 border-t pt-6'>
        <div className='flex items-center justify-between'>
          <div className='flex items-center gap-2'>
            <span className='text-muted-copy font-mono text-xs'>01</span>
            <h2 className='text-sm font-semibold'>检测时间线</h2>
          </div>
          <span className='text-muted-copy text-xs'>
            最近 {activeTimeline.length} 次
          </span>
        </div>

        <div className='flex flex-wrap items-center justify-between gap-3'>
          <div className='bg-muted-surface inline-flex gap-0.5 rounded-xl border p-1'>
            <button
              type='button'
              onClick={() => setActiveSuite('candy')}
              className={cn(
                'inline-flex items-center gap-1.5 rounded-lg px-3.5 py-1.5 text-xs font-medium',
                activeSuite === 'candy'
                  ? 'bg-card-surface text-foreground shadow-xs ring-1 ring-slate-900/5 dark:ring-white/10'
                  : 'text-muted-copy hover:bg-white/75 hover:text-foreground hover:shadow-2xs dark:hover:bg-slate-800/80'
              )}
            >
              <Candy className='h-3.5 w-3.5 text-amber-500' />
              糖果答题
            </button>
            <button
              type='button'
              onClick={() => setActiveSuite('panda')}
              className={cn(
                'inline-flex items-center gap-1.5 rounded-lg px-3.5 py-1.5 text-xs font-medium',
                activeSuite === 'panda'
                  ? 'bg-card-surface text-foreground shadow-xs ring-1 ring-slate-900/5 dark:ring-white/10'
                  : 'text-muted-copy hover:bg-white/75 hover:text-foreground hover:shadow-2xs dark:hover:bg-slate-800/80'
              )}
            >
              <Palette className='h-3.5 w-3.5 text-indigo-500' />
              SVG 创作
            </button>
          </div>

          <span className='text-muted-copy text-xs'>
            {activeSuite === 'candy'
              ? activeModel.scheduleSummary
              : activeModel.pandaScheduleSummary}
          </span>
        </div>

        <div className='bg-card-surface relative rounded-2xl border p-4 sm:p-5'>
          <div className='relative'>
            {activeTimeline.length > 0 ? (
              <div className='grid grid-cols-15 gap-1.5 sm:grid-cols-30'>
                {activeTimeline.map((item) => {
                  const blockColor =
                    item.status === 'pass'
                      ? 'bg-emerald-500/85 hover:bg-emerald-400'
                      : item.status === 'fail'
                        ? 'bg-amber-400/95 hover:bg-amber-300'
                        : 'bg-rose-500/90 hover:bg-rose-400'

                  const showTooltipForTarget = (el: HTMLElement) => {
                    const parent = el.parentElement
                    let anchorPct = 50
                    if (parent) {
                      const pRect = parent.getBoundingClientRect()
                      const eRect = el.getBoundingClientRect()
                      if (pRect.width > 0) {
                        anchorPct =
                          ((eRect.left - pRect.left + eRect.width / 2) /
                            pRect.width) *
                          100
                      }
                    }
                    setHoveredDot({ record: item, anchorPct })
                  }

                  const canOpenSample =
                    activeSuite === 'panda' && Boolean(item.sampleId)
                  const isDotLoading =
                    canOpenSample && loadingArtworkId === item.sampleId

                  return (
                    <button
                      key={item.id}
                      type='button'
                      onMouseEnter={(e) => showTooltipForTarget(e.currentTarget)}
                      onMouseLeave={() => setHoveredDot(null)}
                      onFocus={(e) => showTooltipForTarget(e.currentTarget)}
                      onBlur={() => setHoveredDot(null)}
                      onClick={(e) => {
                        showTooltipForTarget(e.currentTarget)
                        if (activeSuite === 'panda' && item.sampleId) {
                          const existing = activeModel.pandaSamples.find(
                            (s) => s.id === item.sampleId
                          )
                          if (existing) {
                            setSelectedSampleId(existing.id)
                          }
                          void fetchFullArtwork(
                            activeLine.slug,
                            item.sampleId,
                            true,
                            existing
                          )
                        }
                      }}
                      aria-label={`${item.fullTime} ${item.status === 'pass' ? '通过' : item.status === 'fail' ? '未通过' : '异常'} ${item.score}分${canOpenSample ? '，点击查看完整作品' : ''}`}
                      className={cn(
                        'h-4 w-full rounded-[4px] transition-transform duration-150 focus:outline-none focus-visible:ring-2 focus-visible:ring-emerald-500',
                        blockColor,
                        canOpenSample && 'cursor-pointer',
                        isDotLoading && 'animate-pulse ring-2 ring-indigo-500/70',
                        hoveredDot?.record.id === item.id &&
                          'scale-115 ring-2 ring-slate-900/20 dark:ring-white/40'
                      )}
                    />
                  )
                })}
              </div>
            ) : (
              <div className='text-muted-copy py-4 text-center text-xs'>
                暂无探测记录，等待调度器执行或前往管理后台手动触发一次探测。
              </div>
            )}

            {hoveredDot && (
              <div
                className='bg-card-surface pointer-events-none absolute -top-2 z-30 w-60 -translate-y-full rounded-xl border p-3 text-xs shadow-xl'
                style={{
                  left: `clamp(0px, calc(${hoveredDot.anchorPct}% - 120px), calc(100% - 240px))`,
                }}
              >
                <div className='flex items-center justify-between gap-2 font-medium'>
                  <span className='font-mono text-[11px]'>
                    {hoveredDot.record.fullTime}
                  </span>
                  <span
                    className={cn(
                      'rounded px-1.5 py-0.5 text-[10px] font-semibold',
                      hoveredDot.record.status === 'pass'
                        ? 'bg-emerald-500/15 text-emerald-700 dark:text-emerald-400'
                        : hoveredDot.record.status === 'fail'
                          ? 'bg-amber-500/15 text-amber-700 dark:text-amber-400'
                          : 'bg-rose-500/15 text-rose-700 dark:text-rose-400'
                    )}
                  >
                    {hoveredDot.record.status === 'pass'
                      ? `通过 · ${hoveredDot.record.score}分`
                      : hoveredDot.record.status === 'fail'
                        ? '未通过'
                        : '异常'}
                  </span>
                </div>
                <p className='text-muted-copy mt-1.5 text-[11px] leading-relaxed'>
                  {hoveredDot.record.summary}
                </p>
                <div className='text-muted-copy mt-1.5 flex items-center justify-between border-t pt-1.5 text-[11px]'>
                  <span>思考链深度</span>
                  <span className='text-foreground font-mono font-medium'>
                    {hoveredDot.record.reasoningTokens} tokens
                  </span>
                </div>
                {activeSuite === 'panda' && hoveredDot.record.sampleId && (
                  <div className='mt-1.5 flex items-center justify-between border-t pt-1.5 text-[11px] font-medium text-indigo-600 dark:text-indigo-400'>
                    <span>
                      {loadingArtworkId === hoveredDot.record.sampleId
                        ? '正在加载完整作品...'
                        : '点击方块查看完整作品'}
                    </span>
                    <ArrowUpRight className='h-3 w-3' />
                  </div>
                )}
              </div>
            )}
          </div>

          {artworkError && (
            <div className='mt-2.5 rounded-lg border border-amber-500/30 bg-amber-500/10 px-3 py-1.5 text-[11px] text-amber-700 dark:text-amber-300'>
              {artworkError}
            </div>
          )}

          <div className='text-muted-copy mt-3.5 flex flex-wrap items-center justify-between gap-2 text-[11px]'>
            <span className='font-mono'>
              最近检测 {activeModel.lastCheckedFullTime}
            </span>
            <div className='flex items-center gap-3'>
              <span className='inline-flex items-center gap-1'>
                <span className='h-2 w-2 rounded-full bg-emerald-500' />
                通过
              </span>
              <span className='inline-flex items-center gap-1'>
                <span className='h-2 w-2 rounded-full bg-amber-400' />
                未通过
              </span>
              <span className='inline-flex items-center gap-1'>
                <span className='h-2 w-2 rounded-full bg-rose-500' />
                异常
              </span>
            </div>
          </div>

          {activeSuite === 'candy' && activeModel.latestCandySample && (
            <div className='bg-muted-surface/55 mt-3.5 flex flex-col gap-2 rounded-xl border px-3.5 py-2.5 text-xs sm:flex-row sm:items-center sm:justify-between'>
              <div className='flex items-center gap-2'>
                <CheckCircle2
                  className={cn(
                    'h-3.5 w-3.5 shrink-0',
                    activeModel.latestCandySample.passed
                      ? 'text-emerald-500'
                      : 'text-amber-500'
                  )}
                />
                <span className='text-muted-copy'>
                  最新动态糖果题{' '}
                  <code className='text-foreground font-mono'>
                    #{activeModel.latestCandySample.seed}
                  </code>{' '}
                  · 思考 {activeModel.latestCandySample.reasoningTokens} tokens ·{' '}
                  {activeModel.latestCandySample.passed
                    ? '4 轮约束推导与严格 JSON 校验通过'
                    : activeModel.latestCandySample.note}
                </span>
              </div>
              <button
                type='button'
                onClick={() => setDetailOpen(true)}
                className='text-foreground hover:bg-card-surface inline-flex shrink-0 items-center gap-1 self-start rounded-lg border px-2.5 py-1 text-[11px] font-medium transition-colors sm:self-auto'
              >
                查看题目与能力明细
                <ArrowUpRight className='h-3 w-3' />
              </button>
            </div>
          )}
        </div>
      </section>

      {/* 02 创作样本室（随机命题动态 SVG + 方案 A 独立视觉裁判验收） */}
      <section id='panda-gallery' className='space-y-3 border-t pt-6'>
        <div className='flex flex-wrap items-center justify-between gap-2'>
          <div className='flex items-center gap-2'>
            <span className='text-muted-copy font-mono text-xs'>02</span>
            <h2 className='text-sm font-semibold'>创作样本室</h2>
            <span className='text-muted-copy hidden text-xs sm:inline'>
              · 随机命题动态 SVG + 独立视觉裁判验收，彻底防静态图作弊
            </span>
          </div>
          <span className='text-muted-copy font-mono text-xs'>
            动态 SVG · {activeModel.model}
          </span>
        </div>

        {selectedSample ? (
          <div className='grid gap-4 lg:grid-cols-12'>
            <div className='bg-card-surface overflow-hidden rounded-2xl border p-3 shadow-[0_1px_2px_rgba(15,23,42,0.03)] lg:col-span-9'>
              <div
                role='button'
                tabIndex={0}
                onClick={() => {
                  void fetchFullArtwork(
                    activeLine.slug,
                    selectedSample.id,
                    true,
                    selectedSample
                  )
                }}
                onKeyDown={(e) => {
                  if (e.key === 'Enter' || e.key === ' ') {
                    e.preventDefault()
                    void fetchFullArtwork(
                      activeLine.slug,
                      selectedSample.id,
                      true,
                      selectedSample
                    )
                  }
                }}
                className='group relative cursor-pointer overflow-hidden rounded-xl'
              >
                {onFetchArtwork && !selectedSample.sanitizedSvg ? (
                  <div className='bg-muted-surface/60 text-muted-copy flex aspect-[16/10.2] flex-col items-center justify-center gap-2 rounded-2xl border text-xs'>
                    {loadingArtworkId === selectedSample.id ? (
                      <>
                        <Loader2 className='h-5 w-5 animate-spin text-indigo-500' />
                        <span>正在加载完整动态 SVG 作品...</span>
                      </>
                    ) : (
                      <>
                        <Palette className='h-5 w-5 text-indigo-500/80' />
                        <span>点击加载该历史创作的完整动态 SVG 作品</span>
                      </>
                    )}
                  </div>
                ) : (
                  <PandaArtworkCanvas
                    themeKey={selectedSample.themeKey}
                    title={selectedSample.title}
                    subtitle={selectedSample.subtitle}
                    edition={selectedSample.edition}
                    sanitizedSvg={selectedSample.sanitizedSvg}
                    interactive
                  />
                )}
              </div>

              <div className='mt-3 flex flex-wrap items-center justify-between gap-2 px-1 text-xs'>
                <div className='text-muted-copy flex flex-wrap items-center gap-2.5'>
                  <span className='font-mono'>{selectedSample.fullTime}</span>
                  <span>·</span>
                  <span>
                    {selectedSample.outputTokens > 0
                      ? `输出 ${selectedSample.outputTokens} tokens`
                      : '输出未上报'}
                  </span>
                  <span>·</span>
                  <span>思考 {selectedSample.reasoningTokens} tokens</span>
                  <span>·</span>
                  <span
                    className={cn(
                      'inline-flex items-center gap-1',
                      selectedSample.passed
                        ? 'text-emerald-600 dark:text-emerald-400'
                        : 'text-amber-600 dark:text-amber-400'
                    )}
                  >
                    <Eye className='h-3.5 w-3.5' />
                    {selectedSample.statusReason
                      ? selectedSample.statusReason
                      : selectedSample.judgeUsed
                        ? selectedSample.passed
                          ? `视觉裁判通过 (${selectedSample.score}分)`
                          : `视觉裁判未通过 (${selectedSample.score}分)`
                        : selectedSample.passed
                          ? `${selectedSample.svgElementsCount} 个矢量组件通过（未启视觉裁判）`
                          : '结构或综合核验未通过'}
                  </span>
                </div>
                <button
                  type='button'
                  onClick={() => {
                    void fetchFullArtwork(
                      activeLine.slug,
                      selectedSample.id,
                      true,
                      selectedSample
                    )
                  }}
                  className='text-foreground hover:bg-muted-surface inline-flex items-center gap-1 rounded-lg px-2 py-1 text-xs font-medium transition-colors'
                >
                  {loadingArtworkId === selectedSample.id ? (
                    <Loader2 className='h-3.5 w-3.5 animate-spin text-indigo-500' />
                  ) : null}
                  查看完整作品
                  <ArrowUpRight className='h-3.5 w-3.5' />
                </button>
              </div>
            </div>

            <div className='flex flex-col justify-between gap-3 lg:col-span-3'>
              <div className='flex gap-2.5 overflow-x-auto pb-1 lg:max-h-[430px] lg:flex-col lg:overflow-x-visible lg:overflow-y-auto lg:pr-1 lg:pb-0'>
                {activeModel.pandaSamples.map((rawSample, idx) => {
                  const cached = loadedArtworks[rawSample.id]
                  const sample = cached
                    ? { ...rawSample, ...cached, label: rawSample.label }
                    : rawSample
                  const isSelected = sample.id === selectedSample.id
                  const hasSvgPreview = Boolean(
                    sample.sanitizedSvg || !onFetchArtwork
                  )
                  const displayTitle =
                    sample.title && sample.title !== sample.label
                      ? sample.title
                      : sample.label
                  return (
                    <button
                      key={sample.id}
                      type='button'
                      onClick={() => {
                        setSelectedSampleId(sample.id)
                        if (!sample.sanitizedSvg && onFetchArtwork) {
                          void fetchFullArtwork(
                            activeLine.slug,
                            sample.id,
                            false,
                            sample
                          )
                        }
                      }}
                      className={cn(
                        'bg-card-surface flex w-40 shrink-0 flex-col gap-2 rounded-2xl border p-2.5 text-left transition-all lg:w-full lg:flex-row lg:items-center lg:gap-3',
                        isSelected
                          ? 'border-emerald-500/50 bg-emerald-500/[0.04] shadow-xs'
                          : 'hover:border-slate-300 dark:hover:border-slate-700'
                      )}
                    >
                      <div className='w-full shrink-0 overflow-hidden rounded-lg lg:w-16'>
                        {hasSvgPreview ? (
                          <PandaArtworkCanvas
                            themeKey={sample.themeKey}
                            title={sample.title}
                            subtitle={sample.subtitle}
                            edition={sample.edition}
                            sanitizedSvg={sample.sanitizedSvg}
                            compact
                            interactive={false}
                          />
                        ) : (
                          <div className='bg-muted-surface/75 flex aspect-[16/10] flex-col items-center justify-center gap-0.5 rounded-lg border border-slate-200/70 dark:border-slate-700/70'>
                            {loadingArtworkId === sample.id ? (
                              <Loader2 className='h-3.5 w-3.5 animate-spin text-indigo-500' />
                            ) : (
                              <Palette className='h-3.5 w-3.5 text-indigo-500/80' />
                            )}
                            <span className='text-muted-copy font-mono text-[9px] tabular-nums'>
                              {sample.score}分
                            </span>
                          </div>
                        )}
                      </div>
                      <div className='min-w-0 flex-1'>
                        <div className='flex items-center gap-1.5 text-xs font-semibold'>
                          <span className='truncate' title={displayTitle}>
                            {displayTitle}
                          </span>
                          {idx === 0 && (
                            <span className='inline-flex shrink-0 items-center rounded bg-emerald-500/12 px-1 py-0.2 text-[9px] font-medium text-emerald-700 dark:text-emerald-300'>
                              最新
                            </span>
                          )}
                        </div>
                        <div className='text-muted-copy mt-0.5 text-[11px] tabular-nums'>
                          {sample.timeShort} ·{' '}
                          <span
                            className={
                              sample.passed
                                ? 'text-emerald-600 dark:text-emerald-400'
                                : 'text-amber-600'
                            }
                          >
                            {sample.passed ? '通过' : '未通过'}
                          </span>
                        </div>
                      </div>
                    </button>
                  )
                })}
              </div>

              <div className='text-muted-copy px-1 text-[11px] leading-relaxed'>
                <div>
                  {activeModel.pandaSamplesWindow === 'recent'
                    ? `保留近期 ${activeModel.pandaSamples.length} 份创作`
                    : `最近 24 小时 · 共 ${activeModel.pandaSamples.length} 份创作`}
                </div>
                <div>点击时间线方块或画布可查看随机命题、视觉裁判评分与源码</div>
              </div>
            </div>
          </div>
        ) : (
          <div className='bg-card-surface text-muted-copy rounded-2xl border p-8 text-center text-xs'>
            尚无动态 SVG 创作样本，开启分组「动态 SVG 创作核验」或在管理后台触发一次创作测试后将在此展示。
          </div>
        )}
      </section>

      <footer className='text-muted-copy flex flex-col items-start justify-between gap-2 border-t pt-4 text-[11px] sm:flex-row sm:items-center'>
        <span>
          检测声明：本页专注于模型防降智与满血能力核验（动态糖果推理 + 随机命题动态 SVG 视觉裁判），服务连通性与延迟请查看「性能健康」。
        </span>
        <span className='shrink-0 font-mono'>Powered by sub2-hub</span>
      </footer>

      <PandaArtworkModal
        sample={previewArtwork}
        onClose={() => setPreviewArtwork(null)}
      />

      <ModelDetailDrawer
        lineName={activeLine.name}
        model={detailOpen ? activeModel : null}
        onClose={() => setDetailOpen(false)}
      />
    </div>
  )
}
