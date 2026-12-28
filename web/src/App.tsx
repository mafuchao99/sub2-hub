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
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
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
  SVGPromptSelectionMode,
  SVGPromptsOverviewDTO,
  Sub2Group,
  Sub2SourceConfig,
  VirtualLineConfig,
  VisionJudgeConfigDTO,
} from '@/types/monitor'

const DEFAULT_SVG_PROMPTS_OVERVIEW: SVGPromptsOverviewDTO = {
  config: {
    selectionMode: 'random_all',
    selectedPromptIds: [],
    fixedPromptId: 0,
    sequentialCursor: 0,
  },
  items: [],
}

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
    hasArtwork:
      typeof raw.hasArtwork === 'boolean' ? raw.hasArtwork : undefined,
    model: String(raw.model ?? ''),
    effectiveModel: raw.effectiveModel ? String(raw.effectiveModel) : undefined,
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
    errorMessage: raw.errorMessage ? String(raw.errorMessage) : undefined,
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
            sceneSubtitle: String(panda.scene_subtitle ?? ''),
            requiredProps: String(panda.required_props ?? ''),
            elementsCount: Number(panda.elements_count ?? 0),
            judgeUsed: Boolean(panda.judge_used),
            judgeModel: String(panda.judge_model ?? ''),
            judgeReason: String(panda.judge_reason ?? ''),
            note: String(panda.note ?? raw.errorMessage ?? ''),
            checks: Array.isArray(panda.checks)
              ? (panda.checks as ProbeRunRecord['pandaSnapshot'] extends {
                  checks?: infer C
                }
                  ? C
                  : never)
              : [],
          },
        }
      : {}),
  }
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
  const [adminPublicSummaries, setAdminPublicSummaries] = useState<
    PublicVirtualLineSummary[] | null
  >(null)

  const [sources, setSources] = useState<Sub2SourceConfig[]>(
    allowDemoFallback ? INITIAL_SUB2_SOURCES : []
  )
  const [visionJudge, setVisionJudge] =
    useState<VisionJudgeConfigDTO>(INITIAL_VISION_JUDGE)
  const [svgPrompts, setSvgPrompts] = useState<SVGPromptsOverviewDTO>(
    DEFAULT_SVG_PROMPTS_OVERVIEW
  )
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
  const [probingTarget, setProbingTarget] = useState<{
    channelId: number
    suite: 'candy' | 'panda'
  } | null>(null)
  const adminTokenRef = useRef(adminToken)
  adminTokenRef.current = adminToken
  const publicReqSeqRef = useRef(0)
  const publicAbortRef = useRef<AbortController | null>(null)
  const adminReqSeqRef = useRef(0)
  const lastAdminLoadedTokenRef = useRef<string>('')
  const weightTimersRef = useRef<Map<number, ReturnType<typeof setTimeout>>>(
    new Map()
  )
  const weightPendingRef = useRef<Map<number, number>>(new Map())
  const weightInFlightRef = useRef<Map<number, number>>(new Map())
  const weightCommittedRef = useRef<Map<number, { weight: number; seq: number }>>(
    new Map()
  )
  const weightNeedsRefreshRef = useRef(false)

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

  const loadLivePublic = useCallback(
    async (overrideAdminToken?: string) => {
      const seq = ++publicReqSeqRef.current
      publicAbortRef.current?.abort()
      const controller = new AbortController()
      publicAbortRef.current = controller

      setPublicLoading(true)
      setPublicError('')
      try {
        const res = await hubApi.getPublicLines(embedToken, controller.signal)
        if (seq !== publicReqSeqRef.current) return
        setIsLiveBackend(true)
        setLivePublicLines((res.lines ?? []) as PublicVirtualLineSummary[])
      } catch (err) {
        if (controller.signal.aborted || seq !== publicReqSeqRef.current) return
        const errMsg =
          err instanceof Error ? err.message : '无法加载企业线路观测数据'
        const effectiveAdminToken =
          overrideAdminToken ?? adminTokenRef.current
        const isMissingEmbedToken =
          errMsg.trim().toLowerCase() === 'missing embed_token'

        // Issue a short-lived preview token at most ONCE per explicit load when no URL embed_token was provided.
        if (
          !embedToken &&
          isMissingEmbedToken &&
          effectiveAdminToken &&
          !initialEmbedded
        ) {
          try {
            const issued = await hubApi.issueEmbedToken(
              effectiveAdminToken,
              600,
              controller.signal
            )
            const res = await hubApi.getPublicLines(
              issued.embedToken,
              controller.signal
            )
            if (seq !== publicReqSeqRef.current) return
            setIsLiveBackend(true)
            setLivePublicLines((res.lines ?? []) as PublicVirtualLineSummary[])
            setPublicError('')
            return
          } catch (previewErr) {
            if (controller.signal.aborted || seq !== publicReqSeqRef.current)
              return
            if (!allowDemoFallback) {
              setIsLiveBackend(true)
              setLivePublicLines([])
              setPublicError(
                previewErr instanceof Error
                  ? `${errMsg}（管理员预览签发失败：${previewErr.message}）`
                  : errMsg
              )
              return
            }
          }
        }
        if (allowDemoFallback) {
          setIsLiveBackend(false)
        } else {
          setIsLiveBackend(true)
          setLivePublicLines([])
          setPublicError(errMsg)
        }
      } finally {
        if (seq === publicReqSeqRef.current) {
          setPublicLoading(false)
        }
      }
    },
    [embedToken, initialEmbedded, allowDemoFallback]
  )

  const loadLiveAdmin = useCallback(async (token: string): Promise<boolean> => {
    if (!token) return false
    const seq = ++adminReqSeqRef.current
    try {
      const data = await hubApi.getAdminOverview(token)
      if (seq !== adminReqSeqRef.current) return false
      lastAdminLoadedTokenRef.current = token
      setAdminAuthError('')
      setIsLiveBackend(true)
      if (Array.isArray(data.sources)) {
        setSources(data.sources as Sub2SourceConfig[])
      }
      if (Array.isArray(data.groups)) {
        setGroups(
          (data.groups as Sub2Group[]).map((g) => ({
            ...g,
            enabled: g.enabled ?? true,
            newapiChannelIds: g.newapiChannelIds ?? [],
            channels: (g.channels ?? []).map((ch) => {
              // Preserve local optimistic weight if a drag/PATCH is active or if this GET started before the PATCH committed.
              const pendingW = weightPendingRef.current.get(ch.id)
              const inFlightW = weightInFlightRef.current.get(ch.id)
              const committed = weightCommittedRef.current.get(ch.id)
              let effectiveWeight = ch.weight
              if (pendingW !== undefined) {
                effectiveWeight = pendingW
              } else if (inFlightW !== undefined) {
                effectiveWeight = inFlightW
              } else if (committed !== undefined) {
                if (seq > committed.seq) {
                  weightCommittedRef.current.delete(ch.id)
                } else {
                  effectiveWeight = committed.weight
                }
              }
              return {
                ...ch,
                weight: effectiveWeight,
                timeline24h: ch.timeline24h ?? [],
                redFlags: ch.redFlags ?? [],
              }
            }),
          }))
        )
      }
      if (Array.isArray(data.virtualLines)) {
        setVirtualLines(data.virtualLines as VirtualLineConfig[])
      }
      if (Array.isArray(data.publicSummaries)) {
        setAdminPublicSummaries(
          data.publicSummaries as PublicVirtualLineSummary[]
        )
      }
      if (Array.isArray(data.probeRuns)) {
        setProbeRuns(
          (data.probeRuns as Record<string, unknown>[]).map(mapBackendProbeRun)
        )
      }
      if (data.visionJudge) {
        setVisionJudge(data.visionJudge as VisionJudgeConfigDTO)
      }
      if (data.svgPrompts) {
        setSvgPrompts(data.svgPrompts as SVGPromptsOverviewDTO)
      }
      return true
    } catch (err) {
      if (seq !== adminReqSeqRef.current) return false
      setAdminAuthError(
        err instanceof Error ? err.message : '管理员口令校验失败'
      )
      return false
    }
  }, [])

  useEffect(() => {
    void loadLivePublic()
    return () => {
      publicAbortRef.current?.abort()
      for (const timer of weightTimersRef.current.values()) {
        clearTimeout(timer)
      }
      weightTimersRef.current.clear()
    }
  }, [loadLivePublic])

  useEffect(() => {
    if (
      viewMode === 'admin' &&
      isLiveBackend &&
      adminToken &&
      lastAdminLoadedTokenRef.current !== adminToken
    ) {
      void loadLiveAdmin(adminToken)
    }
  }, [viewMode, isLiveBackend, adminToken, loadLiveAdmin])

  const handleFetchRunArtwork = useCallback(
    async (runUid: string, signal?: AbortSignal) => {
      if (!isLiveBackend || !adminToken) return null
      return hubApi.getRunArtwork(adminToken, runUid, signal)
    },
    [isLiveBackend, adminToken]
  )

  const mockPublicSummaries = useMemo(
    () => computePublicVirtualLines(virtualLines, groups),
    [virtualLines, groups]
  )

  const publicSummaries = isLiveBackend
    ? (livePublicLines ?? [])
    : mockPublicSummaries

  const adminSidebarSummaries = isLiveBackend
    ? (adminPublicSummaries ?? livePublicLines ?? [])
    : mockPublicSummaries

  const handleAdminLogin = async () => {
    const trimmed = tokenInput.trim()
    if (!trimmed) return
    const ok = await loadLiveAdmin(trimmed)
    if (ok) {
      setStoredAdminToken(trimmed)
      setAdminToken(trimmed)
      void loadLivePublic(trimmed)
    }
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
    policyId: number,
    channelId: number
  ) => {
    const group = groups.find(
      (g) => g.id === policyId || g.channels.some((c) => c.id === channelId)
    )
    const ch = group?.channels.find((c) => c.id === channelId)
    if (!group || !ch) return
    const nextVal = !ch.probeEnabled

    if (isLiveBackend && adminToken) {
      await hubApi.updateChannel(adminToken, channelId, {
        probeEnabled: nextVal,
      })
      await loadLiveAdmin(adminToken)
      await loadLivePublic(adminToken)
      return
    }

    setGroups((prev) =>
      prev.map((g) =>
        g.id !== group.id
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
    policyId: number,
    channelId: number
  ) => {
    const group = groups.find(
      (g) => g.id === policyId || g.channels.some((c) => c.id === channelId)
    )
    const ch = group?.channels.find((c) => c.id === channelId)
    if (!group || !ch) return
    const nextVal = !ch.excludedFromPublic

    if (isLiveBackend && adminToken) {
      await hubApi.updateChannel(adminToken, channelId, {
        excludedFromPublic: nextVal,
      })
      await loadLiveAdmin(adminToken)
      await loadLivePublic(adminToken)
      return
    }

    setGroups((prev) =>
      prev.map((g) =>
        g.id !== group.id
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

  const flushChannelWeight = useCallback(
    async (channelId: number) => {
      if (weightInFlightRef.current.has(channelId)) return
      try {
        while (weightPendingRef.current.has(channelId)) {
          const staleTimer = weightTimersRef.current.get(channelId)
          if (staleTimer) {
            clearTimeout(staleTimer)
            weightTimersRef.current.delete(channelId)
          }
          const nextWeight = weightPendingRef.current.get(channelId)!
          weightPendingRef.current.delete(channelId)
          weightInFlightRef.current.set(channelId, nextWeight)
          const token = adminTokenRef.current
          if (!token) break
          await hubApi.updateChannel(token, channelId, { weight: nextWeight })
          weightCommittedRef.current.set(channelId, {
            weight: nextWeight,
            seq: ++adminReqSeqRef.current,
          })
          weightNeedsRefreshRef.current = true
        }
      } catch (err) {
        setActionBanner({
          type: 'err',
          text: `更新渠道权重失败：${err instanceof Error ? err.message : String(err)}`,
        })
      } finally {
        weightInFlightRef.current.delete(channelId)
        if (weightPendingRef.current.has(channelId)) {
          void flushChannelWeight(channelId)
        } else if (
          weightNeedsRefreshRef.current &&
          adminTokenRef.current &&
          weightInFlightRef.current.size === 0 &&
          weightPendingRef.current.size === 0 &&
          weightTimersRef.current.size === 0
        ) {
          weightNeedsRefreshRef.current = false
          const token = adminTokenRef.current
          void loadLiveAdmin(token)
          void loadLivePublic(token)
        }
      }
    },
    [loadLiveAdmin, loadLivePublic]
  )

  const handleUpdateChannelWeight = async (
    policyId: number,
    channelId: number,
    weight: number
  ) => {
    const targetGroup = groups.find(
      (g) => g.id === policyId || g.channels.some((c) => c.id === channelId)
    )
    setGroups((prev) =>
      prev.map((g) =>
        targetGroup && g.id !== targetGroup.id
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
      weightPendingRef.current.set(channelId, weight)
      const prevTimer = weightTimersRef.current.get(channelId)
      if (prevTimer) clearTimeout(prevTimer)
      const timer = setTimeout(() => {
        weightTimersRef.current.delete(channelId)
        void flushChannelWeight(channelId)
      }, 250)
      weightTimersRef.current.set(channelId, timer)
    }
  }

  const handleUpdateGroupConfig = async (
    policyId: number,
    config: GroupProbeConfig,
    enabled?: boolean
  ) => {
    const group = groups.find((g) => g.id === policyId)
    if (isLiveBackend && adminToken && group) {
      await hubApi.updateGroupPolicy(adminToken, group.id, {
        ...(enabled !== undefined ? { enabled } : {}),
        targetModel: config.targetModel,
        apiMode: config.apiMode,
        reasoningEffort: config.reasoningEffort,
        minReasoningTokens: config.minReasoningTokens,
        scheduleMode: config.scheduleMode,
        intervalMinutes: config.intervalMinutes,
        windowStart: config.windowStart,
        windowEnd: config.windowEnd,
        fixedTimes: config.fixedTimes,
        candyPacingMode: config.candyPacingMode ?? 'stagger',
        enablePandaProbe: config.enablePandaProbe,
        pandaIntervalMinutes: config.pandaIntervalMinutes,
        pandaSampleMode: config.pandaSampleMode ?? 'rotate',
        pandaCustomTheme: config.pandaCustomTheme,
        filterRules: config.filterRules,
      })
      await loadLiveAdmin(adminToken)
      await loadLivePublic(adminToken)
      setActionBanner({
        type: 'ok',
        text: `${group.displayAlias} 分组策略已保存`,
      })
      return
    }
    setGroups((prev) =>
      prev.map((g) =>
        g.id === policyId
          ? {
              ...g,
              ...(enabled !== undefined ? { enabled } : {}),
              probeConfig: config,
            }
          : g
      )
    )
  }

  const handleToggleGroupEnabled = async (policyId: number) => {
    const group = groups.find((g) => g.id === policyId)
    if (!group) return
    const nextEnabled = !(group.enabled ?? true)
    if (isLiveBackend && adminToken) {
      try {
        await hubApi.updateGroupPolicy(adminToken, group.id, {
          enabled: nextEnabled,
        })
        await loadLiveAdmin(adminToken)
        await loadLivePublic(adminToken)
        setActionBanner({
          type: 'ok',
          text: `${group.displayAlias} 已${nextEnabled ? '恢复自动定时探测' : '暂停自动定时探测（后续调度与排队任务停止，已在途请求不受影响；仍可手动测糖果/测 SVG）'}`,
        })
      } catch (err) {
        setActionBanner({
          type: 'err',
          text: `切换分组自动探测状态失败：${err instanceof Error ? err.message : String(err)}`,
        })
      }
      return
    }
    setGroups((prev) =>
      prev.map((g) =>
        g.id === policyId ? { ...g, enabled: nextEnabled } : g
      )
    )
  }

  const handleTriggerChannelProbe = async (
    policyId: number,
    channelId: number,
    suite: 'candy' | 'panda' = 'candy'
  ) => {
    const group = groups.find(
      (g) => g.id === policyId || g.channels.some((ch) => ch.id === channelId)
    )
    const channel = group?.channels.find((ch) => ch.id === channelId)
    if (!group || !channel) return

    setProbingTarget({ channelId, suite })
    setActionBanner(null)
    const suiteLabel = suite === 'panda' ? 'SVG 创作' : '糖果答题'
    try {
      if (isLiveBackend && adminToken) {
        const res = await hubApi.triggerChannelProbe(
          adminToken,
          channelId,
          suite,
          true,
          true
        )

        if (res.jobId && res.status === 'running') {
          setActionBanner({
            type: 'ok',
            text: `已在后台启动 ${channel.name}（${suiteLabel}）探测，正在等待上游完成...`,
          })
          const startedAt = Date.now()
          const maxWaitMs = 420_000
          let finalJob: Awaited<ReturnType<typeof hubApi.getProbeJob>> | null =
            null
          while (Date.now() - startedAt < maxWaitMs) {
            await new Promise((r) => setTimeout(r, 2000))
            const job = await hubApi.getProbeJob(adminToken, res.jobId)
            if (job.status === 'running') {
              const sec = Math.max(1, Math.round(job.elapsedMs / 1000))
              setActionBanner({
                type: 'ok',
                text: `正在后台执行 ${channel.name}（${suiteLabel}）探测，已耗时 ${sec}s...`,
              })
              continue
            }
            finalJob = job
            break
          }
          await loadLiveAdmin(adminToken)
          await loadLivePublic(adminToken)

          if (!finalJob) {
            setActionBanner({
              type: 'err',
              text: `${channel.name}（${suiteLabel}）探测仍在后台运行，请稍后刷新「探测流水」查看完整记录`,
            })
            return
          }
          if (finalJob.status === 'error') {
            setActionBanner({
              type: 'err',
              text: `${channel.name}（${suiteLabel}）触发失败：${finalJob.errorMessage || '未知错误'}`,
            })
            return
          }
          setActionBanner({
            type: finalJob.verdict === 'pass' ? 'ok' : 'err',
            text: `${channel.name}（${suiteLabel}）完成：判定 ${finalJob.verdict} · 得分 ${finalJob.totalScore ?? 0} · 思考 ${finalJob.reasoningTokens ?? 0} tok${finalJob.errorMessage ? ` · ${finalJob.errorMessage}` : ''}`,
          })
          return
        }

        await loadLiveAdmin(adminToken)
        await loadLivePublic(adminToken)
        setActionBanner({
          type: res.verdict === 'pass' ? 'ok' : 'err',
          text: `${channel.name}（${suiteLabel}）完成：判定 ${res.verdict} · 得分 ${res.totalScore ?? 0} · 思考 ${res.reasoningTokens ?? 0} tok${res.errorMessage ? ` · ${res.errorMessage}` : ''}`,
        })
        return
      }
      await new Promise((r) => setTimeout(r, 600))
      const newRun = generateSimulatedChannelProbe(group, channel, suite)
      setProbeRuns((prev) => [newRun, ...prev])
    } catch (err) {
      if (isLiveBackend && adminToken) {
        void loadLiveAdmin(adminToken)
      }
      setActionBanner({
        type: 'err',
        text: `触发探测失败：${err instanceof Error ? err.message : String(err)}`,
      })
    } finally {
      setProbingTarget(null)
    }
  }

  return (
    <div className='bg-surface min-h-screen transition-colors'>
      {!simulateEmbedded ? (
        <header className='bg-card-surface/90 sticky top-0 z-40 border-b backdrop-blur-md'>
          <div className='mx-auto flex max-w-[1400px] flex-wrap items-center justify-between gap-3 px-4 py-2.5 lg:px-6'>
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
                  糖果动态推理 + 随机动态 SVG 视觉裁判防降智观测（去探活）
                </div>
              </div>
            </div>

            <div className='bg-muted-surface inline-flex gap-0.5 rounded-xl border p-1'>
              <button
                type='button'
                onClick={() => {
                  setViewMode('embed')
                  if (isLiveBackend) {
                    void loadLivePublic(adminTokenRef.current)
                  }
                }}
                className={cn(
                  'inline-flex items-center gap-1.5 rounded-lg px-3 py-1.5 text-xs font-medium',
                  viewMode === 'embed'
                    ? 'bg-card-surface text-foreground shadow-xs ring-1 ring-slate-900/5 dark:ring-white/10'
                    : 'text-muted-copy hover:bg-white/75 hover:text-foreground hover:shadow-2xs dark:hover:bg-slate-800/80'
                )}
              >
                <ShieldCheck className='h-3.5 w-3.5 text-emerald-500' />
                对外嵌入页（new-api 用户视角）
              </button>
              <button
                type='button'
                onClick={() => {
                  setViewMode('admin')
                  if (isLiveBackend && adminTokenRef.current) {
                    void loadLiveAdmin(adminTokenRef.current)
                  }
                }}
                className={cn(
                  'inline-flex items-center gap-1.5 rounded-lg px-3 py-1.5 text-xs font-medium',
                  viewMode === 'admin'
                    ? 'bg-card-surface text-foreground shadow-xs ring-1 ring-slate-900/5 dark:ring-white/10'
                    : 'text-muted-copy hover:bg-white/75 hover:text-foreground hover:shadow-2xs dark:hover:bg-slate-800/80'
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
        <div className='mx-auto max-w-[1400px] px-4 pt-3 lg:px-6'>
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
              <div className='space-y-2'>
                <div className='font-semibold'>无法获取实时观测数据</div>
                <div className='text-muted-copy font-mono'>{publicError}</div>
                {publicError.includes('embed_token') && (
                  <p className='text-muted-copy leading-relaxed'>
                    当前服务端已开启{' '}
                    <code className='font-mono'>REQUIRE_EMBED_TOKEN=true</code>{' '}
                    嵌入鉴权：需通过 new-api 嵌入链接携带{' '}
                    <code className='font-mono'>embed_token</code>{' '}
                    访问，或登录管理后台预览；若希望公开访问请在{' '}
                    <code className='font-mono'>.env</code> 中将{' '}
                    <code className='font-mono'>REQUIRE_EMBED_TOKEN</code> 设为{' '}
                    <code className='font-mono'>false</code>。
                  </p>
                )}
                {!simulateEmbedded && (
                  <div className='flex flex-wrap items-center gap-2 pt-1'>
                    <button
                      type='button'
                      onClick={() => void loadLivePublic(adminToken)}
                      className='hover:bg-muted-surface rounded-lg border px-3 py-1.5 text-xs font-medium'
                    >
                      重新加载
                    </button>
                    <button
                      type='button'
                      onClick={() => setViewMode('admin')}
                      className='rounded-lg bg-emerald-600 px-3 py-1.5 text-xs font-medium text-white hover:bg-emerald-500'
                    >
                      前往管理后台登录预览
                    </button>
                  </div>
                )}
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
          publicSummaries={adminSidebarSummaries}
          probeRuns={probeRuns}
          sources={sources}
          visionJudge={visionJudge}
          svgPrompts={svgPrompts}
          errorLogs={MOCK_SUB2_ERROR_LOGS}
          probingTarget={probingTarget}
          isLiveBackend={isLiveBackend}
          onCreateSvgPrompt={async (payload) => {
            if (isLiveBackend && adminToken) {
              const next = await hubApi.createSvgPrompt(adminToken, payload)
              setSvgPrompts(next)
              return
            }
            const now = new Date().toISOString()
            setSvgPrompts((prev) => {
              const maxId = prev.items.reduce((m, p) => Math.max(m, p.id), 0)
              return {
                ...prev,
                items: [
                  ...prev.items,
                  {
                    id: maxId + 1,
                    title: payload.title || payload.content.slice(0, 20),
                    content: payload.content,
                    enabled: payload.enabled ?? true,
                    sortOrder: (prev.items.length + 1) * 10,
                    createdAt: now,
                    updatedAt: now,
                  },
                ],
              }
            })
          }}
          onUpdateSvgPrompt={async (id, payload) => {
            if (isLiveBackend && adminToken) {
              const next = await hubApi.updateSvgPrompt(adminToken, id, payload)
              setSvgPrompts(next)
              return
            }
            setSvgPrompts((prev) => ({
              ...prev,
              items: prev.items.map((item) =>
                item.id === id ? { ...item, ...payload } : item
              ),
            }))
          }}
          onDeleteSvgPrompt={async (id) => {
            if (isLiveBackend && adminToken) {
              const next = await hubApi.deleteSvgPrompt(adminToken, id)
              setSvgPrompts(next)
              return
            }
            setSvgPrompts((prev) => ({
              config: {
                ...prev.config,
                selectedPromptIds: prev.config.selectedPromptIds.filter(
                  (pid) => pid !== id
                ),
                fixedPromptId:
                  prev.config.fixedPromptId === id
                    ? 0
                    : prev.config.fixedPromptId,
              },
              items: prev.items.filter((item) => item.id !== id),
            }))
          }}
          onUpdateSvgPromptConfig={async (payload: {
            selectionMode?: SVGPromptSelectionMode
            selectedPromptIds?: number[]
            fixedPromptId?: number
            resetCursor?: boolean
          }) => {
            if (isLiveBackend && adminToken) {
              const next = await hubApi.updateSvgPromptConfig(
                adminToken,
                payload
              )
              setSvgPrompts(next)
              return
            }
            setSvgPrompts((prev) => ({
              ...prev,
              config: {
                ...prev.config,
                selectionMode:
                  payload.selectionMode ?? prev.config.selectionMode,
                selectedPromptIds:
                  payload.selectedPromptIds ?? prev.config.selectedPromptIds,
                fixedPromptId:
                  payload.fixedPromptId ?? prev.config.fixedPromptId,
                sequentialCursor: payload.resetCursor
                  ? 0
                  : prev.config.sequentialCursor,
              },
            }))
          }}
          onReorderSvgPrompts={async (ids) => {
            if (isLiveBackend && adminToken) {
              const next = await hubApi.reorderSvgPrompts(adminToken, ids)
              setSvgPrompts(next)
              return
            }
            setSvgPrompts((prev) => {
              const byId = new Map(prev.items.map((p) => [p.id, p]))
              const ordered = ids
                .map((id, idx) => {
                  const found = byId.get(id)
                  return found ? { ...found, sortOrder: (idx + 1) * 10 } : null
                })
                .filter((x): x is NonNullable<typeof x> => x !== null)
              return { ...prev, items: ordered }
            })
          }}
          onResetDefaultSvgPrompts={async () => {
            if (isLiveBackend && adminToken) {
              const next = await hubApi.resetDefaultSvgPrompts(adminToken)
              setSvgPrompts(next)
            }
          }}
          onFetchRunArtwork={handleFetchRunArtwork}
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
              await loadLivePublic(adminToken)
            }
          }}
          onToggleChannelProbe={handleToggleChannelProbe}
          onToggleChannelExcludePublic={handleToggleChannelExcludePublic}
          onToggleVirtualLinePublic={handleToggleVirtualLinePublic}
          onUpdateChannelWeight={handleUpdateChannelWeight}
          onUpdateGroupConfig={handleUpdateGroupConfig}
          onToggleGroupEnabled={handleToggleGroupEnabled}
          onTriggerChannelProbe={handleTriggerChannelProbe}
          onSwitchToEmbedPreview={() => {
            if (isLiveBackend && adminToken) {
              void loadLivePublic(adminToken)
            }
            setViewMode('embed')
          }}
        />
      )}
    </div>
  )
}
