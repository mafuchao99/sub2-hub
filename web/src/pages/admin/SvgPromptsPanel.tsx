import {
  AlertTriangle,
  ArrowDown,
  ArrowUp,
  Check,
  CheckSquare,
  ListOrdered,
  Pencil,
  Pin,
  Plus,
  Power,
  RotateCcw,
  Search,
  Shuffle,
  Sparkles,
  Square,
  Trash2,
  X,
} from 'lucide-react'
import { useMemo, useState } from 'react'
import { cn } from '@/lib/utils'
import type {
  SVGPromptItem,
  SVGPromptSelectionMode,
  SVGPromptsOverviewDTO,
} from '@/types/monitor'

interface SvgPromptsPanelProps {
  data: SVGPromptsOverviewDTO
  onCreatePrompt: (payload: {
    title?: string
    content: string
    enabled?: boolean
  }) => Promise<void>
  onUpdatePrompt: (
    id: number,
    payload: {
      title?: string
      content?: string
      enabled?: boolean
    }
  ) => Promise<void>
  onDeletePrompt: (id: number) => Promise<void>
  onUpdateConfig: (payload: {
    selectionMode?: SVGPromptSelectionMode
    selectedPromptIds?: number[]
    fixedPromptId?: number
    resetCursor?: boolean
  }) => Promise<void>
  onReorderPrompts: (ids: number[]) => Promise<void>
  onResetDefaults: () => Promise<void>
  onNotify: (msg: string) => void
}

const SELECTION_MODES: {
  id: SVGPromptSelectionMode
  label: string
  shortDesc: string
  icon: typeof Shuffle
  accent: string
}[] = [
  {
    id: 'random_all',
    label: '完全随机',
    shortDesc: '从全部已启用提示词中随机抽取 1 条',
    icon: Shuffle,
    accent: 'text-indigo-500',
  },
  {
    id: 'sequential',
    label: '顺序轮换',
    shortDesc: '按下方排列顺序依次循环执行',
    icon: ListOrdered,
    accent: 'text-sky-500',
  },
  {
    id: 'random_subset',
    label: '指定范围随机',
    shortDesc: '仅从勾选的指定提示词子池中随机抽取',
    icon: CheckSquare,
    accent: 'text-violet-500',
  },
  {
    id: 'fixed',
    label: '固定指定单条',
    shortDesc: '始终使用锁定的某一条提示词',
    icon: Pin,
    accent: 'text-emerald-500',
  },
]

export function SvgPromptsPanel({
  data,
  onCreatePrompt,
  onUpdatePrompt,
  onDeletePrompt,
  onUpdateConfig,
  onReorderPrompts,
  onResetDefaults,
  onNotify,
}: SvgPromptsPanelProps) {
  const { config, items } = data
  const [newTitle, setNewTitle] = useState('')
  const [newContent, setNewContent] = useState('')
  const [submitting, setSubmitting] = useState(false)
  const [busyKey, setBusyKey] = useState<string | null>(null)
  const [filterStatus, setFilterStatus] = useState<
    'all' | 'enabled' | 'disabled'
  >('all')
  const [searchQuery, setSearchQuery] = useState('')

  const [editingId, setEditingId] = useState<number | null>(null)
  const [editTitle, setEditTitle] = useState('')
  const [editContent, setEditContent] = useState('')
  const [confirmDeleteId, setConfirmDeleteId] = useState<number | null>(null)

  const enabledItems = useMemo(
    () => items.filter((item) => item.enabled),
    [items]
  )
  const disabledCount = items.length - enabledItems.length

  const selectedSet = useMemo(
    () => new Set(config.selectedPromptIds ?? []),
    [config.selectedPromptIds]
  )

  const enabledSelectedCount = useMemo(
    () => enabledItems.filter((item) => selectedSet.has(item.id)).length,
    [enabledItems, selectedSet]
  )

  const fixedItem = useMemo(
    () => items.find((item) => item.id === config.fixedPromptId) ?? null,
    [items, config.fixedPromptId]
  )

  const nextSequentialItem = useMemo(() => {
    if (enabledItems.length === 0) return null
    const idx =
      ((config.sequentialCursor % enabledItems.length) + enabledItems.length) %
      enabledItems.length
    return enabledItems[idx]
  }, [enabledItems, config.sequentialCursor])

  const filteredItems = useMemo(() => {
    const q = searchQuery.trim().toLowerCase()
    return items.filter((item) => {
      if (filterStatus === 'enabled' && !item.enabled) return false
      if (filterStatus === 'disabled' && item.enabled) return false
      if (
        q &&
        !item.content.toLowerCase().includes(q) &&
        !item.title.toLowerCase().includes(q)
      ) {
        return false
      }
      return true
    })
  }, [items, filterStatus, searchQuery])

  const runAction = async (key: string, fn: () => Promise<void>) => {
    setBusyKey(key)
    try {
      await fn()
    } catch (err) {
      onNotify(err instanceof Error ? err.message : '操作失败')
    } finally {
      setBusyKey(null)
    }
  }

  const handleAddPrompt = async () => {
    const content = newContent.trim()
    if (!content) return
    setSubmitting(true)
    try {
      await onCreatePrompt({
        title: newTitle.trim() || undefined,
        content,
        enabled: true,
      })
      setNewTitle('')
      setNewContent('')
      onNotify('已新增 SVG 提示词')
    } catch (err) {
      onNotify(err instanceof Error ? err.message : '新增提示词失败')
    } finally {
      setSubmitting(false)
    }
  }

  const handleModeChange = (mode: SVGPromptSelectionMode) => {
    if (mode === config.selectionMode) return
    const payload: {
      selectionMode: SVGPromptSelectionMode
      fixedPromptId?: number
      selectedPromptIds?: number[]
    } = { selectionMode: mode }
    if (mode === 'fixed' && (!config.fixedPromptId || !fixedItem) && enabledItems[0]) {
      payload.fixedPromptId = enabledItems[0].id
    }
    if (
      mode === 'random_subset' &&
      (config.selectedPromptIds ?? []).length === 0 &&
      enabledItems.length > 0
    ) {
      payload.selectedPromptIds = enabledItems.slice(0, 3).map((p) => p.id)
    }
    void runAction(`mode:${mode}`, async () => {
      await onUpdateConfig(payload)
      const label =
        SELECTION_MODES.find((m) => m.id === mode)?.label ?? mode
      onNotify(`抽取规则已切换为「${label}」`)
    })
  }

  const handleToggleSubsetMember = (id: number) => {
    const next = new Set(config.selectedPromptIds ?? [])
    if (next.has(id)) {
      next.delete(id)
    } else {
      next.add(id)
    }
    void runAction(`subset:${id}`, async () => {
      await onUpdateConfig({ selectedPromptIds: Array.from(next) })
    })
  }

  const handleSetFixed = (id: number) => {
    void runAction(`fixed:${id}`, async () => {
      await onUpdateConfig({ selectionMode: 'fixed', fixedPromptId: id })
      onNotify('已锁定为当前固定提示词')
    })
  }

  const handleStartEdit = (item: SVGPromptItem) => {
    setEditingId(item.id)
    setEditTitle(item.title)
    setEditContent(item.content)
    setConfirmDeleteId(null)
  }

  const handleSaveEdit = (id: number) => {
    const content = editContent.trim()
    if (!content) return
    void runAction(`edit:${id}`, async () => {
      await onUpdatePrompt(id, {
        title: editTitle.trim(),
        content,
      })
      setEditingId(null)
      onNotify('提示词已更新')
    })
  }

  const handleMove = (indexInAll: number, direction: -1 | 1) => {
    const targetIdx = indexInAll + direction
    if (targetIdx < 0 || targetIdx >= items.length) return
    const nextOrder = items.map((p) => p.id)
    const tmp = nextOrder[indexInAll]
    nextOrder[indexInAll] = nextOrder[targetIdx]
    nextOrder[targetIdx] = tmp
    void runAction(`move:${items[indexInAll].id}`, async () => {
      await onReorderPrompts(nextOrder)
    })
  }

  return (
    <div className='space-y-4'>
      {/* 顶部标题 + 抽取规则配置卡 */}
      <div className='bg-card-surface rounded-2xl border p-5 shadow-2xs space-y-4'>
        <div className='flex flex-col gap-3 sm:flex-row sm:items-start sm:justify-between'>
          <div>
            <div className='flex flex-wrap items-center gap-2'>
              <Sparkles className='h-4 w-4 text-indigo-500' />
              <h2 className='text-base font-semibold tracking-tight'>
                SVG 提示词库与抽取规则
              </h2>
              <span className='bg-muted-surface text-muted-copy rounded-full px-2.5 py-0.5 font-mono text-[11px]'>
                共 {items.length} 条 · 已启用 {enabledItems.length}
                {disabledCount > 0 ? ` · 已停用 ${disabledCount}` : ''}
              </span>
            </div>
            <p className='text-muted-copy mt-1 text-xs'>
              自由增删、编辑或停用提示词；系统在每次 SVG 创作探测时按下方规则直接发送原始提示词，不做多余干预。
            </p>
          </div>
          <button
            type='button'
            disabled={busyKey === 'reset'}
            onClick={() =>
              void runAction('reset', async () => {
                await onResetDefaults()
                onNotify('已补充恢复缺失的默认示例提示词')
              })
            }
            className='bg-card-surface text-muted-copy hover:text-foreground hover:bg-muted-surface inline-flex shrink-0 cursor-pointer items-center gap-1.5 rounded-xl border px-3 py-1.5 text-xs font-medium shadow-2xs transition active:scale-[0.98] disabled:opacity-50'
          >
            <RotateCcw className='h-3.5 w-3.5' />
            补充默认示例
          </button>
        </div>

        {/* 4 种抽取规则卡片 */}
        <div className='grid gap-2.5 sm:grid-cols-2 xl:grid-cols-4'>
          {SELECTION_MODES.map((m) => {
            const Icon = m.icon
            const active = config.selectionMode === m.id
            return (
              <button
                key={m.id}
                type='button'
                disabled={busyKey !== null}
                onClick={() => handleModeChange(m.id)}
                className={cn(
                  'group flex cursor-pointer flex-col items-start rounded-xl border p-3.5 text-left transition active:scale-[0.99]',
                  active
                    ? 'border-indigo-500/70 bg-indigo-500/[0.07] shadow-xs ring-1 ring-indigo-500/20'
                    : 'bg-surface/40 hover:bg-muted-surface/70 hover:border-slate-300 dark:hover:border-slate-600'
                )}
              >
                <div className='flex w-full items-center justify-between gap-2'>
                  <span className='inline-flex items-center gap-1.5 text-xs font-semibold'>
                    <Icon className={cn('h-4 w-4', m.accent)} />
                    {m.label}
                  </span>
                  {active && (
                    <span className='inline-flex items-center gap-0.5 rounded-full bg-indigo-500/15 px-2 py-0.5 text-[10px] font-semibold text-indigo-700 dark:text-indigo-300'>
                      <Check className='h-2.5 w-2.5' />
                      生效中
                    </span>
                  )}
                </div>
                <p className='text-muted-copy mt-1.5 text-[11px] leading-relaxed'>
                  {m.shortDesc}
                </p>
              </button>
            )
          })}
        </div>

        {/* 当前规则实时状态条 */}
        {enabledItems.length === 0 ? (
          <div className='flex items-center gap-2 rounded-xl border border-rose-500/35 bg-rose-500/10 px-3.5 py-2.5 text-xs text-rose-700 dark:text-rose-300'>
            <AlertTriangle className='h-4 w-4 shrink-0' />
            当前没有已启用的提示词，SVG 探测将被跳过（0 Token 消耗）。请新增或启用至少一条提示词。
          </div>
        ) : config.selectionMode === 'random_subset' ? (
          <div className='bg-muted-surface/60 flex flex-wrap items-center justify-between gap-2 rounded-xl border px-3.5 py-2.5 text-xs'>
            <div className='flex items-center gap-2'>
              <CheckSquare className='h-3.5 w-3.5 text-violet-500' />
              <span>
                已勾选随机子池：
                <strong className='mx-1 font-semibold'>
                  {enabledSelectedCount}
                </strong>
                条已启用提示词
              </span>
              {enabledSelectedCount === 0 && (
                <span className='text-amber-600 dark:text-amber-400'>
                  （未勾选任何已启用项，将临时回退为全部随机）
                </span>
              )}
            </div>
            <div className='flex items-center gap-1.5'>
              <button
                type='button'
                onClick={() =>
                  void runAction('subset:all', async () => {
                    await onUpdateConfig({
                      selectedPromptIds: enabledItems.map((p) => p.id),
                    })
                  })
                }
                className='bg-card-surface hover:bg-muted-surface cursor-pointer rounded-lg border px-2.5 py-1 text-[11px] font-medium transition'
              >
                全选已启用
              </button>
              <button
                type='button'
                onClick={() =>
                  void runAction('subset:clear', async () => {
                    await onUpdateConfig({ selectedPromptIds: [] })
                  })
                }
                className='bg-card-surface hover:bg-muted-surface cursor-pointer rounded-lg border px-2.5 py-1 text-[11px] font-medium transition'
              >
                清空勾选
              </button>
            </div>
          </div>
        ) : config.selectionMode === 'fixed' ? (
          <div className='bg-muted-surface/60 flex flex-wrap items-center justify-between gap-2 rounded-xl border px-3.5 py-2.5 text-xs'>
            <div className='flex min-w-0 items-center gap-2'>
              <Pin className='h-3.5 w-3.5 shrink-0 text-emerald-500' />
              {fixedItem && fixedItem.enabled ? (
                <span className='truncate'>
                  当前锁定提示词：
                  <strong className='font-semibold'>{fixedItem.content}</strong>
                </span>
              ) : (
                <span className='text-amber-600 dark:text-amber-400'>
                  {fixedItem
                    ? `已锁定的「${fixedItem.title}」当前处于停用状态，探测将回退至第一条已启用提示词；请在下方重新锁定或启用。`
                    : '尚未锁定具体提示词，请在下方列表中点击任意一条的「设为固定」。'}
                </span>
              )}
            </div>
          </div>
        ) : config.selectionMode === 'sequential' ? (
          <div className='bg-muted-surface/60 flex flex-wrap items-center justify-between gap-2 rounded-xl border px-3.5 py-2.5 text-xs'>
            <div className='flex min-w-0 items-center gap-2'>
              <ListOrdered className='h-3.5 w-3.5 shrink-0 text-sky-500' />
              <span className='truncate'>
                下一轮顺序将使用：
                <strong className='font-semibold'>
                  {nextSequentialItem?.content ?? '—'}
                </strong>
              </span>
            </div>
            <button
              type='button'
              onClick={() =>
                void runAction('cursor:reset', async () => {
                  await onUpdateConfig({ resetCursor: true })
                  onNotify('顺序轮换游标已重置到第 1 条')
                })
              }
              className='bg-card-surface hover:bg-muted-surface shrink-0 cursor-pointer rounded-lg border px-2.5 py-1 text-[11px] font-medium transition'
            >
              重置到第 1 条
            </button>
          </div>
        ) : (
          <div className='bg-muted-surface/60 flex items-center gap-2 rounded-xl border px-3.5 py-2.5 text-xs'>
            <Shuffle className='h-3.5 w-3.5 shrink-0 text-indigo-500' />
            <span className='text-muted-copy'>
              当前每次探测将从{' '}
              <strong className='text-foreground font-semibold'>
                {enabledItems.length} 条
              </strong>{' '}
              已启用提示词中均匀随机抽取 1 条发送。
            </span>
          </div>
        )}
      </div>

      {/* 快速新增提示词 */}
      <div className='bg-card-surface rounded-2xl border p-5 shadow-2xs'>
        <div className='mb-3 flex items-center justify-between'>
          <div className='flex items-center gap-2 text-sm font-semibold'>
            <Plus className='h-4 w-4 text-emerald-500' />
            新增自定义 SVG 提示词
          </div>
          <span className='text-muted-copy text-[11px]'>
            建议简短直接，越少限制越能检验真实智商
          </span>
        </div>
        <div className='grid gap-2.5 sm:grid-cols-12'>
          <input
            type='text'
            value={newTitle}
            onChange={(e) => setNewTitle(e.target.value)}
            placeholder='简短标题（可选，留空自动提取）'
            className='bg-surface rounded-xl border px-3 py-2 text-xs outline-none transition focus:border-indigo-500 sm:col-span-3'
          />
          <input
            type='text'
            value={newContent}
            onChange={(e) => setNewContent(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === 'Enter' && !e.shiftKey) {
                e.preventDefault()
                void handleAddPrompt()
              }
            }}
            placeholder='例如：用 SVG 画一只正在冲浪的柴犬。'
            className='bg-surface rounded-xl border px-3 py-2 text-xs outline-none transition focus:border-indigo-500 sm:col-span-7'
          />
          <button
            type='button'
            disabled={submitting || !newContent.trim()}
            onClick={() => void handleAddPrompt()}
            className='inline-flex cursor-pointer items-center justify-center gap-1.5 rounded-xl bg-indigo-600 px-4 py-2 text-xs font-medium text-white shadow-xs transition hover:bg-indigo-500 active:scale-[0.98] disabled:cursor-not-allowed disabled:opacity-50 sm:col-span-2'
          >
            <Plus className='h-3.5 w-3.5' />
            {submitting ? '添加中...' : '添加提示词'}
          </button>
        </div>
      </div>

      {/* 提示词列表 */}
      <div className='bg-card-surface overflow-hidden rounded-2xl border shadow-2xs'>
        <div className='flex flex-col gap-3 border-b px-5 py-3.5 sm:flex-row sm:items-center sm:justify-between'>
          <div className='bg-muted-surface inline-flex gap-0.5 self-start rounded-xl border p-1 text-xs'>
            {(
              [
                { id: 'all', label: `全部 (${items.length})` },
                { id: 'enabled', label: `已启用 (${enabledItems.length})` },
                { id: 'disabled', label: `已停用 (${disabledCount})` },
              ] as const
            ).map((tab) => (
              <button
                key={tab.id}
                type='button'
                onClick={() => setFilterStatus(tab.id)}
                className={cn(
                  'cursor-pointer rounded-lg px-2.5 py-1 font-medium transition',
                  filterStatus === tab.id
                    ? 'bg-card-surface text-foreground shadow-xs ring-1 ring-slate-900/5 dark:ring-white/10'
                    : 'text-muted-copy hover:bg-white/75 hover:text-foreground dark:hover:bg-slate-800/80'
                )}
              >
                {tab.label}
              </button>
            ))}
          </div>

          <div className='relative w-full sm:w-64'>
            <Search className='text-muted-copy pointer-events-none absolute top-1/2 left-3 h-3.5 w-3.5 -translate-y-1/2' />
            <input
              type='text'
              value={searchQuery}
              onChange={(e) => setSearchQuery(e.target.value)}
              placeholder='搜索提示词内容或标题...'
              className='bg-surface w-full rounded-xl border py-1.5 pr-3 pl-8 text-xs outline-none transition focus:border-indigo-500'
            />
          </div>
        </div>

        {filteredItems.length === 0 ? (
          <div className='text-muted-copy px-6 py-12 text-center text-xs'>
            {items.length === 0
              ? '提示词库目前为空，可在上方输入框新增自定义提示词，或点击右上角「补充默认示例」。'
              : '当前筛选条件下没有匹配的提示词。'}
          </div>
        ) : (
          <div className='divide-y'>
            {filteredItems.map((item) => {
              const indexInAll = items.findIndex((p) => p.id === item.id)
              const isSelectedSubset = selectedSet.has(item.id)
              const isFixedTarget = config.fixedPromptId === item.id
              const isNextSeq =
                config.selectionMode === 'sequential' &&
                nextSequentialItem?.id === item.id
              const isEditing = editingId === item.id
              const isConfirmingDel = confirmDeleteId === item.id

              return (
                <div
                  key={item.id}
                  className={cn(
                    'group flex flex-col gap-3 px-5 py-3.5 transition-colors sm:flex-row sm:items-center sm:justify-between',
                    !item.enabled && 'bg-muted-surface/35 opacity-75',
                    config.selectionMode === 'random_subset' &&
                      isSelectedSubset &&
                      item.enabled &&
                      'bg-violet-500/[0.04]',
                    config.selectionMode === 'fixed' &&
                      isFixedTarget &&
                      item.enabled &&
                      'bg-emerald-500/[0.04]',
                    isNextSeq && 'bg-sky-500/[0.04]',
                    item.enabled && 'hover:bg-muted-surface/40'
                  )}
                >
                  <div className='flex min-w-0 flex-1 items-start gap-3'>
                    {/* 左侧规则交互控件 */}
                    {config.selectionMode === 'random_subset' ? (
                      <button
                        type='button'
                        title={
                          isSelectedSubset
                            ? '从随机子池移除'
                            : '加入随机子池'
                        }
                        onClick={() => handleToggleSubsetMember(item.id)}
                        className={cn(
                          'mt-0.5 shrink-0 cursor-pointer rounded-md p-0.5 transition',
                          isSelectedSubset
                            ? 'text-violet-600 dark:text-violet-400'
                            : 'text-muted-copy hover:text-foreground'
                        )}
                      >
                        {isSelectedSubset ? (
                          <CheckSquare className='h-4 w-4' />
                        ) : (
                          <Square className='h-4 w-4' />
                        )}
                      </button>
                    ) : config.selectionMode === 'fixed' ? (
                      <button
                        type='button'
                        title='设为当前固定提示词'
                        onClick={() => handleSetFixed(item.id)}
                        className={cn(
                          'mt-0.5 inline-flex shrink-0 cursor-pointer items-center gap-1 rounded-lg border px-2 py-0.5 text-[11px] font-medium transition active:scale-[0.97]',
                          isFixedTarget
                            ? 'border-emerald-500/50 bg-emerald-500/15 text-emerald-700 dark:text-emerald-300'
                            : 'bg-card-surface text-muted-copy hover:border-emerald-400/70 hover:text-emerald-700 dark:hover:text-emerald-300'
                        )}
                      >
                        <Pin className='h-3 w-3' />
                        {isFixedTarget ? '当前固定' : '设为固定'}
                      </button>
                    ) : (
                      <span className='bg-muted-surface text-muted-copy mt-0.5 inline-flex h-5 min-w-7 shrink-0 items-center justify-center rounded-md px-1.5 font-mono text-[11px] font-medium'>
                        #{indexInAll + 1}
                      </span>
                    )}

                    {/* 中间内容或行内编辑 */}
                    {isEditing ? (
                      <div className='min-w-0 flex-1 space-y-2'>
                        <input
                          type='text'
                          value={editTitle}
                          onChange={(e) => setEditTitle(e.target.value)}
                          placeholder='简短标题（可选）'
                          className='bg-surface w-full rounded-lg border px-2.5 py-1.5 text-xs outline-none focus:border-indigo-500 sm:max-w-xs'
                        />
                        <textarea
                          rows={2}
                          value={editContent}
                          onChange={(e) => setEditContent(e.target.value)}
                          className='bg-surface w-full rounded-lg border px-2.5 py-1.5 text-xs outline-none focus:border-indigo-500'
                        />
                        <div className='flex items-center gap-2'>
                          <button
                            type='button'
                            disabled={!editContent.trim() || busyKey !== null}
                            onClick={() => handleSaveEdit(item.id)}
                            className='inline-flex cursor-pointer items-center gap-1 rounded-lg bg-indigo-600 px-3 py-1 text-[11px] font-medium text-white hover:bg-indigo-500 disabled:opacity-50'
                          >
                            <Check className='h-3 w-3' />
                            保存
                          </button>
                          <button
                            type='button'
                            onClick={() => setEditingId(null)}
                            className='hover:bg-muted-surface inline-flex cursor-pointer items-center gap-1 rounded-lg border px-2.5 py-1 text-[11px] font-medium'
                          >
                            <X className='h-3 w-3' />
                            取消
                          </button>
                        </div>
                      </div>
                    ) : (
                      <div className='min-w-0 flex-1'>
                        <div className='flex flex-wrap items-center gap-1.5'>
                          <span className='text-foreground text-[13px] font-medium leading-snug break-all'>
                            {item.content}
                          </span>
                        </div>
                        <div className='mt-1 flex flex-wrap items-center gap-1.5 text-[11px]'>
                          {item.title && item.title !== item.content && (
                            <span className='bg-muted-surface text-muted-copy rounded px-1.5 py-0.5'>
                              {item.title}
                            </span>
                          )}
                          <span
                            className={cn(
                              'rounded px-1.5 py-0.5 font-medium',
                              item.enabled
                                ? 'bg-emerald-500/10 text-emerald-700 dark:text-emerald-300'
                                : 'bg-slate-500/10 text-slate-500 dark:text-slate-400'
                            )}
                          >
                            {item.enabled ? '已启用' : '已停用'}
                          </span>
                          {isNextSeq && (
                            <span className='rounded bg-sky-500/15 px-1.5 py-0.5 font-medium text-sky-700 dark:text-sky-300'>
                              下一轮顺序执行
                            </span>
                          )}
                          {config.selectionMode === 'random_subset' &&
                            isSelectedSubset && (
                              <span className='rounded bg-violet-500/15 px-1.5 py-0.5 font-medium text-violet-700 dark:text-violet-300'>
                                在随机子池中
                              </span>
                            )}
                        </div>
                      </div>
                    )}
                  </div>

                  {/* 右侧操作按钮 */}
                  {!isEditing && (
                    <div className='flex shrink-0 flex-wrap items-center gap-1.5 self-end sm:self-center'>
                      {config.selectionMode === 'sequential' &&
                        filterStatus === 'all' &&
                        !searchQuery.trim() && (
                          <div className='mr-1 inline-flex items-center overflow-hidden rounded-lg border'>
                            <button
                              type='button'
                              title='上移一位'
                              disabled={indexInAll <= 0 || busyKey !== null}
                              onClick={() => handleMove(indexInAll, -1)}
                              className='bg-card-surface hover:bg-muted-surface cursor-pointer p-1.5 transition disabled:cursor-not-allowed disabled:opacity-35'
                            >
                              <ArrowUp className='h-3 w-3' />
                            </button>
                            <button
                              type='button'
                              title='下移一位'
                              disabled={
                                indexInAll >= items.length - 1 ||
                                busyKey !== null
                              }
                              onClick={() => handleMove(indexInAll, 1)}
                              className='bg-card-surface hover:bg-muted-surface cursor-pointer border-l p-1.5 transition disabled:cursor-not-allowed disabled:opacity-35'
                            >
                              <ArrowDown className='h-3 w-3' />
                            </button>
                          </div>
                        )}

                      <button
                        type='button'
                        disabled={busyKey !== null}
                        onClick={() =>
                          void runAction(`toggle:${item.id}`, async () => {
                            await onUpdatePrompt(item.id, {
                              enabled: !item.enabled,
                            })
                            onNotify(
                              item.enabled ? '已停用该提示词' : '已启用该提示词'
                            )
                          })
                        }
                        className={cn(
                          'inline-flex cursor-pointer items-center gap-1 rounded-lg border px-2.5 py-1 text-[11px] font-medium transition active:scale-[0.97]',
                          item.enabled
                            ? 'bg-card-surface text-muted-copy hover:border-amber-400/70 hover:bg-amber-50 hover:text-amber-700 dark:hover:bg-amber-500/15 dark:hover:text-amber-300'
                            : 'border-emerald-500/40 bg-emerald-500/10 text-emerald-700 hover:bg-emerald-500/20 dark:text-emerald-300'
                        )}
                      >
                        <Power className='h-3 w-3' />
                        {item.enabled ? '停用' : '启用'}
                      </button>

                      <button
                        type='button'
                        disabled={busyKey !== null}
                        onClick={() => handleStartEdit(item)}
                        className='bg-card-surface text-muted-copy hover:text-foreground hover:bg-muted-surface inline-flex cursor-pointer items-center gap-1 rounded-lg border px-2.5 py-1 text-[11px] font-medium transition active:scale-[0.97]'
                      >
                        <Pencil className='h-3 w-3' />
                        编辑
                      </button>

                      {isConfirmingDel ? (
                        <div className='inline-flex items-center gap-1'>
                          <button
                            type='button'
                            disabled={busyKey !== null}
                            onClick={() =>
                              void runAction(`del:${item.id}`, async () => {
                                await onDeletePrompt(item.id)
                                setConfirmDeleteId(null)
                                onNotify('已删除该提示词')
                              })
                            }
                            className='cursor-pointer rounded-lg bg-rose-600 px-2.5 py-1 text-[11px] font-medium text-white hover:bg-rose-500 active:scale-[0.97]'
                          >
                            确认删除
                          </button>
                          <button
                            type='button'
                            onClick={() => setConfirmDeleteId(null)}
                            className='hover:bg-muted-surface cursor-pointer rounded-lg border px-2 py-1 text-[11px]'
                          >
                            取消
                          </button>
                        </div>
                      ) : (
                        <button
                          type='button'
                          disabled={busyKey !== null}
                          onClick={() => setConfirmDeleteId(item.id)}
                          className='bg-card-surface text-muted-copy inline-flex cursor-pointer items-center gap-1 rounded-lg border px-2.5 py-1 text-[11px] font-medium transition hover:border-rose-400/70 hover:bg-rose-50 hover:text-rose-600 active:scale-[0.97] dark:hover:bg-rose-500/15 dark:hover:text-rose-400'
                        >
                          <Trash2 className='h-3 w-3' />
                          删除
                        </button>
                      )}
                    </div>
                  )}
                </div>
              )
            })}
          </div>
        )}
      </div>
    </div>
  )
}
