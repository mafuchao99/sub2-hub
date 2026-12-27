import {
  AlertCircle,
  KeyRound,
  LayoutDashboard,
  Maximize2,
  Minimize2,
  Moon,
  ShieldCheck,
  Sun,
} from 'lucide-react'
import { useCallback, useEffect, useMemo, useState } from 'react'
import { computePublicVirtualLines } from '@/lib/aggregator'
import {
  getStoredAdminToken,
  hubApi,
  setStoredAdminToken,
} from '@/lib/api'
import { cn } from '@/lib/utils'
import {
  INITIAL_PROBE_RUNS,
  INITIAL_SUB2_GROUPS,
  INITIAL_SUB2_SOURCES,
  INITIAL_VIRTUAL_LINES,
  INITIAL_VISION_JUDGE,
  MOCK_SUB2_ERROR_LOGS,
  generateSimulatedChannelProbe,
} from '@/mock/data'
import { AdminConsolePage } from '@/pages/admin/AdminConsolePage'
import { EmbedLineQualityPage } from '@/pages/embed/EmbedLineQualityPage'
import type {
  GroupProbeConfig,
  ProbeRunRecord,
  PublicVirtualLineSummary,
  Sub2Group,
  Sub2SourceConfig,
  VirtualLineConfig,
  VisionJudgeConfigDTO,
} from '@/types/monitor'

type ViewMode = 'embed' | 'admin'

function mapBackendProbeRun(raw: Record<string, unknown>): ProbeRunRecord {
  const snap = (raw.snapshot ?? {}) as Record<string, Record<string, unknown>>
  const candy = snap.candy
  const panda = snap.panda
  return {
    id: String(raw.id ?? ''),
    channelId: Number(raw.channelId ?? 0),
    sub2AccountId: Number(raw.sub2AccountId ?? 0),
    channelName: String(raw.channelName ?? ''),
    sub2GroupId: Number(raw.sub2GroupId ?? 0),
    groupName: String(raw.groupName ?? ''),
    baseUrl: String(raw.baseUrl ?? ''),
    suite: (raw.suite === 'panda' ? 'panda' : 'candy') as 'candy' | 'panda',
    model: String(raw.model ?? ''),
    responseModel: String(raw.responseModel ?? ''),
    apiMode: (raw.apiMode === 'chat_completions'
      ? 'chat_completions'
      : 'responses') as 'responses' | 'chat_completions',
    reasoningEffort: (raw.reasoningEffort ?? 'high') as
      | 'none'
      | 'low'
      | 'medium'
      | 'high',
    verdict: (raw.verdict ?? 'pass') as
      | 'pass'
      | 'warn'
      | 'degraded'
      | 'infra_error',
    totalScore: Number(raw.totalScore ?? 0),
    breakdown: (raw.breakdown ?? {
      meta: 0,
      logic: 0,
      panda: 0,
      tool: 0,
    }) as ProbeRunRecord['breakdown'],
    reasoningTokens: Number(raw.reasoningTokens ?? 0),
    inputTokens: Number(raw.inputTokens ?? 0),
    outputTokens: Number(raw.outputTokens ?? 0),
    ttftMs: Number(raw.ttftMs ?? 0),
    totalMs: Number(raw.totalMs ?? 0),
    httpStatus: Number(raw.httpStatus ?? 0),
    redFlags: Array.isArray(raw.redFlags) ? (raw.redFlags as string[]) : [],
    createdAt: String(raw.createdAt ?? new Date().toISOString()),
    candySnapshot: candy
      ? {
          seed: String(candy.seed ?? ''),
          prompt: String(candy.prompt ?? ''),
          expectedJson: (candy.expected_json ?? {}) as Record<string, unknown>,
          actualJson: (candy.actual_json ?? null) as Record<
            string,
            unknown
          > | null,
          matched: Boolean(candy.matched),
          note: String(candy.note ?? raw.errorMessage ?? ''),
        }
      : {
          seed: '',
          prompt: '',
          expectedJson: {},
          actualJson: null,
          matched: false,
          note: String(raw.errorMessage ?? ''),
        },
    toolSnapshot: {
      scenario: '',
      expectedTool: '',
      expectedArgs: {},
      actualTool: null,
      actualArgs: null,
      matched: false,
      note: '',
    },
    ...(panda
      ? {
          pandaSnapshot: {
            seed: String(panda.seed ?? ''),
            sceneTitle: String(panda.scene_title ?? ''),
            requiredProps: String(panda.required_props ?? ''),
            elementsCount: Number(panda.elements_count ?? 0),
            judgeUsed: Boolean(panda.judge_used),
            judgeModel: String(panda.judge_model ?? ''),
            judgeReason: String(panda.judge_reason ?? ''),
            note: String(panda.note ?? raw.errorMessage ?? ''),
            checks: Array.isArray(panda.checks) ? panda.checks : [],
          },
        }
      : {}),
  } as ProbeRunRecord
}

export function App() {
  const searchParams = useMemo(
    () => new URLSearchParams(window.location.search),
    []
  )
  const initialEmbedded = searchParams.get('ui_mode') === 'embedded'
  const initialTheme = searchParams.get('theme') === 'dark'
  const embedToken = searchParams.get('embed_token') ?? undefined
  // Demo mock mode is ONLY allowed in local dev server or explicit ?demo=1 preview; NEVER silently on prod error!
  const allowDemoFallback =
    searchParams.get('demo') === '1' ||
    (window.location.hostname === 'localhost' && window.location.port === '5178')

  const [viewMode, setViewMode] = useState<ViewMode>(
    window.location.pathname.startsWith('/admin') ? 'admin' : 'embed'
  )
  const [simulateEmbedded, setSimulateEmbedded] =
    useState<boolean>(initialEmbedded)
  const [isDark, setIsDark] = useState<boolean>(initialTheme)

  const [isLiveBackend, setIsLiveBackend] = useState<boolean>(!allowDemoFallback)
  const [publicLoading, setPublicLoading] = useState<boolean>(true)
  const [publicError, setPublicError] = useState<string>('')
  const [adminToken, setAdminToken] = useState<string>(() =>
    getStoredAdminToken()
  )
  const [tokenInput, setTokenInput] = useState<string>('')
  const [adminAuthError, setAdminAuthError] = useState<string>('')
  const [livePublicLines, setLivePublicLines] = useState<
    PublicVirtualLineSummary[] | null
  >(null)

  const [sources, setSources] = useState<Sub2SourceConfig[]>(
    allowDemoFallback ? INITIAL_SUB2_SOURCES : []
  )
  const [visionJudge, setVisionJudge] =
    useState<VisionJudgeConfigDTO>(INITIAL_VISION_JUDGE)
  const [groups, setGroups] = useState<Sub2Group[]>(
    allowDemoFallback ? INITIAL_SUB2_GROUPS : []
  )
  const [virtualLines, setVirtualLines] = useState<VirtualLineConfig[]>(
    allowDemoFallback ? INITIAL_VIRTUAL_LINES : []
  )
  const [probeRuns, setProbeRuns] = useState<ProbeRunRecord[]>(
    allowDemoFallback ? INITIAL_PROBE_RUNS : []
  )
  const [actionBanner, setActionBanner] = useState<{
    type: 'ok' | 'err'
    text: string
  } | null>(null)
  const [probingChannelId, setProbingChannelId] = useState<number | null>(null)

  useEffect(() => {
    document.documentElement.classList.toggle('dark', isDark)
  }, [isDark])

  useEffect(() => {
    const onMessage = (event: MessageEvent) => {
      if (event.data?.type === 'sub2hub:theme') {
        setIsDark(event.data.theme === 'dark')
      }
    }
    window.addEventListener('message', onMessage)
    return () => window.removeEventListener('message', onMessage)
  }, [])

  const loadLivePublic = useCallback(async () => {
    setPublicLoading(true)
    setPublicError('')
    try {
      const res = await hubApi.getPublicLines(embedToken)
      setIsLiveBackend(true)
      setLivePublicLines((res.lines ?? []) as PublicVirtualLineSummary[])
    } catch (err) {
      if (allowDemoFallback) {
        setIsLiveBackend(false)
      } else {
        setIsLiveBackend(true)
        setLivePublicLines([])
        setPublicError(
          err instanceof Error ? err.message : '无法加载企业线路观测数据'
        )
      }
    } finally {
      setPublicLoading(false)
    }
  }, [embedToken, allowDemoFallback])

  const loadLiveAdmin = useCallback(async (token: string) => {
    if (!token) return
    try {
      const data = await hubApi.getAdminOverview(token)
      setAdminAuthError('')
      setIsLiveBackend(true)
      if (Array.isArray(data.sources)) {
        setSources(data.sources as Sub2SourceConfig[])
      }
      if (Array.isArray(data.groups)) {
        setGroups(
          (data.groups as Sub2Group[]).map((g) => ({
            ...g,
            newapiChannelIds: g.newapiChannelIds ?? [],
            channels: (g.channels ?? []).map((ch) => ({
              ...ch,
              timeline24h: ch.timeline24h ?? [],
              redFlags: ch.redFlags ?? [],
            })),
          }))
        )
      }
      if (Array.isArray(data.virtualLines)) {
        setVirtualLines(data.virtualLines as VirtualLineConfig[])
      }
      if (Array.isArray(data.publicSummaries)) {
        setLivePublicLines(data.publicSummaries as PublicVirtualLineSummary[])
      }
      if (Array.isArray(data.probeRuns)) {
        setProbeRuns(
          (data.probeRuns as Record<string, unknown>[]).map(mapBackendProbeRun)
        )
      }
      if (data.visionJudge) {
        setVisionJudge(data.visionJudge as VisionJudgeConfigDTO)
      }
    } catch (err) {
      setAdminAuthError(
        err instanceof Error ? err.message : '管理员口令校验失败'
      )
    }
  }, [])

  useEffect(() => {
    void loadLivePublic()
  }, [loadLivePublic])

  useEffect(() => {
    if (viewMode === 'admin' && isLiveBackend && adminToken) {
      void loadLiveAdmin(adminToken)
    }
  }, [viewMode, isLiveBackend, adminToken, loadLiveAdmin])

  const mockPublicSummaries = useMemo(
    () => computePublicVirtualLines(virtualLines, groups),
    [virtualLines, groups]
  )

  const publicSummaries = isLiveBackend
    ? (livePublicLines ?? [])
    : mockPublicSummaries

  const handleAdminLogin = async () => {
    const trimmed = tokenInput.trim()
    if (!trimmed) return
    setStoredAdminToken(trimmed)
    setAdminToken(trimmed)
  }

  const handleToggleVirtualLinePublic = async (lineId: number) => {
    const target = virtualLines.find((l) => l.id === lineId)
    if (!target) return
    const nextVal = !target.visibleToPublic
    if (isLiveBackend && adminToken) {
      await hubApi.patchVirtualLine(adminToken, lineId, {
        visibleToPublic: nextVal,
      })
      await loadLiveAdmin(adminToken)
      await loadLivePublic()
      return
    }
    setVirtualLines((prev) =>
      prev.map((line) =>
        line.id === lineId ? { ...line, visibleToPublic: nextVal } : line
      )
    )
  }

  const handleToggleChannelProbe = async (
    groupId: number,
    channelId: number
  ) => {
    const group = groups.find((g) => g.sub2GroupId === groupId)
    const ch = group?.channels.find((c) => c.id === channelId)
    if (!ch) return
    const nextVal = !ch.probeEnabled

    if (isLiveBackend && adminToken) {
      // Wait for real backend confirmation; never fabricate fake scores on toggle!
      await hubApi.updateChannel(adminToken, channelId, {
        probeEnabled: nextVal,
      })
      await loadLiveAdmin(adminToken)
      return
    }

    setGroups((prev) =>
      prev.map((g) =>
        g.sub2GroupId !== groupId
          ? g
          : {
              ...g,
              channels: g.channels.map((item) =>
                item.id === channelId
                  ? { ...item, probeEnabled: nextVal }
                  : item
              ),
            }
      )
    )
  }

  const handleToggleChannelExcludePublic = async (
    groupId: number,
    channelId: number
  ) => {
    const group = groups.find((g) => g.sub2GroupId === groupId)
    const ch = group?.channels.find((c) => c.id === channelId)
    if (!ch) return
    const nextVal = !ch.excludedFromPublic

    if (isLiveBackend && adminToken) {
      await hubApi.updateChannel(adminToken, channelId, {
        excludedFromPublic: nextVal,
      })
      await loadLiveAdmin(adminToken)
      return
    }

    setGroups((prev) =>
      prev.map((g) =>
        g.sub2GroupId !== groupId
          ? g
          : {
              ...g,
              channels: g.channels.map((item) =>
                item.id === channelId
                  ? { ...item, excludedFromPublic: nextVal }
                  : item
              ),
            }
      )
    )
  }

  const handleUpdateChannelWeight = async (
    groupId: number,
    channelId: number,
    weight: number
  ) => {
    setGroups((prev) =>
      prev.map((g) =>
        g.sub2GroupId !== groupId
          ? g
          : {
              ...g,
              channels: g.channels.map((ch) =>
                ch.id === channelId ? { ...ch, weight } : ch
              ),
            }
      )
    )
    if (isLiveBackend && adminToken) {
      await hubApi.updateChannel(adminToken, channelId, { weight })
    }
  }

  const handleUpdateGroupConfig = async (
    groupId: number,
    config: GroupProbeConfig
  ) => {
    const group = groups.find((g) => g.sub2GroupId === groupId)
    if (isLiveBackend && adminToken && group) {
      await hubApi.updateGroupPolicy(adminToken, group.id, {
        targetModel: config.targetModel,
        apiMode: config.apiMode,
        reasoningEffort: config.reasoningEffort,
        minReasoningTokens: config.minReasoningTokens,
        scheduleMode: config.scheduleMode,
        intervalMinutes: config.intervalMinutes,
        windowStart: config.windowStart,
        windowEnd: config.windowEnd,
        fixedTimes: config.fixedTimes,
        enablePandaProbe: config.enablePandaProbe,
        pandaIntervalMinutes: config.pandaIntervalMinutes,
        pandaCustomTheme: config.pandaCustomTheme,
        filterRules: config.filterRules,
      })
      await loadLiveAdmin(adminToken)
      return
    }
    setGroups((prev) =>
      prev.map((g) =>
        g.sub2GroupId === groupId ? { ...g, probeConfig: config } : g
      )
    )
  }

  const handleTriggerChannelProbe = async (
    groupId: number,
    channelId: number,
    suite: 'candy' | 'panda' = 'candy'
  ) => {
    const group = groups.find((g) => g.sub2GroupId === groupId)
    const channel = group?.channels.find((ch) => ch.id === channelId)
    if (!group || !channel) return

    setProbingChannelId(channelId)
    setActionBanner(null)
    try {
      if (isLiveBackend && adminToken) {
        const res = await hubApi.triggerChannelProbe(
          adminToken,
          channelId,
          suite
        )
        await loadLiveAdmin(adminToken)
        setActionBanner({
          type: res.verdict === 'pass' ? 'ok' : 'err',
          text: `${channel.name}（${suite === 'panda' ? '熊猫创作' : '糖果答题'}）完成：判定 ${res.verdict} · 得分 ${res.totalScore} · 思考 ${res.reasoningTokens} tok${res.errorMessage ? ` · ${res.errorMessage}` : ''}`,
        })
        return
      }
      await new Promise((r) => setTimeout(r, 600))
      const newRun = generateSimulatedChannelProbe(group, channel)
      setProbeRuns((prev) => [newRun, ...prev])
    } catch (err) {
      setActionBanner({
        type: 'err',
        text: `触发探测失败：${err instanceof Error ? err.message : String(err)}`,
      })
    } finally {
      setProbingChannelId(null)
    }
  }

  return (
    <div className='bg-surface min-h-screen transition-colors'>
      {!simulateEmbedded ? (
        <header className='bg-card-surface/90 sticky top-0 z-40 border-b backdrop-blur-md'>
          <div className='mx-auto flex max-w-7xl flex-wrap items-center justify-between gap-3 px-4 py-2.5 lg:px-6'>
            <div className='flex items-center gap-2.5'>
              <div className='flex h-8 w-8 items-center justify-center rounded-xl bg-emerald-600 text-white shadow-xs'>
                <ShieldCheck className='h-4 w-4' />
              </div>
              <div>
                <div className='flex items-center gap-2 text-sm font-semibold leading-none'>
                  <span>sub2-hub</span>
                  <span className='rounded-full border border-emerald-500/30 bg-emerald-500/10 px-1.5 py-0.5 text-[10px] font-medium text-emerald-700 dark:text-emerald-400'>
                    {isLiveBackend ? '实时后端模式' : 'UI 演示模式'}
                  </span>
                </div>
                <div className='text-muted-copy mt-0.5 text-[11px]'>
                  糖果动态推理 + 熊猫随机 SVG 视觉裁判防降智观测（去探活）
                </div>
              </div>
            </div>

            <div className='bg-muted-surface inline-flex rounded-xl border p-1'>
              <button
                type='button'
                onClick={() => setViewMode('embed')}
                className={cn(
                  'inline-flex items-center gap-1.5 rounded-lg px-3 py-1.5 text-xs font-medium transition-all',
                  viewMode === 'embed'
                    ? 'bg-card-surface text-foreground shadow-xs'
                    : 'text-muted-copy hover:text-foreground'
                )}
              >
                <ShieldCheck className='h-3.5 w-3.5 text-emerald-500' />
                对外嵌入页（new-api 用户视角）
              </button>
              <button
                type='button'
                onClick={() => setViewMode('admin')}
                className={cn(
                  'inline-flex items-center gap-1.5 rounded-lg px-3 py-1.5 text-xs font-medium transition-all',
                  viewMode === 'admin'
                    ? 'bg-card-surface text-foreground shadow-xs'
                    : 'text-muted-copy hover:text-foreground'
                )}
              >
                <LayoutDashboard className='h-3.5 w-3.5 text-sky-500' />
                对内管理后台（分组 → 上游渠道）
              </button>
            </div>

            <div className='flex items-center gap-2'>
              {viewMode === 'embed' && (
                <button
                  type='button'
                  onClick={() => setSimulateEmbedded(true)}
                  className='hover:bg-muted-surface inline-flex items-center gap-1.5 rounded-lg border px-2.5 py-1.5 text-xs font-medium'
                >
                  <Maximize2 className='h-3.5 w-3.5' />
                  纯净嵌入模式
                </button>
              )}
              <button
                type='button'
                onClick={() => setIsDark((d) => !d)}
                className='hover:bg-muted-surface inline-flex h-8 w-8 items-center justify-center rounded-lg border'
                aria-label='切换亮暗主题'
              >
                {isDark ? (
                  <Sun className='h-4 w-4 text-amber-400' />
                ) : (
                  <Moon className='h-4 w-4 text-slate-600' />
                )}
              </button>
            </div>
          </div>
        </header>
      ) : (
        <div className='fixed right-4 bottom-4 z-40 flex items-center gap-1.5'>
          <button
            type='button'
            onClick={() => setIsDark((d) => !d)}
            className='bg-card-surface hover:bg-muted-surface inline-flex h-8 w-8 items-center justify-center rounded-full border shadow-md'
            aria-label='切换亮暗主题'
          >
            {isDark ? (
              <Sun className='h-4 w-4 text-amber-400' />
            ) : (
              <Moon className='h-4 w-4 text-slate-600' />
            )}
          </button>
          {!initialEmbedded && (
            <button
              type='button'
              onClick={() => setSimulateEmbedded(false)}
              className='bg-card-surface hover:bg-muted-surface inline-flex items-center gap-1.5 rounded-full border px-3 py-1.5 text-xs font-medium shadow-md'
            >
              <Minimize2 className='h-3.5 w-3.5' />
              退出纯净嵌入预览
            </button>
          )}
        </div>
      )}

      {actionBanner && viewMode === 'admin' && (
        <div className='mx-auto max-w-7xl px-4 pt-3 lg:px-6'>
          <div
            className={cn(
              'flex items-center justify-between gap-3 rounded-xl border px-4 py-2.5 text-xs',
              actionBanner.type === 'ok'
                ? 'border-emerald-500/30 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300'
                : 'border-rose-500/35 bg-rose-500/10 text-rose-700 dark:text-rose-300'
            )}
          >
            <span>{actionBanner.text}</span>
            <button
              type='button'
              onClick={() => setActionBanner(null)}
              className='shrink-0 underline opacity-80 hover:opacity-100'
            >
              关闭
            </button>
          </div>
        </div>
      )}

      {viewMode === 'embed' ? (
        isLiveBackend && publicLoading ? (
          <div className='text-muted-copy mx-auto max-w-5xl px-4 py-16 text-center text-xs'>
            正在加载企业线路防降智观测数据...
          </div>
        ) : isLiveBackend && publicError ? (
          <div className='mx-auto mt-12 max-w-lg px-4'>
            <div className='bg-card-surface flex items-start gap-3 rounded-2xl border border-rose-500/30 p-5 text-xs'>
              <AlertCircle className='mt-0.5 h-4 w-4 shrink-0 text-rose-500' />
              <div className='space-y-1'>
                <div className='font-semibold'>无法获取实时观测数据</div>
                <div className='text-muted-copy'>{publicError}</div>
              </div>
            </div>
          </div>
        ) : (
          <EmbedLineQualityPage
            lines={publicSummaries}
            embedded={simulateEmbedded}
          />
        )
      ) : isLiveBackend && (!adminToken || adminAuthError) ? (
        <div className='mx-auto mt-16 max-w-md px-4'>
          <div className='bg-card-surface space-y-4 rounded-2xl border p-6 shadow-xs'>
            <div className='flex items-center gap-2 text-base font-semibold'>
              <KeyRound className='h-4 w-4 text-emerald-500' />
              登录 sub2-hub 管理后台
            </div>
            <p className='text-muted-copy text-xs leading-relaxed'>
              请输入部署环境变量 <code className='font-mono'>ADMIN_TOKEN</code>{' '}
              对应的管理员口令，以管理 sub2api 只读数据源、分组策略与视觉裁判配置。
            </p>
            <input
              type='password'
              value={tokenInput}
              onChange={(e) => setTokenInput(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === 'Enter') void handleAdminLogin()
              }}
              placeholder='输入 ADMIN_TOKEN'
              className='bg-surface w-full rounded-lg border px-3 py-2 font-mono text-xs outline-none focus:border-emerald-500'
            />
            {adminAuthError && (
              <div className='text-xs text-rose-500'>{adminAuthError}</div>
            )}
            <button
              type='button'
              onClick={() => void handleAdminLogin()}
              className='w-full rounded-lg bg-emerald-600 py-2 text-xs font-medium text-white hover:bg-emerald-500'
            >
              进入管理后台
            </button>
          </div>
        </div>
      ) : (
        <AdminConsolePage
          groups={groups}
          virtualLines={virtualLines}
          publicSummaries={publicSummaries}
          probeRuns={probeRuns}
          sources={sources}
          visionJudge={visionJudge}
          errorLogs={MOCK_SUB2_ERROR_LOGS}
          probingChannelId={probingChannelId}
          isLiveBackend={isLiveBackend}
          onSaveSource={async (payload) => {
            await hubApi.upsertSource(adminToken, payload)
            await loadLiveAdmin(adminToken)
          }}
          onSyncSource={async (sourceId) => {
            await hubApi.syncSource(adminToken, sourceId)
            await loadLiveAdmin(adminToken)
          }}
          onSaveVisionJudge={async (payload) => {
            await hubApi.updateVisionJudge(adminToken, payload)
            await loadLiveAdmin(adminToken)
          }}
          onCreateVirtualLine={async (payload) => {
            if (isLiveBackend && adminToken) {
              await hubApi.upsertVirtualLine(adminToken, payload)
              await loadLiveAdmin(adminToken)
              await loadLivePublic()
            }
          }}
          onToggleChannelProbe={handleToggleChannelProbe}
          onToggleChannelExcludePublic={handleToggleChannelExcludePublic}
          onToggleVirtualLinePublic={handleToggleVirtualLinePublic}
          onUpdateChannelWeight={handleUpdateChannelWeight}
          onUpdateGroupConfig={handleUpdateGroupConfig}
          onTriggerChannelProbe={handleTriggerChannelProbe}
          onSwitchToEmbedPreview={() => setViewMode('embed')}
        />
      )}
    </div>
  )
}
