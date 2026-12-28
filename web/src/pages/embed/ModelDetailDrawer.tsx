import {
  Brain,
  Candy,
  CheckCircle2,
  Clock,
  Palette,
  ShieldCheck,
  X,
} from 'lucide-react'
import { useEffect } from 'react'
import {
  Area,
  AreaChart,
  CartesianGrid,
  ResponsiveContainer,
  Tooltip,
  XAxis,
  YAxis,
} from 'recharts'
import { ScorePill, StatusBadge } from '@/components/ui/status-badge'
import { cn, formatRelativeTime } from '@/lib/utils'
import type { PublicModelSummary } from '@/types/monitor'

interface ModelDetailDrawerProps {
  lineName: string
  model: PublicModelSummary | null
  onClose: () => void
}

const DIMENSION_ITEMS = [
  {
    key: 'meta' as const,
    label: '模型指纹与思考链完整度',
    weight: '糖果 35% · SVG 30%',
    desc: '响应模型版本一致性校验 + reasoning_tokens 满血基线核验',
    icon: Brain,
  },
  {
    key: 'logic' as const,
    label: '糖果答题（动态约束推理）',
    weight: '糖果总分 65%',
    desc: '多套模板 + 每次随机参数生成新题，Go 后端确定性算答案防缓存',
    icon: Candy,
  },
  {
    key: 'panda' as const,
    label: 'SVG 创作（随机动态 SVG + 视觉裁判）',
    weight: 'SVG 总分 70%',
    desc: '随机场景与配饰防关键词劫持，resvg 渲染 PNG 交独立视觉模型验收（结构 25% + 视觉 75%）',
    icon: Palette,
  },
]

export function ModelDetailDrawer({
  lineName,
  model,
  onClose,
}: ModelDetailDrawerProps) {
  useEffect(() => {
    if (!model) return
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') onClose()
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [model, onClose])

  if (!model) return null

  return (
    <div
      role='dialog'
      aria-modal='true'
      aria-label={`${model.model} 防降智核验明细`}
      className='fixed inset-0 z-50 flex justify-end'
    >
      <div
        className='fixed inset-0 bg-slate-950/45 backdrop-blur-[2px] transition-opacity'
        onClick={onClose}
      />

      <aside className='bg-card-surface relative z-10 flex h-full w-full max-w-xl flex-col border-l shadow-2xl'>
        <div className='flex items-start justify-between border-b px-5 py-4'>
          <div className='space-y-1'>
            <div className='flex items-center gap-2'>
              <h3 className='text-base font-semibold tracking-tight'>
                {model.model} · 防降智核验明细
              </h3>
              <StatusBadge status={model.status} />
            </div>
            <p className='text-muted-copy text-xs'>
              {lineName} ·{' '}
              {model.apiMode === 'responses'
                ? 'Responses API'
                : 'Chat Completions'}{' '}
              · reasoning: {model.reasoningEffort}
            </p>
          </div>
          <button
            type='button'
            onClick={onClose}
            className='text-muted-copy hover:bg-muted-surface rounded-lg p-1.5 transition-colors'
            aria-label='关闭详情'
          >
            <X className='h-4 w-4' />
          </button>
        </div>

        <div className='flex-1 space-y-5 overflow-y-auto px-5 py-5'>
          <div className='grid grid-cols-3 gap-3'>
            <div className='bg-muted-surface/70 rounded-xl border p-3'>
              <div className='text-muted-copy text-[11px]'>满血综合指数</div>
              <div className='mt-1 text-2xl font-bold'>
                <ScorePill score={model.score} />
                <span className='text-muted-copy ml-1 text-xs font-normal'>
                  / 100
                </span>
              </div>
            </div>
            <div className='bg-muted-surface/70 rounded-xl border p-3'>
              <div className='text-muted-copy text-[11px]'>思考链完整率</div>
              <div className='mt-1 text-2xl font-bold tabular-nums text-emerald-600 dark:text-emerald-400'>
                {model.reasoningIntegrityRate}%
              </div>
            </div>
            <div className='bg-muted-surface/70 rounded-xl border p-3'>
              <div className='text-muted-copy text-[11px]'>平均思考深度</div>
              <div className='mt-1 text-2xl font-bold tabular-nums'>
                {model.avgReasoningTokens}
                <span className='text-muted-copy ml-1 text-xs font-normal'>
                  tok
                </span>
              </div>
            </div>
          </div>

          {model.latestCandySample && (
            <div className='rounded-xl border p-4'>
              <div className='mb-2.5 flex items-center justify-between'>
                <div className='flex items-center gap-1.5 text-sm font-semibold'>
                  <Candy className='h-4 w-4 text-amber-500' />
                  最新动态糖果题实录
                  <span className='bg-muted-surface text-muted-copy rounded px-1.5 py-0.5 font-mono text-[11px] font-normal'>
                    {model.latestCandySample.seed}
                  </span>
                </div>
                <span
                  className={cn(
                    'inline-flex items-center gap-1 text-xs font-medium',
                    model.latestCandySample.passed
                      ? 'text-emerald-600 dark:text-emerald-400'
                      : 'text-amber-600 dark:text-amber-400'
                  )}
                >
                  <CheckCircle2 className='h-3.5 w-3.5' />
                  {model.latestCandySample.passed ? '确定性判分通过' : '本次未通过'}
                </span>
              </div>

              <pre className='bg-muted-surface/70 mb-3 whitespace-pre-wrap rounded-lg border p-3 text-xs leading-relaxed'>
                {model.latestCandySample.prompt}
              </pre>

              <div className='grid gap-2.5 sm:grid-cols-2'>
                <div className='rounded-lg border border-emerald-500/25 bg-emerald-500/5 p-2.5'>
                  <div className='mb-1 text-[11px] font-semibold text-emerald-700 dark:text-emerald-400'>
                    程序标准答案
                  </div>
                  <pre className='font-mono text-xs'>
                    {JSON.stringify(model.latestCandySample.expectedJson, null, 2)}
                  </pre>
                </div>
                <div className='rounded-lg border border-emerald-500/25 bg-emerald-500/5 p-2.5'>
                  <div className='mb-1 text-[11px] font-semibold text-emerald-700 dark:text-emerald-400'>
                    模型实际输出（思考 {model.latestCandySample.reasoningTokens} tok）
                  </div>
                  <pre className='font-mono text-xs'>
                    {JSON.stringify(model.latestCandySample.actualJson, null, 2)}
                  </pre>
                </div>
              </div>

              <p className='text-muted-copy mt-2.5 text-[11px] leading-relaxed'>
                {model.latestCandySample.note}
              </p>
            </div>
          )}

          <div className='rounded-xl border p-4'>
            <div className='mb-3 flex items-center justify-between'>
              <div>
                <h4 className='text-sm font-medium'>近 24 次满血指数走势</h4>
                <p className='text-muted-copy text-xs'>
                  基于糖果推理、SVG 创作与思考链综合加权
                </p>
              </div>
              <span className='text-muted-copy inline-flex items-center gap-1 text-xs'>
                <Clock className='h-3.5 w-3.5' />
                更新于 {formatRelativeTime(model.lastCheckedAt)}
              </span>
            </div>
            <div className='h-40 w-full'>
              <ResponsiveContainer width='100%' height='100%'>
                <AreaChart
                  data={model.qualityTrend24}
                  margin={{ top: 6, right: 8, left: -24, bottom: 0 }}
                >
                  <defs>
                    <linearGradient id='scoreGrad' x1='0' y1='0' x2='0' y2='1'>
                      <stop offset='5%' stopColor='#10b981' stopOpacity={0.32} />
                      <stop offset='95%' stopColor='#10b981' stopOpacity={0} />
                    </linearGradient>
                  </defs>
                  <CartesianGrid
                    strokeDasharray='3 3'
                    vertical={false}
                    stroke='rgba(148,163,184,0.2)'
                  />
                  <XAxis
                    dataKey='time'
                    tick={{ fontSize: 10, fill: '#94a3b8' }}
                    tickLine={false}
                    axisLine={false}
                    interval={4}
                  />
                  <YAxis
                    domain={[70, 100]}
                    tick={{ fontSize: 10, fill: '#94a3b8' }}
                    tickLine={false}
                    axisLine={false}
                  />
                  <Tooltip
                    contentStyle={{
                      backgroundColor: 'rgb(var(--card))',
                      borderColor: 'rgb(var(--border))',
                      borderRadius: '0.625rem',
                      fontSize: '12px',
                    }}
                    formatter={(val) => [`${val} 分`, '综合指数']}
                  />
                  <Area
                    type='monotone'
                    dataKey='score'
                    stroke='#10b981'
                    strokeWidth={2}
                    fill='url(#scoreGrad)'
                  />
                </AreaChart>
              </ResponsiveContainer>
            </div>
          </div>

          <div className='rounded-xl border p-4'>
            <div className='mb-3 flex items-center justify-between'>
              <h4 className='text-sm font-medium'>防降智核心能力拆解</h4>
              <span className='inline-flex items-center gap-1 text-[11px] text-emerald-600 dark:text-emerald-400'>
                <ShieldCheck className='h-3.5 w-3.5' />
                无探活干扰 · 纯智能评测
              </span>
            </div>
            <div className='space-y-3.5'>
              {DIMENSION_ITEMS.map((item) => {
                const Icon = item.icon
                const val = model.breakdown[item.key]
                const barClass =
                  val >= 90
                    ? 'bg-emerald-500'
                    : val >= 75
                      ? 'bg-amber-500'
                      : 'bg-rose-500'
                return (
                  <div key={item.key} className='space-y-1.5'>
                    <div className='flex items-center justify-between text-xs'>
                      <div className='flex items-center gap-1.5 font-medium'>
                        <Icon className='text-muted-copy h-3.5 w-3.5' />
                        <span>{item.label}</span>
                        <span className='bg-muted-surface text-muted-copy rounded px-1.5 py-0.5 text-[10px]'>
                          {item.weight}
                        </span>
                      </div>
                      <ScorePill score={val} />
                    </div>
                    <div className='bg-muted-surface h-1.5 w-full overflow-hidden rounded-full'>
                      <div
                        className={cn('h-full rounded-full transition-all', barClass)}
                        style={{ width: `${Math.min(100, val)}%` }}
                      />
                    </div>
                    <p className='text-muted-copy text-[11px]'>{item.desc}</p>
                  </div>
                )
              })}
            </div>
          </div>
        </div>
      </aside>
    </div>
  )
}
