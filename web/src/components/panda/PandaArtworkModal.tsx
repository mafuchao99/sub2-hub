import {
  Brain,
  CheckCircle2,
  Code2,
  Eye,
  Sparkles,
  X,
  XCircle,
} from 'lucide-react'
import { useEffect, useState } from 'react'
import { cn } from '@/lib/utils'
import type { PandaArtworkSample } from '@/types/monitor'
import { PandaArtworkCanvas } from './PandaArtworkCanvas'

interface PandaArtworkModalProps {
  sample: PandaArtworkSample | null
  onClose: () => void
}

export function PandaArtworkModal({ sample, onClose }: PandaArtworkModalProps) {
  const [showCode, setShowCode] = useState(false)

  useEffect(() => {
    if (!sample) return
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') onClose()
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [sample, onClose])

  if (!sample) return null

  return (
    <div
      role='dialog'
      aria-modal='true'
      aria-label={`动态 SVG 作品预览 ${sample.title}`}
      className='fixed inset-0 z-50 flex items-center justify-center p-4'
    >
      <div
        className='fixed inset-0 bg-slate-950/60 backdrop-blur-[3px]'
        onClick={onClose}
      />

      <div className='bg-card-surface relative z-10 flex max-h-[90vh] w-full max-w-4xl flex-col overflow-hidden rounded-2xl border shadow-2xl'>
        <div className='flex items-start justify-between border-b px-5 py-4'>
          <div className='space-y-1'>
            <div className='flex flex-wrap items-center gap-2'>
              <h3 className='text-base font-semibold'>
                动态 SVG 创作完整作品 · {sample.title}
              </h3>
              <span className='rounded-full border border-emerald-500/30 bg-emerald-500/10 px-2 py-0.5 text-[11px] font-medium text-emerald-700 dark:text-emerald-400'>
                {sample.passed ? '核验通过' : '核验未通过'} · {sample.score} 分
              </span>
              {sample.judgeUsed && (
                <span className='inline-flex items-center gap-1 rounded-full border border-indigo-500/30 bg-indigo-500/10 px-2 py-0.5 text-[11px] font-medium text-indigo-700 dark:text-indigo-300'>
                  <Eye className='h-3 w-3' />
                  视觉裁判 {sample.judgeModel}
                </span>
              )}
            </div>
            <p className='text-muted-copy font-mono text-xs'>
              模型 {sample.model} · 生成于 {sample.fullTime} · 思考{' '}
              {sample.reasoningTokens} tokens · 输出 {sample.outputTokens} tokens ·{' '}
              {sample.svgElementsCount} 个矢量节点
            </p>
            {sample.requiredProps && (
              <p className='text-muted-copy text-xs'>
                本次防作弊随机命题：{sample.requiredProps}
              </p>
            )}
          </div>
          <button
            type='button'
            onClick={onClose}
            className='text-muted-copy hover:bg-muted-surface rounded-lg p-1.5'
            aria-label='关闭作品预览'
          >
            <X className='h-4 w-4' />
          </button>
        </div>

        <div className='flex-1 space-y-5 overflow-y-auto p-5'>
          <PandaArtworkCanvas
            themeKey={sample.themeKey}
            title={sample.title}
            subtitle={sample.subtitle}
            edition={sample.edition}
            sanitizedSvg={sample.sanitizedSvg}
            interactive
          />

          <div className='grid gap-4 md:grid-cols-2'>
            <div className='rounded-xl border p-4'>
              <div className='mb-3 flex items-center justify-between'>
                <div className='flex items-center gap-1.5 text-sm font-semibold'>
                  <Sparkles className='h-4 w-4 text-emerald-500' />
                  防降智结构与视觉裁判核验
                </div>
                <span className='text-muted-copy inline-flex items-center gap-1 text-xs'>
                  <Brain className='h-3.5 w-3.5 text-sky-500' />
                  {sample.reasoningTokens} 思考 tokens
                </span>
              </div>
              <div className='space-y-2.5'>
                {sample.checks.map((item) => (
                  <div
                    key={item.label}
                    className='bg-muted-surface/50 flex items-start gap-2 rounded-lg px-3 py-2 text-xs'
                  >
                    {item.passed ? (
                      <CheckCircle2 className='mt-0.5 h-3.5 w-3.5 shrink-0 text-emerald-500' />
                    ) : (
                      <XCircle className='mt-0.5 h-3.5 w-3.5 shrink-0 text-rose-500' />
                    )}
                    <div>
                      <div className='font-medium'>{item.label}</div>
                      <div className='text-muted-copy mt-0.5 text-[11px]'>
                        {item.detail}
                      </div>
                    </div>
                  </div>
                ))}
              </div>
            </div>

            <div className='flex flex-col rounded-xl border p-4'>
              <div className='mb-3 flex items-center justify-between'>
                <div className='flex items-center gap-1.5 text-sm font-semibold'>
                  <Code2 className='h-4 w-4 text-indigo-500' />
                  模型原生输出 SVG 摘要
                </div>
                <button
                  type='button'
                  onClick={() => setShowCode((s) => !s)}
                  className='hover:bg-muted-surface rounded-md border px-2 py-0.5 text-[11px] font-medium'
                >
                  {showCode ? '收起代码' : '展开源码片段'}
                </button>
              </div>
              <p className='text-muted-copy mb-3 text-xs leading-relaxed'>
                本测试直接由旗舰模型{' '}
                <code className='bg-muted-surface rounded px-1 py-0.5 font-mono'>
                  {sample.model}
                </code>{' '}
                按随机场景与配饰命题编写纯 SVG 代码；后端先做 XML/XSS
                清洗与复杂度校验，再通过 resvg 渲染为 PNG 交由独立视觉裁判验收，彻底防提示词劫持与静态图作弊。
              </p>
              <pre
                className={cn(
                  'bg-muted-surface/70 flex-1 overflow-auto rounded-lg border p-3 font-mono text-[11px] leading-relaxed',
                  showCode ? 'max-h-60' : 'max-h-36'
                )}
              >
                {sample.sanitizedSvg || sample.codeSnippet}
              </pre>
            </div>
          </div>
        </div>
      </div>
    </div>
  )
}
