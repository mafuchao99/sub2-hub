import { cn } from '@/lib/utils'
import type { LineStatus, ProbeVerdict, UpstreamStatus } from '@/types/monitor'

interface StatusBadgeProps {
  status: LineStatus | UpstreamStatus | ProbeVerdict | 'isolated' | string
  size?: 'sm' | 'md'
  pulse?: boolean
}

const CONFIG: Record<string, { label: string; dot: string; pill: string }> = {
  healthy: {
    label: '满血正常',
    dot: 'bg-emerald-500',
    pill: 'bg-emerald-500/10 text-emerald-700 dark:text-emerald-400 border-emerald-500/25',
  },
  pass: {
    label: '校验通过',
    dot: 'bg-emerald-500',
    pill: 'bg-emerald-500/10 text-emerald-700 dark:text-emerald-400 border-emerald-500/25',
  },
  degraded: {
    label: '轻度波动',
    dot: 'bg-amber-500',
    pill: 'bg-amber-500/10 text-amber-700 dark:text-amber-400 border-amber-500/25',
  },
  warn: {
    label: '轻微波动',
    dot: 'bg-amber-500',
    pill: 'bg-amber-500/10 text-amber-700 dark:text-amber-400 border-amber-500/25',
  },
  suspected_degraded: {
    label: '疑似降智',
    dot: 'bg-rose-500',
    pill: 'bg-rose-500/10 text-rose-700 dark:text-rose-400 border-rose-500/30',
  },
  unhealthy: {
    label: '质量异常',
    dot: 'bg-rose-500',
    pill: 'bg-rose-500/10 text-rose-700 dark:text-rose-400 border-rose-500/30',
  },
  infra_error: {
    label: '网络/限流失败',
    dot: 'bg-slate-400',
    pill: 'bg-slate-500/10 text-slate-600 dark:text-slate-300 border-slate-500/25',
  },
  offline: {
    label: '离线不可用',
    dot: 'bg-slate-500',
    pill: 'bg-slate-500/15 text-slate-600 dark:text-slate-300 border-slate-500/30',
  },
  pending: {
    label: '待首次探测',
    dot: 'bg-sky-500',
    pill: 'bg-sky-500/10 text-sky-700 dark:text-sky-300 border-sky-500/25',
  },
  skipped: {
    label: '已过滤 · 不探测',
    dot: 'bg-slate-400',
    pill: 'bg-slate-500/10 text-slate-500 dark:text-slate-400 border-slate-500/20',
  },
  isolated: {
    label: '已排除出汇总',
    dot: 'bg-violet-500',
    pill: 'bg-violet-500/10 text-violet-700 dark:text-violet-300 border-violet-500/30',
  },
}

const FALLBACK_META = {
  label: '未知状态',
  dot: 'bg-slate-400',
  pill: 'bg-slate-500/10 text-slate-600 dark:text-slate-300 border-slate-500/25',
}

export function StatusBadge({
  status,
  size = 'sm',
  pulse = false,
}: StatusBadgeProps) {
  const item = CONFIG[status] ?? {
    ...FALLBACK_META,
    label: status || FALLBACK_META.label,
  }
  return (
    <span
      className={cn(
        'inline-flex items-center gap-1.5 rounded-full border font-medium whitespace-nowrap',
        size === 'sm' ? 'px-2 py-0.5 text-xs' : 'px-2.5 py-1 text-xs',
        item.pill
      )}
    >
      <span className='relative flex h-2 w-2'>
        {pulse && (
          <span
            className={cn(
              'absolute inline-flex h-full w-full animate-ping rounded-full opacity-75',
              item.dot
            )}
          />
        )}
        <span
          className={cn('relative inline-flex h-2 w-2 rounded-full', item.dot)}
        />
      </span>
      {item.label}
    </span>
  )
}

export function ScorePill({ score }: { score: number }) {
  const safe = Number.isFinite(score) ? score : 0
  const color =
    safe >= 90
      ? 'text-emerald-600 dark:text-emerald-400'
      : safe >= 75
        ? 'text-amber-600 dark:text-amber-400'
        : 'text-rose-600 dark:text-rose-400'
  return (
    <span className={cn('font-semibold tabular-nums', color)}>
      {safe.toFixed(1)}
    </span>
  )
}
