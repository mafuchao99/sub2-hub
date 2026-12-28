import { Clock, Filter, Palette, Plus, Power, Settings2, Trash2, X } from 'lucide-react'
import { useEffect, useRef, useState } from 'react'
import { cn } from '@/lib/utils'
import type {
  ApiMode,
  CandyPacingMode,
  GroupProbeConfig,
  NewChannelPolicy,
  PandaSampleMode,
  ReasoningEffort,
  ScheduleMode,
  Sub2Group,
} from '@/types/monitor'

interface ProbeConfigModalProps {
  group: Sub2Group | null
  onClose: () => void
  onSave: (
    policyId: number,
    config: GroupProbeConfig,
    enabled?: boolean
  ) => Promise<void> | void
}

const MODEL_PRESETS = ['gpt-6.3-astra', '6.3astra', 'gpt-5.4', 'gpt-5.3-codex']
const PANDA_INTERVAL_PRESETS = [
  { mins: 60, label: '每 1 小时' },
  { mins: 120, label: '每 2 小时' },
  { mins: 240, label: '每 4 小时' },
  { mins: 360, label: '每 6 小时' },
]
const INTERVAL_PRESETS = [
  { mins: 15, label: '15 分钟' },
  { mins: 30, label: '30 分钟' },
  { mins: 60, label: '1 小时' },
  { mins: 120, label: '2 小时' },
  { mins: 360, label: '6 小时' },
]

export function formatScheduleSummary(
  cfg: GroupProbeConfig,
  enabled = true
): string {
  if (!enabled) {
    return '自动定时探测已暂停（仅手动）'
  }
  if (cfg.scheduleMode === 'interval') {
    return cfg.intervalMinutes >= 60 && cfg.intervalMinutes % 60 === 0
      ? `每 ${cfg.intervalMinutes / 60} 小时测 1 次`
      : `每 ${cfg.intervalMinutes} 分钟测 1 次`
  }
  if (cfg.scheduleMode === 'window') {
    return `${cfg.windowStart}–${cfg.windowEnd} 每 ${cfg.intervalMinutes} 分钟`
  }
  return `每日定时：${cfg.fixedTimes.join(' / ') || '未设置'}`
}

export function ProbeConfigModal({
  group,
  onClose,
  onSave,
}: ProbeConfigModalProps) {
  const [draft, setDraft] = useState<GroupProbeConfig | null>(null)
  const [groupEnabled, setGroupEnabled] = useState<boolean>(true)
  const [newTime, setNewTime] = useState('12:00')
  const [newKeyword, setNewKeyword] = useState('')
  const [saving, setSaving] = useState(false)
  const [saveError, setSaveError] = useState('')
  const activeGroupIdRef = useRef<number | null>(null)

  useEffect(() => {
    activeGroupIdRef.current = group?.id ?? null
    setSaveError('')
    setSaving(false)
    if (group) {
      setGroupEnabled(group.enabled ?? true)
      setDraft({
        ...group.probeConfig,
        pandaSampleMode: group.probeConfig.pandaSampleMode ?? 'rotate',
        fixedTimes: [...group.probeConfig.fixedTimes],
        filterRules: {
          ...group.probeConfig.filterRules,
          excludeKeywords: [...group.probeConfig.filterRules.excludeKeywords],
        },
      })
    } else {
      setDraft(null)
    }
  }, [group])

  useEffect(() => {
    if (!group) return
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && !saving) onClose()
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [group, saving, onClose])

  if (!group || !draft) return null

  const handleAddTime = () => {
    if (!newTime || draft.fixedTimes.includes(newTime)) return
    setDraft({
      ...draft,
      fixedTimes: [...draft.fixedTimes, newTime].sort(),
    })
  }

  const handleRemoveTime = (time: string) => {
    setDraft({
      ...draft,
      fixedTimes: draft.fixedTimes.filter((t) => t !== time),
    })
  }

  const handleAddKeyword = () => {
    const kw = newKeyword.trim()
    if (!kw || draft.filterRules.excludeKeywords.includes(kw)) return
    setDraft({
      ...draft,
      filterRules: {
        ...draft.filterRules,
        excludeKeywords: [...draft.filterRules.excludeKeywords, kw],
      },
    })
    setNewKeyword('')
  }

  const handleRemoveKeyword = (kw: string) => {
    setDraft({
      ...draft,
      filterRules: {
        ...draft.filterRules,
        excludeKeywords: draft.filterRules.excludeKeywords.filter(
          (item) => item !== kw
        ),
      },
    })
  }

  const handleSave = async () => {
    if (!draft.targetModel.trim() || saving) return
    const targetGroupId = group.id
    setSaving(true)
    setSaveError('')
    try {
      const initialEnabled = group.enabled ?? true
      const enabledOverride =
        groupEnabled !== initialEnabled ? groupEnabled : undefined
      await onSave(
        targetGroupId,
        {
          ...draft,
          targetModel: draft.targetModel.trim(),
          minReasoningTokens: Math.max(
            0,
            Math.min(1500, Math.round(Number(draft.minReasoningTokens) || 0))
          ),
          pandaSampleMode: draft.pandaSampleMode ?? 'rotate',
        },
        enabledOverride
      )
      if (activeGroupIdRef.current === targetGroupId) {
        onClose()
      }
    } catch (err) {
      if (activeGroupIdRef.current === targetGroupId) {
        setSaveError(
          err instanceof Error ? err.message : '保存分组策略失败，请检查输入项'
        )
      }
    } finally {
      if (activeGroupIdRef.current === targetGroupId) {
        setSaving(false)
      }
    }
  }

  return (
    <div
      role='dialog'
      aria-modal='true'
      aria-label={`分组探测策略 ${group.displayAlias}`}
      className='fixed inset-0 z-50 flex items-center justify-center p-4'
    >
      <div
        className='fixed inset-0 bg-slate-950/50 backdrop-blur-[2px]'
        onClick={() => {
          if (!saving) onClose()
        }}
      />

      <div className='bg-card-surface relative z-10 w-full max-w-xl overflow-hidden rounded-2xl border shadow-2xl'>
        <div className='flex items-start justify-between border-b px-5 py-4'>
          <div className='space-y-0.5'>
            <div className='flex items-center gap-2 text-sm font-semibold'>
              <Settings2 className='h-4 w-4 text-emerald-500' />
              分组探测策略与渠道过滤 · {group.displayAlias}
            </div>
            <p className='text-muted-copy font-mono text-xs'>
              sub2 Group #{group.sub2GroupId} ({group.groupName}) · 组内全部启用的上游自动继承
            </p>
          </div>
          <button
            type='button'
            disabled={saving}
            onClick={() => {
              if (!saving) onClose()
            }}
            className='text-muted-copy hover:bg-muted-surface rounded-lg p-1.5 disabled:opacity-40'
            aria-label='关闭配置'
          >
            <X className='h-4 w-4' />
          </button>
        </div>

        <div className='max-h-[76vh] space-y-4 overflow-y-auto px-5 py-4 text-xs'>
          {/* 0. 分组级定时自动探测总开关 */}
          <label
            className={cn(
              'flex cursor-pointer items-center justify-between rounded-xl border px-3.5 py-3',
              groupEnabled
                ? 'border-emerald-500/30 bg-emerald-500/5'
                : 'border-amber-500/35 bg-amber-500/10'
            )}
          >
            <div className='flex items-start gap-2.5'>
              <Power
                className={cn(
                  'mt-0.5 h-4 w-4 shrink-0',
                  groupEnabled ? 'text-emerald-600' : 'text-amber-600'
                )}
              />
              <div>
                <div className='font-semibold'>
                  分组定时自动探测总开关（{groupEnabled ? '运行中' : '已暂停'}）
                </div>
                <div className='text-muted-copy mt-0.5 text-[11px]'>
                  关闭后停止本分组后续自动定时调度与排队任务（已在途的单个请求仍可能完成），保留历史展示并支持手动点「测糖果 / 测 SVG」。
                </div>
              </div>
            </div>
            <input
              type='checkbox'
              checked={groupEnabled}
              onChange={(e) => setGroupEnabled(e.target.checked)}
              className='h-4 w-4 accent-emerald-600'
            />
          </label>

          {/* 1. 自定义旗舰监测模型 */}
          <div className='space-y-2'>
            <label className='block font-semibold'>
              旗舰监测模型（只测 1 个最强模型即可，支持任意自定义模型名）
            </label>
            <input
              type='text'
              value={draft.targetModel}
              onChange={(e) =>
                setDraft({ ...draft, targetModel: e.target.value })
              }
              placeholder='例如：6.3astra、gpt-5.4、gpt-5.3-codex'
              className='bg-surface w-full rounded-lg border px-3 py-2 font-mono text-xs outline-none focus:border-emerald-500'
            />
            <div className='flex flex-wrap items-center gap-1.5'>
              <span className='text-muted-copy text-[11px]'>快速填入：</span>
              {MODEL_PRESETS.map((m) => (
                <button
                  key={m}
                  type='button'
                  onClick={() => setDraft({ ...draft, targetModel: m })}
                  className={cn(
                    'rounded-md border px-2 py-0.5 font-mono text-[11px] transition-colors',
                    draft.targetModel === m
                      ? 'border-emerald-500/50 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300'
                      : 'hover:bg-muted-surface text-muted-copy'
                  )}
                >
                  {m}
                </button>
              ))}
            </div>
          </div>

          {/* 2. 协议、推理强度与思考基线 */}
          <div className='grid grid-cols-1 gap-3 sm:grid-cols-3'>
            <div className='space-y-1.5'>
              <label className='block font-semibold'>直连请求协议</label>
              <select
                value={draft.apiMode}
                onChange={(e) =>
                  setDraft({ ...draft, apiMode: e.target.value as ApiMode })
                }
                className='bg-surface w-full rounded-lg border px-2.5 py-2 text-xs outline-none focus:border-emerald-500'
              >
                <option value='responses'>Responses API (/v1/responses)</option>
                <option value='chat_completions'>
                  Chat Completions (/v1/chat/completions)
                </option>
              </select>
            </div>

            <div className='space-y-1.5'>
              <label className='block font-semibold'>推理强度 (reasoning)</label>
              <select
                value={draft.reasoningEffort}
                onChange={(e) =>
                  setDraft({
                    ...draft,
                    reasoningEffort: e.target.value as ReasoningEffort,
                  })
                }
                className='bg-surface w-full rounded-lg border px-2.5 py-2 text-xs outline-none focus:border-emerald-500'
              >
                <option value='high'>high（推荐，抓思考阉割最准）</option>
                <option value='medium'>medium</option>
                <option value='low'>low</option>
                <option value='none'>none（不测思考链）</option>
              </select>
            </div>

            <div className='space-y-1.5'>
              <label className='block font-semibold'>
                最低思考 Tokens 基线
              </label>
              <input
                type='number'
                min={0}
                max={1500}
                step={10}
                disabled={draft.reasoningEffort === 'none'}
                value={draft.minReasoningTokens}
                onChange={(e) =>
                  setDraft({
                    ...draft,
                    minReasoningTokens: Math.max(
                      0,
                      Math.min(1500, Number(e.target.value))
                    ),
                  })
                }
                className='bg-surface w-full rounded-lg border px-2.5 py-2 font-mono text-xs outline-none focus:border-emerald-500 disabled:opacity-50'
              />
            </div>
          </div>
          <p className='text-muted-copy -mt-2 text-[11px]'>
            {draft.reasoningEffort === 'none'
              ? '当前推理强度为 none，最低思考 Tokens 基线不生效。'
              : '可达范围 0–1500（需为糖果题 2048 输出预算预留 JSON 答案空间）；低于基线时元信息分扣 25 分，填 0 则仅检查思考链非零。'}
          </p>

          {/* 3. 测试时间策略 */}
          <div className='space-y-2.5 rounded-xl border p-3.5'>
            <div className='flex items-center gap-1.5 font-semibold'>
              <Clock className='h-3.5 w-3.5 text-sky-500' />
              定时探测时间策略
            </div>

            <div className='bg-muted-surface grid grid-cols-3 gap-1 rounded-lg border p-1'>
              {(
                [
                  { id: 'interval', label: '固定间隔' },
                  { id: 'window', label: '指定时间段' },
                  { id: 'fixed_times', label: '指定时间点' },
                ] as { id: ScheduleMode; label: string }[]
              ).map((tab) => (
                <button
                  key={tab.id}
                  type='button'
                  onClick={() => setDraft({ ...draft, scheduleMode: tab.id })}
                  className={cn(
                    'rounded-md py-1.5 text-xs font-medium',
                    draft.scheduleMode === tab.id
                      ? 'bg-card-surface text-foreground shadow-xs ring-1 ring-slate-900/5 dark:ring-white/10'
                      : 'text-muted-copy hover:bg-white/75 hover:text-foreground hover:shadow-2xs dark:hover:bg-slate-800/80'
                  )}
                >
                  {tab.label}
                </button>
              ))}
            </div>

            {draft.scheduleMode === 'interval' && (
              <div className='flex flex-wrap gap-1.5 pt-1'>
                {INTERVAL_PRESETS.map((item) => (
                  <button
                    key={item.mins}
                    type='button'
                    onClick={() =>
                      setDraft({ ...draft, intervalMinutes: item.mins })
                    }
                    className={cn(
                      'rounded-lg border px-2.5 py-1 text-xs font-medium',
                      draft.intervalMinutes === item.mins
                        ? 'border-emerald-500 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300'
                        : 'hover:bg-muted-surface text-muted-copy'
                    )}
                  >
                    每 {item.label}
                  </button>
                ))}
              </div>
            )}

            {draft.scheduleMode === 'window' && (
              <div className='grid grid-cols-3 gap-2 pt-1'>
                <div>
                  <label className='text-muted-copy mb-1 block text-[11px]'>
                    开始时间
                  </label>
                  <input
                    type='time'
                    value={draft.windowStart}
                    onChange={(e) =>
                      setDraft({ ...draft, windowStart: e.target.value })
                    }
                    className='bg-surface w-full rounded-lg border px-2 py-1.5 text-xs'
                  />
                </div>
                <div>
                  <label className='text-muted-copy mb-1 block text-[11px]'>
                    结束时间
                  </label>
                  <input
                    type='time'
                    value={draft.windowEnd}
                    onChange={(e) =>
                      setDraft({ ...draft, windowEnd: e.target.value })
                    }
                    className='bg-surface w-full rounded-lg border px-2 py-1.5 text-xs'
                  />
                </div>
                <div>
                  <label className='text-muted-copy mb-1 block text-[11px]'>
                    段内间隔 (分)
                  </label>
                  <input
                    type='number'
                    min={10}
                    max={720}
                    step={5}
                    value={draft.intervalMinutes}
                    onChange={(e) =>
                      setDraft({
                        ...draft,
                        intervalMinutes: Math.max(10, Number(e.target.value)),
                      })
                    }
                    className='bg-surface w-full rounded-lg border px-2 py-1.5 text-xs'
                  />
                </div>
              </div>
            )}

            {draft.scheduleMode === 'fixed_times' && (
              <div className='space-y-2 pt-1'>
                <div className='flex flex-wrap gap-1.5'>
                  {draft.fixedTimes.map((t) => (
                    <span
                      key={t}
                      className='bg-muted-surface inline-flex items-center gap-1 rounded-lg border px-2 py-1 font-mono text-xs'
                    >
                      {t}
                      <button
                        type='button'
                        onClick={() => handleRemoveTime(t)}
                        className='text-muted-copy hover:text-rose-500'
                      >
                        <Trash2 className='h-3 w-3' />
                      </button>
                    </span>
                  ))}
                </div>
                <div className='flex items-center gap-2'>
                  <input
                    type='time'
                    value={newTime}
                    onChange={(e) => setNewTime(e.target.value)}
                    className='bg-surface rounded-lg border px-2.5 py-1.5 text-xs'
                  />
                  <button
                    type='button'
                    onClick={handleAddTime}
                    className='hover:bg-muted-surface inline-flex items-center gap-1 rounded-lg border px-2.5 py-1.5 text-xs font-medium'
                  >
                    <Plus className='h-3.5 w-3.5' />
                    添加时间点
                  </button>
                </div>
              </div>
            )}

            {draft.scheduleMode !== 'fixed_times' && (
              <div className='space-y-1.5 border-t pt-2.5'>
                <label className='text-muted-copy block text-[11px]'>
                  组内多上游调度节奏（避免同一时间扎堆并发与重复时间点）
                </label>
                <div className='bg-muted-surface grid grid-cols-2 gap-1 rounded-lg border p-1'>
                  {(
                    [
                      {
                        id: 'stagger',
                        label: '组内均匀错峰（推荐）',
                      },
                      {
                        id: 'all',
                        label: '同批齐测（展示自动汇总）',
                      },
                    ] as { id: CandyPacingMode; label: string }[]
                  ).map((opt) => (
                    <button
                      key={opt.id}
                      type='button'
                      onClick={() =>
                        setDraft({ ...draft, candyPacingMode: opt.id })
                      }
                      className={cn(
                        'cursor-pointer rounded-md py-1.5 text-xs font-medium transition',
                        (draft.candyPacingMode ?? 'stagger') === opt.id
                          ? 'bg-card-surface text-foreground shadow-xs ring-1 ring-slate-900/5 dark:ring-white/10'
                          : 'text-muted-copy hover:bg-white/75 hover:text-foreground hover:shadow-2xs dark:hover:bg-slate-800/80'
                      )}
                    >
                      {opt.label}
                    </button>
                  ))}
                </div>
                {(() => {
                  const enabledCount = group.channels.filter(
                    (c) => c.probeEnabled && !c.skipReason
                  ).length
                  if ((draft.candyPacingMode ?? 'stagger') === 'stagger') {
                    if (enabledCount > 1) {
                      // R1-M10 / R2-M02: Mirror exact backend nanosecond ceiling math in CandyScheduleStats (no premature Math.floor).
                      const intervalSec = Math.max(5, draft.intervalMinutes) * 60
                      const rawPaceSec = intervalSec / enabledCount
                      const clamped = rawPaceSec < 60
                      const paceSec = Math.max(60, rawPaceSec)
                      const tickSec = Math.ceil(paceSec / 30) * 30
                      const estCycleMin = Math.max(
                        Math.max(5, draft.intervalMinutes),
                        Math.ceil((tickSec * enabledCount) / 60)
                      )
                      const paceLabel =
                        paceSec >= 60
                          ? `${Math.round((paceSec / 60) * 10) / 10} 分钟`
                          : `${paceSec} 秒`
                      return (
                        <p className='text-muted-copy text-[11px]'>
                          当前已启用 {enabledCount} 个上游：预计每隔约{' '}
                          <strong className='text-foreground font-semibold'>
                            {paceLabel}
                          </strong>
                          轮流探测 1 个上游，预计完整轮询一遍耗时约{' '}
                          <strong className='text-foreground font-semibold'>
                            {estCycleMin} 分钟
                          </strong>
                          {clamped
                            ? '（受单组 1 分钟最小节流下限保护，实际覆盖周期长于设定间隔）'
                            : '（受 30 秒扫描粒度影响可能有轻微浮动）'}
                          。
                        </p>
                      )
                    }
                    return (
                      <p className='text-muted-copy text-[11px]'>
                        开启 2 个及以上上游时，系统自动按「周期 ÷ 启用数（下限 1 分钟）」均匀错峰轮流探测；跨分组也会自动应用稳定相位错峰与发车节流。
                      </p>
                    )
                  }
                  return (
                    <p className='text-muted-copy text-[11px]'>
                      到点按批探测组内全部已启用上游（受全局发车间隔与同域名并发保护）；对外公开页自动按同一调度轮次汇总为单个圆点与趋势点。
                    </p>
                  )
                })()}
              </div>
            )}
          </div>

          {/* 3.5 动态 SVG 创作独立频率与防作弊自定义主题 */}
          <div className='space-y-2.5 rounded-xl border p-3.5'>
            <div className='flex items-center justify-between'>
              <div className='flex items-center gap-1.5 font-semibold'>
                <Palette className='h-3.5 w-3.5 text-indigo-500' />
                动态 SVG 创作核验（方案 A · resvg + 独立视觉裁判）
              </div>
              <input
                type='checkbox'
                checked={draft.enablePandaProbe}
                onChange={(e) =>
                  setDraft({ ...draft, enablePandaProbe: e.target.checked })
                }
                className='h-4 w-4 accent-emerald-600'
              />
            </div>
            <p className='text-muted-copy text-[11px]'>
              每次随机组合场景、配饰颜色与随身小物件，彻底防止黑心上游劫持固定提示词或回传写死 SVG 文件；可独立设低频省 Token。
            </p>
            {draft.enablePandaProbe && (
              <div className='space-y-2.5 pt-0.5'>
                <div className='flex flex-wrap gap-1.5'>
                  {PANDA_INTERVAL_PRESETS.map((item) => (
                    <button
                      key={item.mins}
                      type='button'
                      onClick={() =>
                        setDraft({ ...draft, pandaIntervalMinutes: item.mins })
                      }
                      className={cn(
                        'rounded-lg border px-2.5 py-1 text-xs font-medium',
                        draft.pandaIntervalMinutes === item.mins
                          ? 'border-indigo-500 bg-indigo-500/10 text-indigo-700 dark:text-indigo-300'
                          : 'hover:bg-muted-surface text-muted-copy'
                      )}
                    >
                      {item.label}
                    </button>
                  ))}
                </div>
                {draft.scheduleMode === 'fixed_times' && (
                  <p className='text-muted-copy text-[11px]'>
                    当前为「指定时间点」模式：SVG 创作也会遵守上方时间点，并满足最短间隔要求。
                  </p>
                )}
                <div className='space-y-1'>
                  <label className='text-muted-copy block text-[11px]'>
                    组内渠道采样策略（多渠道分组推荐轮询，每轮仅抽检 1 个渠道）
                  </label>
                  <div className='bg-muted-surface grid grid-cols-2 gap-1 rounded-lg border p-1'>
                    {(
                      [
                        {
                          id: 'rotate',
                          label: '轮询抽检 · 每次 1 个渠道（推荐）',
                        },
                        { id: 'all', label: '全组普测 · 全部启用渠道' },
                      ] as { id: PandaSampleMode; label: string }[]
                    ).map((opt) => (
                      <button
                        key={opt.id}
                        type='button'
                        onClick={() =>
                          setDraft({ ...draft, pandaSampleMode: opt.id })
                        }
                        className={cn(
                          'rounded-md py-1.5 text-xs font-medium',
                          (draft.pandaSampleMode ?? 'rotate') === opt.id
                            ? 'bg-card-surface text-foreground shadow-xs ring-1 ring-slate-900/5 dark:ring-white/10'
                            : 'text-muted-copy hover:bg-white/75 hover:text-foreground hover:shadow-2xs dark:hover:bg-slate-800/80'
                        )}
                      >
                        {opt.label}
                      </button>
                    ))}
                  </div>
                </div>
                <div className='bg-muted-surface/60 text-muted-copy rounded-lg border px-3 py-2 text-[11px]'>
                  SVG 探测提示词列表与抽取规则（完全随机 / 顺序轮换 / 指定范围随机 / 固定单条）统一在左侧菜单「SVG 提示词库」中维护。
                </div>
              </div>
            )}
          </div>

          {/* 4. 组内渠道过滤规则 */}
          <div className='space-y-3 rounded-xl border p-3.5'>
            <div className='flex items-center gap-1.5 font-semibold'>
              <Filter className='h-3.5 w-3.5 text-amber-500' />
              组内上游渠道自动过滤规则（跳过不测的渠道 = 0 Token 消耗）
            </div>

            <div className='space-y-2'>
              <label className='flex cursor-pointer items-center justify-between rounded-lg border px-3 py-2'>
                <div>
                  <div className='font-medium'>仅测 apikey 类型上游</div>
                  <div className='text-muted-copy text-[11px]'>
                    自动跳过组内 OAuth 账号，避免走直连探测报错
                  </div>
                </div>
                <input
                  type='checkbox'
                  checked={draft.filterRules.onlyApiKey}
                  onChange={(e) =>
                    setDraft({
                      ...draft,
                      filterRules: {
                        ...draft.filterRules,
                        onlyApiKey: e.target.checked,
                      },
                    })
                  }
                  className='h-4 w-4 accent-emerald-600'
                />
              </label>

              <label className='flex cursor-pointer items-center justify-between rounded-lg border px-3 py-2'>
                <div>
                  <div className='font-medium'>仅测 sub2 中正在调度的渠道</div>
                  <div className='text-muted-copy text-[11px]'>
                    自动跳过 sub2api 里已暂停或不可调度的上游账号
                  </div>
                </div>
                <input
                  type='checkbox'
                  checked={draft.filterRules.onlySchedulable}
                  onChange={(e) =>
                    setDraft({
                      ...draft,
                      filterRules: {
                        ...draft.filterRules,
                        onlySchedulable: e.target.checked,
                      },
                    })
                  }
                  className='h-4 w-4 accent-emerald-600'
                />
              </label>
            </div>

            <div className='space-y-1.5'>
              <label className='block font-medium'>
                sub2 分组新增上游渠道时的默认策略
              </label>
              <select
                value={draft.filterRules.newChannelPolicy}
                onChange={(e) =>
                  setDraft({
                    ...draft,
                    filterRules: {
                      ...draft.filterRules,
                      newChannelPolicy: e.target.value as NewChannelPolicy,
                    },
                  })
                }
                className='bg-surface w-full rounded-lg border px-2.5 py-2 text-xs'
              >
                <option value='manual'>
                  白名单模式：新渠道默认不测，手动勾选开启后再测（推荐·最省钱）
                </option>
                <option value='auto'>
                  自动模式：满足上述过滤规则的新渠道自动纳入定时探测
                </option>
              </select>
            </div>

            <div className='space-y-2'>
              <div className='font-medium'>名称排除关键词（命中则自动跳过）</div>
              <div className='flex flex-wrap gap-1.5'>
                {draft.filterRules.excludeKeywords.map((kw) => (
                  <span
                    key={kw}
                    className='bg-muted-surface inline-flex items-center gap-1 rounded-md border px-2 py-0.5 text-[11px]'
                  >
                    {kw}
                    <button
                      type='button'
                      onClick={() => handleRemoveKeyword(kw)}
                      className='text-muted-copy hover:text-rose-500'
                    >
                      <X className='h-3 w-3' />
                    </button>
                  </span>
                ))}
              </div>
              <div className='flex gap-2'>
                <input
                  type='text'
                  value={newKeyword}
                  onChange={(e) => setNewKeyword(e.target.value)}
                  onKeyDown={(e) => {
                    if (e.key === 'Enter') {
                      e.preventDefault()
                      handleAddKeyword()
                    }
                  }}
                  placeholder='输入关键词，如：备用、测试、mini'
                  className='bg-surface flex-1 rounded-lg border px-2.5 py-1.5 text-xs outline-none focus:border-emerald-500'
                />
                <button
                  type='button'
                  onClick={handleAddKeyword}
                  className='hover:bg-muted-surface inline-flex items-center gap-1 rounded-lg border px-2.5 py-1.5 text-xs font-medium'
                >
                  <Plus className='h-3.5 w-3.5' />
                  添加
                </button>
              </div>
            </div>
          </div>

          <div className='bg-muted-surface/60 text-muted-copy rounded-lg px-3 py-2 text-[11px]'>
            生效预览：模型 <strong className='text-foreground'>{draft.targetModel || '-'}</strong>{' '}
            · {formatScheduleSummary(draft, groupEnabled)} · 最低思考{' '}
            {draft.minReasoningTokens} tok · 排除词{' '}
            {draft.filterRules.excludeKeywords.join(' / ') || '无'}
          </div>
        </div>

        <div className='space-y-2 border-t px-5 py-3.5'>
          {saveError && (
            <div className='rounded-lg border border-rose-500/35 bg-rose-500/10 px-3 py-2 text-xs text-rose-600 dark:text-rose-400'>
              保存失败：{saveError}
            </div>
          )}
          <div className='flex items-center justify-end gap-2'>
            <button
              type='button'
              disabled={saving}
              onClick={onClose}
              className='hover:bg-muted-surface rounded-lg border px-3.5 py-1.5 text-xs font-medium disabled:opacity-50'
            >
              取消
            </button>
            <button
              type='button'
              disabled={saving || !draft.targetModel.trim()}
              onClick={() => void handleSave()}
              className='rounded-lg bg-emerald-600 px-4 py-1.5 text-xs font-medium text-white hover:bg-emerald-500 disabled:opacity-50'
            >
              {saving ? '保存中...' : '保存分组策略'}
            </button>
          </div>
        </div>
      </div>
    </div>
  )
}
