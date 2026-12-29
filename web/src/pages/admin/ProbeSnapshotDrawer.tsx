import {
  AlertTriangle,
  Brain,
  Candy,
  Check,
  CheckCircle2,
  Code2,
  Copy,
  FileText,
  Loader2,
  Palette,
  Trash2,
  X,
  XCircle,
} from 'lucide-react'
import { useEffect, useRef, useState } from 'react'
import { PandaArtworkCanvas } from '@/components/panda/PandaArtworkCanvas'
import { ScorePill, StatusBadge } from '@/components/ui/status-badge'
import { cn, formatDateTime } from '@/lib/utils'
import type { ProbeRunRecord, RunArtworkDTO } from '@/types/monitor'

interface ProbeSnapshotDrawerProps {
  run: ProbeRunRecord | null
  onClose: () => void
  onFetchArtwork?: (
    runUid: string,
    signal?: AbortSignal
  ) => Promise<RunArtworkDTO | null>
  onDeleteRun?: (runUid: string) => Promise<void>
}

const RED_FLAG_LABELS: Record<string, string> = {
  reasoning_tokens_zero: '思考 Token 为 0（疑似剥离思考链）',
  reasoning_tokens_low: '思考 Token 显著低于满血基线',
  model_mismatch: '响应模型指纹与请求不一致',
  model_missing: '上游未返回 response.model 字段',
  candy_logic_failed: '动态糖果约束推理题未通过',
  candy_json_invalid: '糖果题未返回严格整数 JSON',
  candy_extra_keys: '糖果题返回了预期之外的多余键',
  panda_svg_missing: '未输出完整闭合的 SVG 代码',
  panda_svg_too_simple: 'SVG 矢量复杂度过低（疑似敷衍/降智）',
  panda_svg_xml_invalid: 'SVG XML 结构不合法',
  panda_svg_no_viewbox: '缺失 viewBox 坐标系声明',
  panda_visual_failed: '独立视觉裁判未通过（主体或随机配饰未命中）',
  panda_render_failed: 'resvg 矢量渲染失败',
  vision_judge_error: '独立视觉裁判调用异常',
}

export function ProbeSnapshotDrawer({
  run,
  onClose,
  onFetchArtwork,
  onDeleteRun,
}: ProbeSnapshotDrawerProps) {
  const [artwork, setArtwork] = useState<RunArtworkDTO | null>(null)
  const [artworkLoading, setArtworkLoading] = useState(false)
  const [artworkError, setArtworkError] = useState('')
  const [showSvgCode, setShowSvgCode] = useState(false)
  const [showRawOutput, setShowRawOutput] = useState(false)
  const [showPrompt, setShowPrompt] = useState(false)
  const [copiedRaw, setCopiedRaw] = useState(false)
  const [confirmDelete, setConfirmDelete] = useState(false)
  const [deleting, setDeleting] = useState(false)
  const artworkCacheRef = useRef<Map<string, RunArtworkDTO>>(new Map())

  useEffect(() => {
    setArtworkError('')
    setShowSvgCode(false)
    setShowRawOutput(false)
    setShowPrompt(false)
    setCopiedRaw(false)
    setConfirmDelete(false)
    setDeleting(false)
    if (!run || run.suite !== 'panda' || !onFetchArtwork) {
      setArtwork(null)
      setArtworkLoading(false)
      return
    }
    if (run.hasArtwork === false) {
      setArtwork(null)
      setArtworkLoading(false)
      return
    }

    const cached = artworkCacheRef.current.get(run.id)
    if (cached) {
      setArtwork(cached)
      setArtworkLoading(false)
      return
    }

    setArtwork(null)
    const controller = new AbortController()
    setArtworkLoading(true)
    onFetchArtwork(run.id, controller.signal)
      .then((res) => {
        if (!controller.signal.aborted) {
          if (res) {
            // P2-08: Cap in-memory artwork cache at 24 entries to prevent unbounded browser memory growth.
            const cache = artworkCacheRef.current
            if (cache.size >= 24) {
              const oldestKey = cache.keys().next().value
              if (oldestKey !== undefined) cache.delete(oldestKey)
            }
            cache.set(run.id, res)
          }
          setArtwork(res)
        }
      })
      .catch((err) => {
        if (!controller.signal.aborted) {
          setArtworkError(
            err instanceof Error ? err.message : '加载 SVG 作品失败'
          )
        }
      })
      .finally(() => {
        if (!controller.signal.aborted) {
          setArtworkLoading(false)
        }
      })

    return () => {
      controller.abort()
    }
  }, [run?.id, run?.suite, run?.hasArtwork, onFetchArtwork])

  useEffect(() => {
    if (!run) return
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') onClose()
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [run, onClose])

  if (!run) return null

  const isPanda = run.suite === 'panda'
  const pandaSnap = run.pandaSnapshot

  return (
    <div
      role='dialog'
      aria-modal='true'
      aria-label={`探测快照 ${run.channelName}`}
      className='fixed inset-0 z-50 flex justify-end'
    >
      <div
        className='fixed inset-0 bg-slate-950/50 backdrop-blur-[2px]'
        onClick={onClose}
      />

      <aside className='bg-card-surface relative z-10 flex h-full w-full max-w-2xl flex-col border-l shadow-2xl'>
        <div className='flex items-start justify-between border-b px-5 py-4'>
          <div className='space-y-1'>
            <div className='flex flex-wrap items-center gap-2'>
              <h3 className='text-base font-semibold'>
                点对点探测快照 · {run.channelName}
              </h3>
              <StatusBadge status={run.verdict} />
              <span className='bg-muted-surface text-muted-copy rounded px-1.5 py-0.5 font-mono text-[10px]'>
                {isPanda ? 'SVG 创作' : '糖果答题'}
              </span>
              {run.httpStatus > 0 && (
                <span
                  className={cn(
                    'rounded px-1.5 py-0.5 font-mono text-[10px] font-medium',
                    run.httpStatus >= 200 && run.httpStatus < 300
                      ? 'bg-emerald-500/10 text-emerald-700 dark:text-emerald-300'
                      : 'bg-rose-500/15 text-rose-700 dark:text-rose-300'
                  )}
                >
                  HTTP {run.httpStatus}
                </span>
              )}
            </div>
            <p className='text-muted-copy font-mono text-xs'>
              Group #{run.sub2GroupId} ({run.groupName}) · Account #
              {run.sub2AccountId} · {run.baseUrl}
            </p>
            <p className='text-muted-copy font-mono text-xs'>
              请求模型: {run.model}
              {run.effectiveModel && run.effectiveModel !== run.model
                ? ` (映射: ${run.effectiveModel})`
                : ''}{' '}
              → 实际响应:{' '}
              <span
                className={cn(
                  run.redFlags.includes('model_mismatch') &&
                    'font-semibold text-rose-500'
                )}
              >
                {run.responseModel || '(未返回)'}
              </span>{' '}
              · {formatDateTime(run.createdAt)}
            </p>
          </div>
          <div className='flex shrink-0 items-center gap-1.5'>
            {onDeleteRun &&
              (confirmDelete ? (
                <div className='flex items-center gap-1 rounded-lg border border-rose-500/40 bg-rose-500/10 px-2 py-1 text-[11px]'>
                  <button
                    type='button'
                    disabled={deleting}
                    onClick={async () => {
                      setDeleting(true)
                      try {
                        await onDeleteRun(run.id)
                        onClose()
                      } catch {
                        // parent toast reports the error; keep drawer open
                      } finally {
                        setDeleting(false)
                        setConfirmDelete(false)
                      }
                    }}
                    className='font-semibold text-rose-600 hover:underline disabled:opacity-50 dark:text-rose-400'
                  >
                    {deleting ? '删除中...' : '确认删除'}
                  </button>
                  <span className='text-muted-copy'>/</span>
                  <button
                    type='button'
                    disabled={deleting}
                    onClick={() => setConfirmDelete(false)}
                    className='text-muted-copy hover:text-foreground'
                  >
                    取消
                  </button>
                </div>
              ) : (
                <button
                  type='button'
                  onClick={() => setConfirmDelete(true)}
                  className='text-muted-copy hover:bg-rose-500/10 hover:text-rose-600 inline-flex items-center gap-1 rounded-lg border px-2 py-1 text-[11px] font-medium transition-colors dark:hover:text-rose-400'
                  title='删除此条探测记录（同时移除时间线与样本室展示）'
                >
                  <Trash2 className='h-3.5 w-3.5' />
                  删除
                </button>
              ))}
            <button
              type='button'
              onClick={onClose}
              className='text-muted-copy hover:bg-muted-surface rounded-lg p-1.5'
              aria-label='关闭快照'
            >
              <X className='h-4 w-4' />
            </button>
          </div>
        </div>

        <div className='flex-1 space-y-5 overflow-y-auto px-5 py-5'>
          {(run.errorMessage || run.verdict === 'infra_error') && (
            <div className='rounded-xl border border-amber-500/40 bg-amber-500/10 p-3.5'>
              <div className='flex flex-wrap items-center justify-between gap-2 text-xs font-semibold text-amber-800 dark:text-amber-300'>
                <span className='inline-flex items-center gap-2'>
                  <AlertTriangle className='h-4 w-4 shrink-0' />
                  上游请求 / 执行故障详情
                </span>
                {run.httpStatus > 0 && (
                  <span className='rounded border border-amber-500/35 bg-amber-500/15 px-1.5 py-0.5 font-mono text-[11px]'>
                    HTTP {run.httpStatus}
                  </span>
                )}
              </div>
              <pre className='mt-2 whitespace-pre-wrap break-all rounded-lg border border-amber-500/25 bg-black/5 p-2.5 font-mono text-[11px] leading-relaxed text-amber-900 dark:bg-black/25 dark:text-amber-200'>
                {run.errorMessage || '上游请求失败（未返回详细错误信息）'}
              </pre>
            </div>
          )}

          {run.redFlags.length > 0 && (
            <div className='rounded-xl border border-rose-500/35 bg-rose-500/10 p-3.5'>
              <div className='flex items-center gap-2 text-xs font-semibold text-rose-700 dark:text-rose-400'>
                <AlertTriangle className='h-4 w-4 shrink-0' />
                触发 {run.redFlags.length} 项防降智告警
              </div>
              <div className='mt-2 flex flex-wrap gap-1.5'>
                {run.redFlags.map((flag) => (
                  <span
                    key={flag}
                    className='rounded-md border border-rose-500/30 bg-rose-500/15 px-2 py-0.5 text-[11px] font-medium text-rose-700 dark:text-rose-300'
                  >
                    {RED_FLAG_LABELS[flag] ?? flag}
                  </span>
                ))}
              </div>
            </div>
          )}

          <div className='grid grid-cols-2 gap-3 sm:grid-cols-4'>
            <div className='bg-muted-surface/60 rounded-xl border p-3'>
              <div className='text-muted-copy text-[11px]'>综合得分</div>
              <div className='mt-1 text-xl font-bold'>
                <ScorePill score={run.totalScore} />
              </div>
            </div>
            <div className='bg-muted-surface/60 rounded-xl border p-3'>
              <div className='text-muted-copy flex items-center gap-1 text-[11px]'>
                <Brain className='h-3 w-3' />
                思考 Tokens
              </div>
              <div
                className={cn(
                  'mt-1 text-xl font-bold tabular-nums',
                  run.reasoningTokens === 0
                    ? 'text-rose-500'
                    : 'text-emerald-600 dark:text-emerald-400'
                )}
              >
                {run.reasoningTokens}
              </div>
            </div>
            <div className='bg-muted-surface/60 rounded-xl border p-3'>
              <div className='text-muted-copy text-[11px]'>
                首包 / 首字 / 总耗时
              </div>
              <div className='mt-1 text-sm font-semibold tabular-nums'>
                {run.ttftMs > 0 ? `${run.ttftMs}ms` : '--'} /{' '}
                {run.firstTokenMs && run.firstTokenMs > 0
                  ? `${run.firstTokenMs}ms`
                  : '--'}{' '}
                / {(run.totalMs / 1000).toFixed(2)}s
              </div>
            </div>
            <div className='bg-muted-surface/60 rounded-xl border p-3'>
              <div className='text-muted-copy text-[11px]'>Token 消耗</div>
              <div className='mt-1 text-sm font-semibold tabular-nums'>
                {run.inputTokens} in / {run.outputTokens} out
              </div>
            </div>
          </div>

          {/* 糖果答题快照 */}
          {!isPanda && run.candySnapshot && (
            <div className='rounded-xl border p-4'>
              <div className='mb-2.5 flex items-center justify-between'>
                <div className='flex items-center gap-2 text-sm font-semibold'>
                  <Candy className='h-4 w-4 text-amber-500' />
                  动态参数化「糖果约束推理题」
                  <span className='bg-muted-surface text-muted-copy rounded px-1.5 py-0.5 font-mono text-[11px] font-normal'>
                    {run.candySnapshot.seed}
                  </span>
                </div>
                {run.candySnapshot.matched ? (
                  <span className='inline-flex items-center gap-1 text-xs font-medium text-emerald-600 dark:text-emerald-400'>
                    <CheckCircle2 className='h-3.5 w-3.5' />
                    精确命中
                  </span>
                ) : (
                  <span className='inline-flex items-center gap-1 text-xs font-medium text-rose-600 dark:text-rose-400'>
                    <XCircle className='h-3.5 w-3.5' />
                    未通过
                  </span>
                )}
              </div>

              <pre className='bg-muted-surface/70 mb-3 whitespace-pre-wrap rounded-lg border p-3 text-xs leading-relaxed'>
                {run.candySnapshot.prompt}
              </pre>

              <div className='grid gap-3 sm:grid-cols-2'>
                <div className='rounded-lg border border-emerald-500/25 bg-emerald-500/5 p-3'>
                  <div className='mb-1 text-[11px] font-semibold text-emerald-700 dark:text-emerald-400'>
                    Go 本地算出标准答案
                  </div>
                  <pre className='font-mono text-xs'>
                    {JSON.stringify(run.candySnapshot.expectedJson, null, 2)}
                  </pre>
                </div>
                <div
                  className={cn(
                    'rounded-lg border p-3',
                    run.candySnapshot.matched
                      ? 'border-emerald-500/25 bg-emerald-500/5'
                      : 'border-rose-500/35 bg-rose-500/5'
                  )}
                >
                  <div
                    className={cn(
                      'mb-1 text-[11px] font-semibold',
                      run.candySnapshot.matched
                        ? 'text-emerald-700 dark:text-emerald-400'
                        : 'text-rose-700 dark:text-rose-400'
                    )}
                  >
                    上游模型实际输出
                  </div>
                  <pre className='font-mono text-xs'>
                    {JSON.stringify(run.candySnapshot.actualJson, null, 2)}
                  </pre>
                </div>
              </div>

              <p className='text-muted-copy mt-2.5 text-xs'>
                判分说明：{run.candySnapshot.note}
              </p>
            </div>
          )}

          {/* 动态 SVG + 视觉裁判快照 */}
          {isPanda && (
            <div className='rounded-xl border p-4 space-y-3.5'>
              <div className='flex items-center justify-between'>
                <div className='flex items-center gap-2 text-sm font-semibold'>
                  <Palette className='h-4 w-4 text-indigo-500' />
                  动态 SVG 创作与视觉裁判快照
                  {pandaSnap?.seed && (
                    <span className='bg-muted-surface text-muted-copy rounded px-1.5 py-0.5 font-mono text-[11px] font-normal'>
                      {pandaSnap.seed}
                    </span>
                  )}
                </div>
                <span className='text-muted-copy text-xs'>
                  {pandaSnap?.judgeUsed
                    ? `裁判：${pandaSnap.judgeModel}`
                    : '仅结构核验'}
                </span>
              </div>

              {artworkLoading ? (
                <div className='bg-muted-surface/40 text-muted-copy flex items-center justify-center gap-2 rounded-xl border py-10 text-xs'>
                  <Loader2 className='h-4 w-4 animate-spin text-indigo-500' />
                  正在加载安全清洗后的 SVG 作品画布...
                </div>
              ) : artwork?.sanitizedSvg ? (
                <div className='space-y-2.5'>
                  <PandaArtworkCanvas
                    title={artwork.title || pandaSnap?.sceneTitle || 'SVG 创作'}
                    subtitle={
                      artwork.subtitle || pandaSnap?.sceneSubtitle || ''
                    }
                    sanitizedSvg={artwork.sanitizedSvg}
                    interactive={false}
                  />
                  <div className='flex flex-wrap items-center justify-between gap-2 text-[11px]'>
                    <span className='text-muted-copy'>
                      矢量图元：{artwork.svgElementsCount} 个 · 隔离沙箱渲染（sandbox=&quot;&quot;）
                    </span>
                    <button
                      type='button'
                      onClick={() => setShowSvgCode((v) => !v)}
                      className='hover:bg-muted-surface inline-flex items-center gap-1 rounded-md border px-2 py-0.5 font-medium'
                    >
                      <Code2 className='h-3 w-3 text-indigo-500' />
                      {showSvgCode ? '收起清洗后 SVG' : '展开清洗后 SVG'}
                    </button>
                  </div>
                  {showSvgCode && (
                    <pre className='bg-muted-surface/70 max-h-56 overflow-auto rounded-lg border p-3 font-mono text-[11px] leading-relaxed'>
                      {artwork.sanitizedSvg}
                    </pre>
                  )}
                </div>
              ) : artworkError ? (
                <div className='rounded-lg border border-amber-500/30 bg-amber-500/5 px-3 py-2.5 text-xs text-amber-700 dark:text-amber-300'>
                  暂无法加载 SVG 作品：{artworkError}
                </div>
              ) : (
                <div className='bg-muted-surface/40 text-muted-copy rounded-lg border px-3 py-2.5 text-xs'>
                  本次创作未保存可渲染的 SVG 作品（可能因上游请求失败、XML 校验未通过或图元不足被拦截）。
                </div>
              )}

              {(artwork?.rawOutput || artwork?.prompt || artwork?.auditError) && (
                <div className='bg-muted-surface/35 space-y-2.5 rounded-lg border p-3'>
                  <div className='flex flex-wrap items-center justify-between gap-2 text-[11px]'>
                    <span className='text-muted-copy inline-flex items-center gap-1.5 font-medium'>
                      <FileText className='h-3.5 w-3.5 text-sky-500' />
                      完整留存原始记录
                      {artwork.finishReason && (
                        <span className='bg-muted-surface rounded px-1.5 py-0.5 font-mono text-[10px]'>
                          finish: {artwork.finishReason}
                        </span>
                      )}
                      {artwork.rawOutput && (
                        <span className='font-mono text-[10px]'>
                          {artwork.rawOutput.length} chars
                        </span>
                      )}
                    </span>
                    <div className='flex flex-wrap items-center gap-1.5'>
                      {artwork.prompt && (
                        <button
                          type='button'
                          onClick={() => setShowPrompt((v) => !v)}
                          className='hover:bg-muted-surface inline-flex items-center gap-1 rounded-md border px-2 py-0.5 font-medium'
                        >
                          {showPrompt ? '收起提示词' : '查看提示词'}
                        </button>
                      )}
                      {artwork.rawOutput && (
                        <>
                          <button
                            type='button'
                            onClick={() => setShowRawOutput((v) => !v)}
                            className='hover:bg-muted-surface inline-flex items-center gap-1 rounded-md border px-2 py-0.5 font-medium'
                          >
                            <Code2 className='h-3 w-3 text-sky-500' />
                            {showRawOutput ? '收起原始返回' : '展开原始返回'}
                          </button>
                          <button
                            type='button'
                            onClick={() => {
                              navigator.clipboard
                                ?.writeText(artwork.rawOutput || '')
                                .then(() => {
                                  setCopiedRaw(true)
                                  window.setTimeout(
                                    () => setCopiedRaw(false),
                                    1800
                                  )
                                })
                                .catch(() => {})
                            }}
                            className='hover:bg-muted-surface inline-flex items-center gap-1 rounded-md border px-2 py-0.5 font-medium'
                          >
                            {copiedRaw ? (
                              <>
                                <Check className='h-3 w-3 text-emerald-500' />
                                已复制
                              </>
                            ) : (
                              <>
                                <Copy className='h-3 w-3' />
                                复制原始输出
                              </>
                            )}
                          </button>
                        </>
                      )}
                    </div>
                  </div>
                  {artwork.auditError && (
                    <div className='rounded-md border border-amber-500/30 bg-amber-500/10 px-2.5 py-1.5 font-mono text-[11px] text-amber-800 dark:text-amber-300'>
                      解析 / 审计详情：{artwork.auditError}
                    </div>
                  )}
                  {showPrompt && artwork.prompt && (
                    <pre className='bg-muted-surface/70 max-h-48 overflow-auto whitespace-pre-wrap rounded-lg border p-2.5 font-mono text-[11px] leading-relaxed'>
                      {artwork.prompt}
                    </pre>
                  )}
                  {showRawOutput && artwork.rawOutput && (
                    <pre className='bg-muted-surface/70 max-h-64 overflow-auto rounded-lg border p-2.5 font-mono text-[11px] leading-relaxed'>
                      {artwork.rawOutput}
                    </pre>
                  )}
                </div>
              )}

              {(artwork?.requiredProps || pandaSnap?.requiredProps) && (
                <div className='bg-muted-surface/60 rounded-lg border px-3 py-2 text-xs'>
                  <span className='text-muted-copy'>随机防作弊命题：</span>
                  <span className='font-medium'>
                    {artwork?.requiredProps || pandaSnap?.requiredProps}
                  </span>
                </div>
              )}

              {((artwork?.checks && artwork.checks.length > 0) ||
                (pandaSnap?.checks && pandaSnap.checks.length > 0)) && (
                <div className='space-y-2'>
                  {(artwork?.checks?.length
                    ? artwork.checks
                    : (pandaSnap?.checks ?? [])
                  ).map((ck) => (
                    <div
                      key={ck.label}
                      className='bg-muted-surface/50 flex items-start gap-2 rounded-lg border px-3 py-2 text-xs'
                    >
                      {ck.passed ? (
                        <CheckCircle2 className='mt-0.5 h-3.5 w-3.5 shrink-0 text-emerald-500' />
                      ) : (
                        <XCircle className='mt-0.5 h-3.5 w-3.5 shrink-0 text-rose-500' />
                      )}
                      <div>
                        <div className='font-medium'>{ck.label}</div>
                        <div className='text-muted-copy mt-0.5 text-[11px]'>
                          {ck.detail}
                        </div>
                      </div>
                    </div>
                  ))}
                </div>
              )}

              {pandaSnap?.note && (
                <p className='text-muted-copy text-xs'>{pandaSnap.note}</p>
              )}
            </div>
          )}
        </div>
      </aside>
    </div>
  )
}
