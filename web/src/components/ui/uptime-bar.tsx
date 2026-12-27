import { useState } from 'react'
import { cn } from '@/lib/utils'
import type { TimelineBucket } from '@/types/monitor'

interface UptimeBarProps {
  buckets: TimelineBucket[]
  heightClass?: string
  showReasoning?: boolean
}

export function UptimeBar({
  buckets,
  heightClass = 'h-7',
  showReasoning = true,
}: UptimeBarProps) {
  const [hoveredIdx, setHoveredIdx] = useState<number | null>(null)
  const hovered = hoveredIdx !== null ? buckets[hoveredIdx] : null

  return (
    <div className='relative w-full select-none'>
      <div className={cn('flex w-full items-stretch gap-[2px]', heightClass)}>
        {buckets.map((bucket, idx) => {
          const barColor =
            bucket.verdict === 'pass'
              ? 'bg-emerald-500/85 hover:bg-emerald-400'
              : bucket.verdict === 'warn'
                ? 'bg-amber-400/90 hover:bg-amber-300'
                : bucket.verdict === 'degraded'
                  ? 'bg-rose-500/90 hover:bg-rose-400'
                  : 'bg-slate-400/70 hover:bg-slate-300'

          return (
            <button
              key={`${bucket.bucketLabel}-${idx}`}
              type='button'
              aria-label={`${bucket.bucketLabel} 得分 ${bucket.score}`}
              onMouseEnter={() => setHoveredIdx(idx)}
              onMouseLeave={() => setHoveredIdx(null)}
              onFocus={() => setHoveredIdx(idx)}
              onBlur={() => setHoveredIdx(null)}
              className={cn(
                'flex-1 rounded-[2px] transition-all duration-150 focus:outline-none',
                barColor,
                hoveredIdx === idx && 'scale-y-110 ring-1 ring-slate-900/30 dark:ring-white/50'
              )}
            />
          )
        })}
      </div>

      {hovered && hoveredIdx !== null && (
        <div
          className='bg-card-surface pointer-events-none absolute -top-2 z-30 w-52 -translate-y-full rounded-lg border p-2.5 text-xs shadow-lg'
          style={{
            left: `clamp(0px, calc(${((hoveredIdx + 0.5) / buckets.length) * 100}% - 104px), calc(100% - 208px))`,
          }}
        >
          <div className='mb-1 flex items-center justify-between font-medium'>
            <span>{hovered.bucketLabel}</span>
            <span
              className={cn(
                'tabular-nums',
                hovered.score >= 85
                  ? 'text-emerald-600 dark:text-emerald-400'
                  : hovered.score >= 65
                    ? 'text-amber-600 dark:text-amber-400'
                    : 'text-rose-600 dark:text-rose-400'
              )}
            >
              {hovered.score.toFixed(1)} 分
            </span>
          </div>
          <div className='text-muted-copy space-y-0.5 text-[11px]'>
            <div className='flex justify-between'>
              <span>探测通过率</span>
              <span className='tabular-nums'>{hovered.passRate}%</span>
            </div>
            <div className='flex justify-between'>
              <span>平均首字 TTFT</span>
              <span className='tabular-nums'>{hovered.avgTtftMs} ms</span>
            </div>
            {showReasoning && (
              <div className='flex justify-between'>
                <span>平均思考 Tokens</span>
                <span
                  className={cn(
                    'tabular-nums',
                    hovered.avgReasoningTokens === 0 && 'font-medium text-rose-500'
                  )}
                >
                  {hovered.avgReasoningTokens}
                </span>
              </div>
            )}
          </div>
        </div>
      )}
    </div>
  )
}
