import {
  AlertTriangle,
  ArrowRightLeft,
  Brain,
  CheckCircle2,
  ChevronDown,
  ChevronUp,
  Code2,
  Eye,
  FileText,
  Loader2,
  Palette,
  RefreshCw,
  Settings2,
  ShieldCheck,
  Trash2,
  XCircle,
} from 'lucide-react'
import { useCallback, useEffect, useRef, useState } from 'react'
import { PandaArtworkCanvas } from '@/components/panda/PandaArtworkCanvas'
import { PandaArtworkModal } from '@/components/panda/PandaArtworkModal'
import { ScorePill, StatusBadge } from '@/components/ui/status-badge'
import { cn, formatDateTime } from '@/lib/utils'
import type {
  PandaArtworkSample,
  RunArtworkDTO,
  SVGPromptSelectionMode,
  SVGReviewAttemptDTO,
  SVGReviewConfigDTO,
  SVGReviewGroupDTO,
  SVGReviewStatus,
  SVGReviewsResponseDTO,
} from '@/types/monitor'

interface SvgReviewPanelProps {
  isLiveBackend: boolean
  onFetchReviews: (
    status: 'pending_review' | 'approved' | 'rejected' | 'all',
    offset?: number,
    signal?: AbortSignal
  ) => Promise<SVGReviewsResponseDTO>
  onDecideReview: (
    runUid: string,
    payload: {
      decision: 'approve' | 'reject'
      expectedStatus?: string
      rejectSiblings?: boolean
      note?: string
    }
  ) => Promise<void>
  onRejectGroup: (groupId: string) => Promise<void>
  onDeleteRun?: (runUid: string) => Promise<void>
  onFetchRunArtwork?: (
    runUid: string,
    signal?: AbortSignal
  ) => Promise<RunArtworkDTO | null>
  onUpdateReviewConfig: (payload: {
    selectionMode?: SVGPromptSelectionMode
    reviewEnabled?: boolean
    autoApproveMinTokens?: number
    retryOnLowTokens?: boolean
    retryRequireManualReview?: boolean
  }) => Promise<void>
  onCountsChange?: (pendingCount: number) => void
  onNotify: (msg: string) => void
}

type ReviewFilterTab = 'pending_review' | 'approved' | 'rejected' | 'all'

const REVIEW_STATUS_META: Record<
  SVGReviewStatus,
  { label: string; className: string }
> = {
  pending_review: {
    label: '待审核',
    className:
      'border-amber-500/35 bg-amber-500/10 text-amber-700 dark:text-amber-300',
  },
  approved: {
    label: '人工放行',
    className:
      'border-emerald-500/35 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300',
  },
  auto_approved: {
    label: '自动放行',
    className:
      'border-sky-500/35 bg-sky-500/10 text-sky-700 dark:text-sky-300',
  },
  rejected: {
    label: '已驳回隐藏',
    className:
      'border-slate-400/35 bg-slate-500/10 text-slate-600 dark:text-slate-300',
  },
}

const TRIGGER_LABELS: Record<string, string> = {
  scheduled: '定时探测',
  manual: '手动测试',
  fallback: '兜底切换',
  review_retry: '换词换渠道复测',
}

function toModalSample(attempt: SVGReviewAttemptDTO): PandaArtworkSample {
  return {
    id: attempt.runUid,
    label: attempt.attemptNo >= 2 ? '第 2 次复测' : '第 1 次尝试',
    createdAt: attempt.createdAt,
    timeShort: formatDateTime(attempt.createdAt).slice(-8, -3),
    fullTime: formatDateTime(attempt.createdAt),
    model: attempt.model,
    passed: attempt.verdict === 'pass',
    score: attempt.totalScore,
    title: attempt.promptTitle || '动态 SVG 作品',
    subtitle: attempt.prompt || attempt.promptTitle || '',
    requiredProps: attempt.prompt || attempt.promptTitle || '',
    reasoningTokens: attempt.reasoningTokens,
    outputTokens: attempt.outputTokens,
    svgElementsCount: attempt.svgElementsCount,
    sanitizedSvg: attempt.sanitizedSvg,
    judgeUsed: attempt.judgeUsed,
    judgeModel: attempt.judgeModel,
    judgeReason: attempt.judgeReason,
    checks: attempt.checks ?? [],
  }
}

export function SvgReviewPanel({
  isLiveBackend,
  onFetchReviews,
  onDecideReview,
  onRejectGroup,
  onDeleteRun,
  onFetchRunArtwork,
  onUpdateReviewConfig,
  onCountsChange,
  onNotify,
}: SvgReviewPanelProps) {
  const [statusTab, setStatusTab] = useState<ReviewFilterTab>('pending_review')
  const [loading, setLoading] = useState(true)
  const [loadingMore, setLoadingMore] = useState(false)
  const [error, setError] = useState('')
  const [groups, setGroups] = useState<SVGReviewGroupDTO[]>([])
  const [hasMore, setHasMore] = useState(false)
  const [nextOffset, setNextOffset] = useState(0)
  const [counts, setCounts] = useState({
    pending: 0,
    approved: 0,
    rejected: 0,
    total: 0,
  })
  const [config, setConfig] = useState<SVGReviewConfigDTO>({
    reviewEnabled: true,
    autoApproveMinTokens: 2000,
    retryOnLowTokens: true,
    retryRequireManualReview: true,
  })
  const [configOpen, setConfigOpen] = useState(false)
  const [draftConfig, setDraftConfig] = useState<SVGReviewConfigDTO>({
    reviewEnabled: true,
    autoApproveMinTokens: 2000,
    retryOnLowTokens: true,
    retryRequireManualReview: true,
  })
  const [draftDirty, setDraftDirty] = useState(false)
  const draftDirtyRef = useRef(false)
  draftDirtyRef.current = draftDirty
  const [savingConfig, setSavingConfig] = useState(false)
  const [busyKey, setBusyKey] = useState<string | null>(null)
  const [confirmDeleteUid, setConfirmDeleteUid] = useState<string | null>(null)
  const [confirmRejectGroupId, setConfirmRejectGroupId] = useState<
    string | null
  >(null)
  const [expandedDiag, setExpandedDiag] = useState<
    Record<string, 'prompt' | 'checks' | 'raw' | null>
  >({})
  const [rawCache, setRawCache] = useState<Record<string, string>>({})
  const [rawLoadingMap, setRawLoadingMap] = useState<Record<string, boolean>>(
    {}
  )
  const [previewSample, setPreviewSample] =
    useState<PandaArtworkSample | null>(null)
  const listReqSeqRef = useRef(0)
  const listAbortRef = useRef<AbortController | null>(null)
  const rawAbortMapRef = useRef<Map<string, AbortController>>(new Map())
  const activeTabRef = useRef<ReviewFilterTab>(statusTab)
  activeTabRef.current = statusTab
  const mountedRef = useRef(true)

  const abortAllRawRequests = useCallback(() => {
    for (const ctrl of rawAbortMapRef.current.values()) {
      ctrl.abort()
    }
    rawAbortMapRef.current.clear()
    setRawLoadingMap({})
  }, [])

  const loadReviews = useCallback(
    async (tab: ReviewFilterTab, offset = 0, append = false) => {
      const seq = ++listReqSeqRef.current
      listAbortRef.current?.abort()
      const ctrl = new AbortController()
      listAbortRef.current = ctrl
      if (append) {
        setLoadingMore(true)
      } else {
        setLoading(true)
      }
      setError('')
      try {
        const res = await onFetchReviews(tab, offset, ctrl.signal)
        if (ctrl.signal.aborted || seq !== listReqSeqRef.current) return
        const incoming = res.groups ?? []
        if (append) {
          setGroups((prev) => {
            const seen = new Set(prev.map((g) => g.reviewGroupId))
            return [
              ...prev,
              ...incoming.filter((g) => !seen.has(g.reviewGroupId)),
            ]
          })
        } else {
          setGroups(incoming)
        }
        setHasMore(Boolean(res.pagination?.hasMore))
        setNextOffset(res.pagination?.nextOffset ?? offset + incoming.length)
        setCounts(
          res.counts ?? { pending: 0, approved: 0, rejected: 0, total: 0 }
        )
        if (res.config) {
          setConfig(res.config)
          if (!draftDirtyRef.current) {
            setDraftConfig(res.config)
          }
        }
        onCountsChange?.(res.counts?.pending ?? 0)
      } catch (err) {
        if (ctrl.signal.aborted || seq !== listReqSeqRef.current) return
        if (!append) {
          setGroups([])
          setHasMore(false)
          setNextOffset(0)
        }
        setError(
          err instanceof Error ? err.message : '加载 SVG 审核列表失败'
        )
      } finally {
        if (seq === listReqSeqRef.current && !ctrl.signal.aborted) {
          setLoading(false)
          setLoadingMore(false)
        }
      }
    },
    [onFetchReviews, onCountsChange]
  )

  useEffect(() => {
    abortAllRawRequests()
    setExpandedDiag({})
    setConfirmDeleteUid(null)
    setConfirmRejectGroupId(null)
    void loadReviews(statusTab, 0, false)
    return () => {
      listAbortRef.current?.abort()
    }
  }, [statusTab, loadReviews, abortAllRawRequests])

  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
      listAbortRef.current?.abort()
      abortAllRawRequests()
    }
  }, [abortAllRawRequests])

  const handleSaveConfig = async () => {
    const minTokens = Math.round(Number(draftConfig.autoApproveMinTokens) || 0)
    if (minTokens < 100 || minTokens > 100000) {
      onNotify('自动放行输出 Tokens 阈值需在 100 ~ 100000 之间')
      return
    }
    setSavingConfig(true)
    try {
      await onUpdateReviewConfig({
        reviewEnabled: draftConfig.reviewEnabled,
        autoApproveMinTokens: minTokens,
        retryOnLowTokens: draftConfig.retryOnLowTokens,
        retryRequireManualReview: draftConfig.retryRequireManualReview,
      })
      const saved = { ...draftConfig, autoApproveMinTokens: minTokens }
      setConfig(saved)
      setDraftConfig(saved)
      setDraftDirty(false)
      onNotify('SVG 审核与自动复测策略已保存')
    } catch (err) {
      onNotify(
        `保存审核策略失败：${err instanceof Error ? err.message : String(err)}`
      )
    } finally {
      setSavingConfig(false)
    }
  }

  const handleDecision = async (
    attempt: SVGReviewAttemptDTO,
    decision: 'approve' | 'reject',
    rejectSiblings: boolean
  ) => {
    const key = `${attempt.runUid}:${decision}`
    setBusyKey(key)
    try {
      await onDecideReview(attempt.runUid, {
        decision,
        expectedStatus: attempt.reviewStatus,
        rejectSiblings,
      })
      if (!mountedRef.current) return
      onNotify(
        decision === 'approve'
          ? '已放行该 SVG 作品，现已对外展示在创作样本室与时间线'
          : '已驳回隐藏该作品，不会对外展示'
      )
      await loadReviews(activeTabRef.current, 0, false)
    } catch (err) {
      if (!mountedRef.current) return
      onNotify(
        `审核操作失败：${err instanceof Error ? err.message : String(err)}`
      )
      // Reload current active tab on conflict/stale state so admin sees latest server status.
      await loadReviews(activeTabRef.current, 0, false)
    } finally {
      if (mountedRef.current) {
        setBusyKey(null)
      }
    }
  }

  const handleRejectGroup = async (groupId: string) => {
    setBusyKey(`group:${groupId}`)
    try {
      await onRejectGroup(groupId)
      if (!mountedRef.current) return
      setConfirmRejectGroupId(null)
      onNotify('已驳回隐藏该关联组的全部尝试')
      await loadReviews(activeTabRef.current, 0, false)
    } catch (err) {
      if (!mountedRef.current) return
      onNotify(
        `整组驳回失败：${err instanceof Error ? err.message : String(err)}`
      )
    } finally {
      if (mountedRef.current) {
        setBusyKey(null)
      }
    }
  }

  const handleDeleteAttempt = async (runUid: string) => {
    if (!onDeleteRun) return
    setBusyKey(`del:${runUid}`)
    try {
      await onDeleteRun(runUid)
      if (!mountedRef.current) return
      setConfirmDeleteUid(null)
      rawAbortMapRef.current.get(runUid)?.abort()
      rawAbortMapRef.current.delete(runUid)
      setRawCache((prev) => {
        if (!(runUid in prev)) return prev
        const next = { ...prev }
        delete next[runUid]
        return next
      })
      onNotify('已删除该条探测记录')
      await loadReviews(activeTabRef.current, 0, false)
    } catch (err) {
      if (!mountedRef.current) return
      onNotify(
        `删除失败：${err instanceof Error ? err.message : String(err)}`
      )
    } finally {
      if (mountedRef.current) {
        setBusyKey(null)
      }
    }
  }

  const toggleDiagTab = async (
    runUid: string,
    tab: 'prompt' | 'checks' | 'raw'
  ) => {
    const current = expandedDiag[runUid]
    if (current === tab) {
      setExpandedDiag((prev) => ({ ...prev, [runUid]: null }))
      return
    }
    setExpandedDiag((prev) => ({ ...prev, [runUid]: tab }))
    if (tab === 'raw' && !(runUid in rawCache) && onFetchRunArtwork) {
      rawAbortMapRef.current.get(runUid)?.abort()
      const ctrl = new AbortController()
      rawAbortMapRef.current.set(runUid, ctrl)
      setRawLoadingMap((prev) => ({ ...prev, [runUid]: true }))
      try {
        const res = await onFetchRunArtwork(runUid, ctrl.signal)
        if (ctrl.signal.aborted) return
        setRawCache((prev) => {
          const next = { ...prev, [runUid]: res?.rawOutput ?? '' }
          // L2: Cap in-memory raw output cache at 24 entries.
          const keys = Object.keys(next)
          if (keys.length > 24) {
            delete next[keys[0]]
          }
          return next
        })
      } catch (err) {
        if (ctrl.signal.aborted) return
        onNotify(
          `加载原始输出失败：${err instanceof Error ? err.message : String(err)}`
        )
      } finally {
        if (rawAbortMapRef.current.get(runUid) === ctrl) {
          rawAbortMapRef.current.delete(runUid)
          setRawLoadingMap((prev) => {
            const next = { ...prev }
            delete next[runUid]
            return next
          })
        }
      }
    }
  }

  const minTokensThreshold = config.autoApproveMinTokens || 2000

  return (
    <div className='space-y-4'>
      {/* 顶部摘要 + 策略折叠配置 */}
      <div className='bg-card-surface rounded-2xl border p-5 shadow-2xs'>
        <div className='flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between'>
          <div>
            <div className='flex flex-wrap items-center gap-2'>
              <ShieldCheck className='h-4 w-4 text-emerald-500' />
              <h2 className='text-base font-semibold tracking-tight'>
                SVG 创作审核台
              </h2>
              <span
                className={cn(
                  'rounded-full border px-2 py-0.5 text-[11px] font-medium',
                  config.reviewEnabled
                    ? 'border-emerald-500/30 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300'
                    : 'border-slate-300/60 bg-slate-500/10 text-slate-500'
                )}
              >
                {config.reviewEnabled
                  ? `放行门槛：output_tokens > ${minTokensThreshold}`
                  : '审核拦截已关闭（全部直出）'}
              </span>
            </div>
            <p className='text-muted-copy mt-1 text-xs leading-relaxed'>
              输出总 Tokens（<code className='font-mono'>output_tokens</code>
              ，含思考与 SVG 代码）高于{' '}
              <span className='text-foreground font-mono font-semibold'>
                {minTokensThreshold}
              </span>{' '}
              且核验通过的定时创作将自动放行；低于阈值或失败的作品会拦截在此，定时任务会自动换一条
              SVG 提示词并切换同组另一渠道复测 1 次，两次结果并排关联方便排查原因（后台手动测 SVG
              不自动换渠道重试，低 Token 同样进入审核）。
            </p>
          </div>

          <div className='flex shrink-0 items-center gap-2'>
            <button
              type='button'
              onClick={() => setConfigOpen((v) => !v)}
              className='hover:bg-muted-surface inline-flex items-center gap-1.5 rounded-xl border px-3 py-1.5 text-xs font-medium'
            >
              <Settings2 className='h-3.5 w-3.5' />
              审核策略
              {configOpen ? (
                <ChevronUp className='h-3.5 w-3.5' />
              ) : (
                <ChevronDown className='h-3.5 w-3.5' />
              )}
            </button>
            <button
              type='button'
              disabled={loading}
              onClick={() => void loadReviews(statusTab, 0, false)}
              className='hover:bg-muted-surface inline-flex items-center gap-1.5 rounded-xl border px-3 py-1.5 text-xs font-medium disabled:opacity-50'
            >
              <RefreshCw
                className={cn('h-3.5 w-3.5', loading && 'animate-spin')}
              />
              刷新
            </button>
          </div>
        </div>

        {configOpen && (
          <div className='bg-muted-surface/45 mt-4 grid gap-4 rounded-xl border p-4 text-xs sm:grid-cols-2 lg:grid-cols-4'>
            <label className='flex items-start gap-2.5'>
              <input
                type='checkbox'
                checked={draftConfig.reviewEnabled}
                onChange={(e) => {
                  setDraftDirty(true)
                  setDraftConfig((prev) => ({
                    ...prev,
                    reviewEnabled: e.target.checked,
                  }))
                }}
                className='mt-0.5 h-4 w-4 rounded accent-emerald-600'
              />
              <div>
                <div className='font-medium'>启用 SVG 审核拦截</div>
                <div className='text-muted-copy mt-0.5 text-[11px]'>
                  关闭后所有通过校验的 SVG 直接对外展示
                </div>
              </div>
            </label>

            <div>
              <label className='block font-medium'>
                自动放行输出 Tokens 阈值
              </label>
              <input
                type='number'
                min={100}
                max={100000}
                step={100}
                value={draftConfig.autoApproveMinTokens}
                onChange={(e) => {
                  setDraftDirty(true)
                  setDraftConfig((prev) => ({
                    ...prev,
                    autoApproveMinTokens: Number(e.target.value),
                  }))
                }}
                className='bg-card-surface mt-1 w-full rounded-lg border px-2.5 py-1.5 font-mono text-xs outline-none focus:border-emerald-500'
              />
              <div className='text-muted-copy mt-1 text-[10px]'>
                按 <code className='font-mono'>output_tokens</code> 判定（默认
                2000）
              </div>
            </div>

            <label className='flex items-start gap-2.5'>
              <input
                type='checkbox'
                checked={draftConfig.retryOnLowTokens}
                onChange={(e) => {
                  setDraftDirty(true)
                  setDraftConfig((prev) => ({
                    ...prev,
                    retryOnLowTokens: e.target.checked,
                  }))
                }}
                className='mt-0.5 h-4 w-4 rounded accent-emerald-600'
              />
              <div>
                <div className='font-medium'>定时低 Token 自动换词换渠道</div>
                <div className='text-muted-copy mt-0.5 text-[11px]'>
                  仅定时任务生效，最多复测 1 次；手动测 SVG 不自动重试
                </div>
              </div>
            </label>

            <div className='flex flex-col justify-between gap-2'>
              <label className='flex items-start gap-2.5'>
                <input
                  type='checkbox'
                  checked={draftConfig.retryRequireManualReview}
                  onChange={(e) => {
                    setDraftDirty(true)
                    setDraftConfig((prev) => ({
                      ...prev,
                      retryRequireManualReview: e.target.checked,
                    }))
                  }}
                  className='mt-0.5 h-4 w-4 rounded accent-emerald-600'
                />
                <div>
                  <div className='font-medium'>复测结果强制人工审核</div>
                  <div className='text-muted-copy mt-0.5 text-[11px]'>
                    第 2 次画完也留在待审队列供并排对比
                  </div>
                </div>
              </label>

              <button
                type='button'
                disabled={savingConfig}
                onClick={() => void handleSaveConfig()}
                className='self-end rounded-lg bg-emerald-600 px-3 py-1.5 text-xs font-medium text-white hover:bg-emerald-500 disabled:opacity-50'
              >
                {savingConfig ? '保存中...' : '保存策略'}
              </button>
            </div>
          </div>
        )}
      </div>

      {/* 状态切换条 */}
      <div className='flex flex-wrap items-center justify-between gap-3'>
        <div className='bg-muted-surface inline-flex gap-0.5 rounded-xl border p-1 text-xs'>
          {(
            [
              { id: 'pending_review', label: '待审核', count: counts.pending },
              { id: 'approved', label: '已放行', count: counts.approved },
              { id: 'rejected', label: '已驳回', count: counts.rejected },
              { id: 'all', label: '全部', count: counts.total },
            ] as { id: ReviewFilterTab; label: string; count: number }[]
          ).map((tab) => (
            <button
              key={tab.id}
              type='button'
              onClick={() => setStatusTab(tab.id)}
              className={cn(
                'inline-flex items-center gap-1.5 rounded-lg px-3 py-1.5 font-medium',
                statusTab === tab.id
                  ? 'bg-card-surface text-foreground shadow-xs ring-1 ring-slate-900/5 dark:ring-white/10'
                  : 'text-muted-copy hover:bg-white/75 hover:text-foreground dark:hover:bg-slate-800/80'
              )}
            >
              <span>{tab.label}</span>
              <span
                className={cn(
                  'rounded-full px-1.5 py-0.2 font-mono text-[10px] tabular-nums',
                  tab.id === 'pending_review' && tab.count > 0
                    ? 'bg-amber-500/20 text-amber-700 dark:text-amber-300'
                    : 'bg-slate-200/80 text-slate-600 dark:bg-slate-800 dark:text-slate-300'
                )}
              >
                {tab.count}
              </span>
            </button>
          ))}
        </div>

        {!isLiveBackend && (
          <span className='text-muted-copy text-[11px]'>
            当前为本地演示模式，连接真实后端后将展示实时 SVG 审核队列
          </span>
        )}
      </div>

      {error && (
        <div className='flex flex-wrap items-center justify-between gap-2 rounded-xl border border-rose-500/35 bg-rose-500/10 px-4 py-3 text-xs text-rose-700 dark:text-rose-300'>
          <span>{error}</span>
          <button
            type='button'
            disabled={loading}
            onClick={() => void loadReviews(activeTabRef.current, 0, false)}
            className='bg-card-surface hover:bg-muted-surface rounded-lg border px-2.5 py-1 text-[11px] font-medium text-rose-700 dark:text-rose-300'
          >
            重试
          </button>
        </div>
      )}

      {loading ? (
        <div className='bg-card-surface text-muted-copy flex items-center justify-center gap-2 rounded-2xl border py-14 text-xs'>
          <Loader2 className='h-4 w-4 animate-spin text-indigo-500' />
          <span>正在加载 SVG 审核队列...</span>
        </div>
      ) : groups.length === 0 ? (
        <div className='bg-card-surface text-muted-copy rounded-2xl border py-14 text-center text-xs'>
          {statusTab === 'pending_review'
            ? '当前没有待审核的 SVG 作品，所有达标作品均已放行。'
            : '当前筛选条件下暂无 SVG 审核记录。'}
        </div>
      ) : (
        <div className='space-y-4'>
          {groups.map((group) => {
            const isPaired = group.attempts.length >= 2
            const hasPending = group.attempts.some(
              (a) => a.reviewStatus === 'pending_review'
            )
            return (
              <div
                key={group.reviewGroupId}
                className='bg-card-surface overflow-hidden rounded-2xl border shadow-2xs'
              >
                {/* 关联组头部 */}
                <div className='bg-muted-surface/40 flex flex-wrap items-center justify-between gap-2 border-b px-5 py-3 text-xs'>
                  <div className='flex flex-wrap items-center gap-2'>
                    <span className='font-semibold'>
                      {group.groupName || `Group #${group.sub2GroupId}`}
                    </span>
                    <span className='bg-card-surface rounded border px-1.5 py-0.5 font-mono text-[11px]'>
                      {group.model}
                    </span>
                    {isPaired ? (
                      <span className='inline-flex items-center gap-1 rounded-full border border-indigo-500/30 bg-indigo-500/10 px-2 py-0.5 text-[11px] font-medium text-indigo-700 dark:text-indigo-300'>
                        <ArrowRightLeft className='h-3 w-3' />
                        双次关联对比（换词 + 换渠道复测）
                      </span>
                    ) : (
                      <span className='bg-card-surface text-muted-copy rounded-full border px-2 py-0.5 text-[11px]'>
                        单次记录
                      </span>
                    )}
                    <span className='text-muted-copy font-mono text-[11px]'>
                      {formatDateTime(group.updatedAt)}
                    </span>
                  </div>

                  {hasPending &&
                    (confirmRejectGroupId === group.reviewGroupId ? (
                      <div className='inline-flex items-center gap-1.5 rounded-lg border border-rose-500/40 bg-rose-500/10 px-2.5 py-1 text-[11px]'>
                        <span className='font-medium text-rose-700 dark:text-rose-300'>
                          确认全部驳回？
                        </span>
                        <button
                          type='button'
                          disabled={busyKey !== null}
                          onClick={() =>
                            void handleRejectGroup(group.reviewGroupId)
                          }
                          className='rounded bg-rose-600 px-2 py-0.5 font-medium text-white hover:bg-rose-500 disabled:opacity-50'
                        >
                          确认
                        </button>
                        <button
                          type='button'
                          onClick={() => setConfirmRejectGroupId(null)}
                          className='text-muted-copy hover:text-foreground px-1'
                        >
                          取消
                        </button>
                      </div>
                    ) : (
                      <button
                        type='button'
                        disabled={busyKey !== null}
                        onClick={() =>
                          setConfirmRejectGroupId(group.reviewGroupId)
                        }
                        className='text-muted-copy hover:border-rose-400/70 hover:bg-rose-50 hover:text-rose-700 dark:hover:bg-rose-500/15 dark:hover:text-rose-300 rounded-lg border px-2.5 py-1 text-[11px] font-medium transition-colors'
                      >
                        整组全部驳回
                      </button>
                    ))}
                </div>

                {/* 关联尝试并排对比主体 */}
                <div
                  className={cn(
                    'grid gap-4 p-4',
                    isPaired ? 'xl:grid-cols-2' : 'grid-cols-1'
                  )}
                >
                  {group.attempts.map((attempt) => {
                    const stMeta =
                      REVIEW_STATUS_META[attempt.reviewStatus] ??
                      REVIEW_STATUS_META.pending_review
                    const isLowTokens =
                      attempt.outputTokens <= minTokensThreshold
                    const isTruncated =
                      attempt.finishReason === 'length' ||
                      attempt.finishReason === 'max_output_tokens'
                    const diagTab = expandedDiag[attempt.runUid] ?? null
                    const cachedRaw = rawCache[attempt.runUid]
                    const isApproving =
                      busyKey === `${attempt.runUid}:approve`
                    const isRejecting =
                      busyKey === `${attempt.runUid}:reject`

                    return (
                      <div
                        key={attempt.runUid}
                        className={cn(
                          'flex flex-col gap-3 rounded-xl border p-4',
                          attempt.reviewStatus === 'approved' ||
                            attempt.reviewStatus === 'auto_approved'
                            ? 'border-emerald-500/35 bg-emerald-500/[0.02]'
                            : attempt.reviewStatus === 'rejected'
                              ? 'border-slate-300/60 opacity-80 dark:border-slate-700/70'
                              : 'border-amber-500/30 bg-amber-500/[0.02]'
                        )}
                      >
                        {/* 尝试头：轮次 + 触发来源 + 审核状态 */}
                        <div className='flex flex-wrap items-center justify-between gap-2'>
                          <div className='flex flex-wrap items-center gap-1.5'>
                            <span
                              className={cn(
                                'rounded-md px-2 py-0.5 text-[11px] font-semibold',
                                attempt.attemptNo >= 2
                                  ? 'bg-indigo-500/15 text-indigo-700 dark:text-indigo-300'
                                  : 'bg-slate-200/80 text-slate-700 dark:bg-slate-800 dark:text-slate-200'
                              )}
                            >
                              第 {attempt.attemptNo} 次
                              {attempt.attemptNo >= 2 ? ' · 复测' : ' · 首次'}
                            </span>
                            <span className='text-muted-copy rounded border px-1.5 py-0.5 text-[10px]'>
                              {TRIGGER_LABELS[attempt.triggerType ?? ''] ??
                                (attempt.triggerType || '定时探测')}
                            </span>
                            <StatusBadge status={attempt.verdict} />
                            <span
                              className={cn(
                                'rounded-full border px-2 py-0.5 text-[10px] font-medium',
                                stMeta.className
                              )}
                            >
                              {stMeta.label}
                            </span>
                          </div>
                          <span className='text-muted-copy font-mono text-[11px]'>
                            {formatDateTime(attempt.createdAt)}
                          </span>
                        </div>

                        {/* 渠道与提示词对比信息 */}
                        <div className='bg-muted-surface/55 grid gap-1.5 rounded-lg border px-3 py-2 text-xs sm:grid-cols-2'>
                          <div className='min-w-0'>
                            <span className='text-muted-copy text-[10px]'>
                              上游渠道
                            </span>
                            <div
                              className='truncate font-medium'
                              title={`${attempt.channelName} (#${attempt.sub2AccountId}) ${attempt.baseUrl}`}
                            >
                              {attempt.channelName}{' '}
                              <span className='text-muted-copy font-mono text-[11px]'>
                                #{attempt.sub2AccountId}
                              </span>
                            </div>
                          </div>
                          <div className='min-w-0'>
                            <span className='text-muted-copy text-[10px]'>
                              SVG 提示词
                            </span>
                            <div
                              className='truncate font-medium text-indigo-700 dark:text-indigo-300'
                              title={attempt.prompt || attempt.promptTitle}
                            >
                              {attempt.promptTitle || '未命名提示词'}
                              {attempt.promptId ? (
                                <span className='text-muted-copy ml-1 font-mono text-[10px]'>
                                  #{attempt.promptId}
                                </span>
                              ) : null}
                            </div>
                          </div>
                        </div>

                        {/* 核心 Token & 质量诊断胶囊 */}
                        <div className='flex flex-wrap items-center gap-1.5 text-[11px]'>
                          <span
                            className={cn(
                              'inline-flex items-center gap-1 rounded-md border px-2 py-0.5 font-mono font-semibold tabular-nums',
                              isLowTokens
                                ? 'border-rose-500/40 bg-rose-500/10 text-rose-700 dark:text-rose-300'
                                : 'border-emerald-500/35 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300'
                            )}
                            title={`output_tokens=${attempt.outputTokens}（放行阈值 > ${minTokensThreshold}）`}
                          >
                            输出 {attempt.outputTokens} tok
                          </span>
                          <span className='bg-muted-surface inline-flex items-center gap-1 rounded-md border px-2 py-0.5 font-mono tabular-nums'>
                            <Brain className='h-3 w-3 text-sky-500' />
                            思考 {attempt.reasoningTokens} tok
                          </span>
                          <span className='bg-muted-surface inline-flex items-center gap-1 rounded-md border px-2 py-0.5 font-mono tabular-nums'>
                            <Palette className='h-3 w-3 text-indigo-500' />
                            {attempt.svgElementsCount} 图元
                            {attempt.svgBytes > 0
                              ? ` · ${(attempt.svgBytes / 1024).toFixed(1)}KB`
                              : ''}
                          </span>
                          <span className='bg-muted-surface inline-flex items-center gap-1 rounded-md border px-2 py-0.5 font-mono tabular-nums'>
                            分 <ScorePill score={attempt.totalScore} />
                          </span>
                          {attempt.totalMs > 0 && (
                            <span className='bg-muted-surface text-muted-copy rounded-md border px-2 py-0.5 font-mono tabular-nums'>
                              {(attempt.totalMs / 1000).toFixed(1)}s
                            </span>
                          )}
                          {attempt.finishReason && (
                            <span
                              className={cn(
                                'rounded-md border px-2 py-0.5 font-mono',
                                isTruncated
                                  ? 'border-rose-500/40 bg-rose-500/10 font-semibold text-rose-700 dark:text-rose-300'
                                  : 'bg-muted-surface text-muted-copy'
                              )}
                            >
                              finish: {attempt.finishReason}
                              {isTruncated ? ' (截断)' : ''}
                            </span>
                          )}
                          {attempt.httpStatus > 0 &&
                            (attempt.httpStatus < 200 ||
                              attempt.httpStatus >= 300) && (
                              <span className='rounded-md bg-rose-500/15 px-2 py-0.5 font-mono font-semibold text-rose-700 dark:text-rose-300'>
                                HTTP {attempt.httpStatus}
                              </span>
                            )}
                        </div>

                        {/* 拦截/失败原因 + 红旗提示 */}
                        {(attempt.reviewReason ||
                          attempt.errorMessage ||
                          attempt.auditError ||
                          attempt.redFlags.length > 0) && (
                          <div className='rounded-lg border border-amber-500/30 bg-amber-500/[0.06] px-3 py-2 text-[11px] leading-relaxed'>
                            {attempt.reviewReason && (
                              <div className='font-medium text-amber-800 dark:text-amber-300'>
                                {attempt.reviewReason}
                              </div>
                            )}
                            {attempt.errorMessage && (
                              <div className='mt-1 font-mono text-rose-700 dark:text-rose-300'>
                                错误：{attempt.errorMessage}
                              </div>
                            )}
                            {attempt.auditError && (
                              <div className='mt-1 font-mono text-rose-700 dark:text-rose-300'>
                                XML 校验：{attempt.auditError}
                              </div>
                            )}
                            {attempt.redFlags.length > 0 && (
                              <div className='mt-1.5 flex flex-wrap gap-1'>
                                {attempt.redFlags.map((flag) => (
                                  <span
                                    key={flag}
                                    className='rounded bg-rose-500/15 px-1.5 py-0.5 font-mono text-[10px] text-rose-700 dark:text-rose-300'
                                  >
                                    {flag}
                                  </span>
                                ))}
                              </div>
                            )}
                          </div>
                        )}

                        {/* SVG 实景预览或无成品占位 */}
                        {attempt.hasArtwork && attempt.sanitizedSvg ? (
                          <div
                            role='button'
                            tabIndex={0}
                            onClick={() =>
                              setPreviewSample(toModalSample(attempt))
                            }
                            onKeyDown={(e) => {
                              if (e.key === 'Enter' || e.key === ' ') {
                                e.preventDefault()
                                setPreviewSample(toModalSample(attempt))
                              }
                            }}
                            className='group relative cursor-pointer overflow-hidden rounded-xl'
                            title='点击放大查看完整作品与 SVG 源码'
                          >
                            <PandaArtworkCanvas
                              title={attempt.promptTitle || '动态 SVG'}
                              subtitle={attempt.prompt || ''}
                              sanitizedSvg={attempt.sanitizedSvg}
                              interactive={false}
                            />
                            <span className='bg-slate-900/70 absolute right-3 bottom-3 inline-flex items-center gap-1 rounded-full px-2.5 py-1 text-[10px] font-medium text-white opacity-0 transition-opacity group-hover:opacity-100'>
                              <Eye className='h-3 w-3' />
                              放大查看
                            </span>
                          </div>
                        ) : (
                          <div className='bg-muted-surface/55 text-muted-copy flex aspect-[16/9] flex-col items-center justify-center gap-2 rounded-xl border border-dashed px-4 text-center text-xs'>
                            <AlertTriangle className='h-5 w-5 text-amber-500' />
                            <div className='font-medium'>
                              本次尝试未生成可渲染的有效 SVG 作品
                            </div>
                            <div className='text-[11px]'>
                              可展开下方「原始输出」排查截断、报错或空响应原因
                            </div>
                          </div>
                        )}

                        {/* 诊断折叠标签 */}
                        <div className='flex flex-wrap items-center gap-1.5 text-[11px]'>
                          <button
                            type='button'
                            onClick={() =>
                              void toggleDiagTab(attempt.runUid, 'prompt')
                            }
                            className={cn(
                              'inline-flex items-center gap-1 rounded-lg border px-2 py-1 font-medium',
                              diagTab === 'prompt'
                                ? 'border-indigo-400/70 bg-indigo-500/10 text-indigo-700 dark:text-indigo-300'
                                : 'hover:bg-muted-surface text-muted-copy'
                            )}
                          >
                            <FileText className='h-3 w-3' />
                            提示词
                          </button>
                          <button
                            type='button'
                            onClick={() =>
                              void toggleDiagTab(attempt.runUid, 'checks')
                            }
                            className={cn(
                              'inline-flex items-center gap-1 rounded-lg border px-2 py-1 font-medium',
                              diagTab === 'checks'
                                ? 'border-indigo-400/70 bg-indigo-500/10 text-indigo-700 dark:text-indigo-300'
                                : 'hover:bg-muted-surface text-muted-copy'
                            )}
                          >
                            <CheckCircle2 className='h-3 w-3' />
                            检查清单 ({attempt.checks.length})
                          </button>
                          {onFetchRunArtwork && (
                            <button
                              type='button'
                              onClick={() =>
                                void toggleDiagTab(attempt.runUid, 'raw')
                              }
                              className={cn(
                                'inline-flex items-center gap-1 rounded-lg border px-2 py-1 font-medium',
                                diagTab === 'raw'
                                  ? 'border-indigo-400/70 bg-indigo-500/10 text-indigo-700 dark:text-indigo-300'
                                  : 'hover:bg-muted-surface text-muted-copy'
                              )}
                            >
                              <Code2 className='h-3 w-3' />
                              原始输出
                            </button>
                          )}
                        </div>

                        {diagTab === 'prompt' && (
                          <pre className='bg-muted-surface/70 max-h-36 overflow-auto rounded-lg border p-2.5 font-mono text-[11px] whitespace-pre-wrap'>
                            {attempt.prompt || '(未记录提示词全文)'}
                          </pre>
                        )}
                        {diagTab === 'checks' && (
                          <div className='space-y-1.5'>
                            {attempt.checks.length === 0 ? (
                              <div className='text-muted-copy text-[11px]'>
                                无结构/裁判检查项记录
                              </div>
                            ) : (
                              attempt.checks.map((ck) => (
                                <div
                                  key={ck.label}
                                  className='bg-muted-surface/55 flex items-start gap-2 rounded-lg px-2.5 py-1.5 text-[11px]'
                                >
                                  {ck.passed ? (
                                    <CheckCircle2 className='mt-0.5 h-3.5 w-3.5 shrink-0 text-emerald-500' />
                                  ) : (
                                    <XCircle className='mt-0.5 h-3.5 w-3.5 shrink-0 text-rose-500' />
                                  )}
                                  <div>
                                    <div className='font-medium'>
                                      {ck.label}
                                    </div>
                                    <div className='text-muted-copy text-[10px]'>
                                      {ck.detail}
                                    </div>
                                  </div>
                                </div>
                              ))
                            )}
                          </div>
                        )}
                        {diagTab === 'raw' && (
                          <div className='bg-muted-surface/70 max-h-48 overflow-auto rounded-lg border p-2.5 font-mono text-[11px] whitespace-pre-wrap'>
                            {rawLoadingMap[attempt.runUid] ? (
                              <span className='text-muted-copy inline-flex items-center gap-1.5'>
                                <Loader2 className='h-3.5 w-3.5 animate-spin' />
                                正在加载完整原始输出...
                              </span>
                            ) : cachedRaw ? (
                              cachedRaw
                            ) : (
                              '(暂无原始输出记录)'
                            )}
                          </div>
                        )}

                        {/* 底部审核操作栏 */}
                        <div className='mt-auto flex flex-wrap items-center justify-between gap-2 border-t pt-3'>
                          <div className='flex flex-wrap items-center gap-1.5'>
                            {attempt.reviewStatus !== 'approved' &&
                              attempt.reviewStatus !== 'auto_approved' && (
                                <button
                                  type='button'
                                  disabled={
                                    !attempt.hasArtwork || busyKey !== null
                                  }
                                  title={
                                    attempt.hasArtwork
                                      ? isPaired
                                        ? '放行此版对外展示，并自动归档同组另一待审版本'
                                        : '放行此版对外展示'
                                      : '无有效 SVG 作品，无法对外放行'
                                  }
                                  onClick={() =>
                                    void handleDecision(
                                      attempt,
                                      'approve',
                                      true
                                    )
                                  }
                                  className='inline-flex items-center gap-1 rounded-lg bg-emerald-600 px-3 py-1.5 text-xs font-medium text-white hover:bg-emerald-500 disabled:opacity-45'
                                >
                                  {isApproving ? (
                                    <Loader2 className='h-3.5 w-3.5 animate-spin' />
                                  ) : (
                                    <CheckCircle2 className='h-3.5 w-3.5' />
                                  )}
                                  {isPaired ? '放行此版' : '通过并放出'}
                                </button>
                              )}

                            {attempt.reviewStatus !== 'rejected' && (
                              <button
                                type='button'
                                disabled={busyKey !== null}
                                onClick={() =>
                                  void handleDecision(attempt, 'reject', false)
                                }
                                className='hover:bg-muted-surface inline-flex items-center gap-1 rounded-lg border px-2.5 py-1.5 text-xs font-medium disabled:opacity-45'
                              >
                                {isRejecting ? (
                                  <Loader2 className='h-3.5 w-3.5 animate-spin' />
                                ) : (
                                  <XCircle className='h-3.5 w-3.5 text-amber-500' />
                                )}
                                {attempt.reviewStatus === 'approved' ||
                                attempt.reviewStatus === 'auto_approved'
                                  ? '撤回隐藏'
                                  : '驳回'}
                              </button>
                            )}
                          </div>

                          {onDeleteRun &&
                            (confirmDeleteUid === attempt.runUid ? (
                              <span className='inline-flex items-center gap-1 rounded border border-rose-500/40 bg-rose-500/10 px-2 py-1 text-[11px]'>
                                <button
                                  type='button'
                                  disabled={busyKey !== null}
                                  onClick={() =>
                                    void handleDeleteAttempt(attempt.runUid)
                                  }
                                  className='font-semibold text-rose-600 hover:underline dark:text-rose-400'
                                >
                                  确认删除
                                </button>
                                <button
                                  type='button'
                                  onClick={() => setConfirmDeleteUid(null)}
                                  className='text-muted-copy hover:text-foreground'
                                >
                                  取消
                                </button>
                              </span>
                            ) : (
                              <button
                                type='button'
                                disabled={busyKey !== null}
                                onClick={() =>
                                  setConfirmDeleteUid(attempt.runUid)
                                }
                                className='text-muted-copy hover:bg-rose-500/10 hover:text-rose-600 inline-flex items-center gap-1 rounded-lg px-2 py-1 text-[11px] transition-colors dark:hover:text-rose-400'
                              >
                                <Trash2 className='h-3.5 w-3.5' />
                                删除
                              </button>
                            ))}
                        </div>
                      </div>
                    )
                  })}
                </div>
              </div>
            )
          })}
          {hasMore && (
            <div className='flex justify-center pt-1'>
              <button
                type='button'
                disabled={loadingMore}
                onClick={() => void loadReviews(statusTab, nextOffset, true)}
                className='bg-card-surface hover:bg-muted-surface inline-flex items-center gap-1.5 rounded-xl border px-4 py-2 text-xs font-medium shadow-2xs disabled:opacity-50'
              >
                {loadingMore ? (
                  <Loader2 className='h-3.5 w-3.5 animate-spin text-indigo-500' />
                ) : null}
                {loadingMore ? '正在加载更多...' : '加载更多审核组'}
              </button>
            </div>
          )}
        </div>
      )}

      <PandaArtworkModal
        sample={previewSample}
        onClose={() => setPreviewSample(null)}
      />
    </div>
  )
}
