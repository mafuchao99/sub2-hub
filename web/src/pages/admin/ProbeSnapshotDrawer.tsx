import {
  AlertTriangle,
  Brain,
  Candy,
  CheckCircle2,
  Palette,
  X,
  XCircle,
} from 'lucide-react'
import { ScorePill, StatusBadge } from '@/components/ui/status-badge'
import { cn, formatDateTime } from '@/lib/utils'
import type { ProbeRunRecord } from '@/types/monitor'

interface ProbeSnapshotDrawerProps {
  run: ProbeRunRecord | null
  onClose: () => void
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
  panda_svg_too_simple: '熊猫 SVG 矢量复杂度过低（疑似敷衍/降智）',
  panda_svg_xml_invalid: 'SVG XML 结构不合法',
  panda_svg_no_viewbox: '缺失 viewBox 坐标系声明',
  panda_visual_failed: '独立视觉裁判未通过（主体或随机配饰未命中）',
  panda_render_failed: 'resvg 矢量渲染失败',
  vision_judge_error: '独立视觉裁判调用异常',
}

export function ProbeSnapshotDrawer({ run, onClose }: ProbeSnapshotDrawerProps) {
  if (!run) return null

  const isPanda = run.suite === 'panda'
  const pandaSnap = (run as unknown as {
    pandaSnapshot?: {
      seed?: string
      sceneTitle?: string
      requiredProps?: string
      elementsCount?: number
      judgeUsed?: boolean
      judgeModel?: string
      judgeReason?: string
      note?: string
      checks?: { label: string; passed: boolean; detail: string }[]
    }
  }).pandaSnapshot

  return (
    <div className='fixed inset-0 z-50 flex justify-end'>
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
                {isPanda ? '熊猫创作' : '糖果答题'}
              </span>
            </div>
            <p className='text-muted-copy font-mono text-xs'>
              Group #{run.sub2GroupId} ({run.groupName}) · Account #
              {run.sub2AccountId} · {run.baseUrl}
            </p>
            <p className='text-muted-copy font-mono text-xs'>
              请求模型: {run.model} → 实际响应:{' '}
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
          <button
            type='button'
            onClick={onClose}
            className='text-muted-copy hover:bg-muted-surface rounded-lg p-1.5'
            aria-label='关闭快照'
          >
            <X className='h-4 w-4' />
          </button>
        </div>

        <div className='flex-1 space-y-5 overflow-y-auto px-5 py-5'>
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
              <div className='text-muted-copy text-[11px]'>响应 / 总耗时</div>
              <div className='mt-1 text-sm font-semibold tabular-nums'>
                {run.ttftMs}ms / {(run.totalMs / 1000).toFixed(2)}s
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

          {/* 熊猫 SVG + 视觉裁判快照 */}
          {isPanda && pandaSnap && (
            <div className='rounded-xl border p-4 space-y-3'>
              <div className='flex items-center justify-between'>
                <div className='flex items-center gap-2 text-sm font-semibold'>
                  <Palette className='h-4 w-4 text-indigo-500' />
                  熊猫动态 SVG 创作与视觉裁判快照
                  {pandaSnap.seed && (
                    <span className='bg-muted-surface text-muted-copy rounded px-1.5 py-0.5 font-mono text-[11px] font-normal'>
                      {pandaSnap.seed}
                    </span>
                  )}
                </div>
                <span className='text-muted-copy text-xs'>
                  {pandaSnap.judgeUsed
                    ? `裁判：${pandaSnap.judgeModel}`
                    : '仅结构核验'}
                </span>
              </div>

              {pandaSnap.requiredProps && (
                <div className='bg-muted-surface/60 rounded-lg border px-3 py-2 text-xs'>
                  <span className='text-muted-copy'>随机防作弊命题：</span>
                  <span className='font-medium'>{pandaSnap.requiredProps}</span>
                </div>
              )}

              {pandaSnap.checks && pandaSnap.checks.length > 0 && (
                <div className='space-y-2'>
                  {pandaSnap.checks.map((ck) => (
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

              {pandaSnap.note && (
                <p className='text-muted-copy text-xs'>{pandaSnap.note}</p>
              )}
            </div>
          )}
        </div>
      </aside>
    </div>
  )
}
