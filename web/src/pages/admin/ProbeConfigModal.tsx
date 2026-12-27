import { Clock, Filter, Palette, Plus, Settings2, Trash2, X } from 'lucide-react'
import { useEffect, useState } from 'react'
import { cn } from '@/lib/utils'
import type {
  ApiMode,
  GroupProbeConfig,
  NewChannelPolicy,
  ReasoningEffort,
  ScheduleMode,
  Sub2Group,
} from '@/types/monitor'

interface ProbeConfigModalProps {
  group: Sub2Group | null
  onClose: () => void
  onSave: (groupId: number, config: GroupProbeConfig) => void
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

export function formatScheduleSummary(cfg: GroupProbeConfig): string {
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
  const [newTime, setNewTime] = useState('12:00')
  const [newKeyword, setNewKeyword] = useState('')

  useEffect(() => {
    if (group) {
      setDraft({
        ...group.probeConfig,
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

  const handleSave = () => {
    if (!draft.targetModel.trim()) return
    onSave(group.sub2GroupId, {
      ...draft,
      targetModel: draft.targetModel.trim(),
    })
    onClose()
  }

  return (
    <div className='fixed inset-0 z-50 flex items-center justify-center p-4'>
      <div
        className='fixed inset-0 bg-slate-950/50 backdrop-blur-[2px]'
        onClick={onClose}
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
            onClick={onClose}
            className='text-muted-copy hover:bg-muted-surface rounded-lg p-1.5'
            aria-label='关闭配置'
          >
            <X className='h-4 w-4' />
          </button>
        </div>

        <div className='max-h-[76vh] space-y-4 overflow-y-auto px-5 py-4 text-xs'>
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

          {/* 2. 协议与推理强度 */}
          <div className='grid grid-cols-2 gap-3'>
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
          </div>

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
                    'rounded-md py-1.5 text-xs font-medium transition-all',
                    draft.scheduleMode === tab.id
                      ? 'bg-card-surface text-foreground shadow-xs'
                      : 'text-muted-copy hover:text-foreground'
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
          </div>

          {/* 3.5 熊猫 SVG 创作独立频率与防作弊自定义主题 */}
          <div className='space-y-2.5 rounded-xl border p-3.5'>
            <div className='flex items-center justify-between'>
              <div className='flex items-center gap-1.5 font-semibold'>
                <Palette className='h-3.5 w-3.5 text-indigo-500' />
                熊猫动态 SVG 创作核验（方案 A · resvg + 独立视觉裁判）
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
                <div>
                  <label className='text-muted-copy mb-1 block text-[11px]'>
                    创作主角主题（默认“大熊猫”，可随时更换防针对）
                  </label>
                  <input
                    type='text'
                    value={draft.pandaCustomTheme ?? '大熊猫'}
                    onChange={(e) =>
                      setDraft({ ...draft, pandaCustomTheme: e.target.value })
                    }
                    placeholder='大熊猫 / 橘猫 / 宇航员'
                    className='bg-surface w-full rounded-lg border px-2.5 py-1.5 text-xs outline-none focus:border-indigo-500'
                  />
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
            · {formatScheduleSummary(draft)} · 排除词{' '}
            {draft.filterRules.excludeKeywords.join(' / ') || '无'}
          </div>
        </div>

        <div className='flex items-center justify-end gap-2 border-t px-5 py-3.5'>
          <button
            type='button'
            onClick={onClose}
            className='hover:bg-muted-surface rounded-lg border px-3.5 py-1.5 text-xs font-medium'
          >
            取消
          </button>
          <button
            type='button'
            onClick={handleSave}
            className='rounded-lg bg-emerald-600 px-4 py-1.5 text-xs font-medium text-white hover:bg-emerald-500'
          >
            保存分组策略
          </button>
        </div>
      </div>
    </div>
  )
}
