import {
  AlertCircle,
  KeyRound,
  LayoutDashboard,
  LogOut,
  Maximize2,
  Minimize2,
  Moon,
  ShieldCheck,
  Sun,
} from 'lucide-react'
import {
  Suspense,
  lazy,
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
} from 'react'
import { computePublicVirtualLines } from '@/lib/aggregator'
import {
  ApiError,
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
import { EmbedLineQualityPage } from '@/pages/embed/EmbedLineQualityPage'
import type {
  ActiveManualProbeJob,
  GroupProbeConfig,
  PandaArtworkSample,
  ProbeRunRecord,
  PublicVirtualLineSummary,
  SVGPromptSelectionMode,
  SVGPromptsOverviewDTO,
  SVGReviewStatus,
  SVGReviewsResponseDTO,
  Sub2Group,
  Sub2SourceConfig,
  VirtualLineConfig,
  VisionJudgeConfigDTO,
} from '@/types/monitor'

// P1-28: Code-split AdminConsolePage so lightweight public iframe embed loads faster.
const AdminConsolePage = lazy(() =>
  import('@/pages/admin/AdminConsolePage').then((m) => ({
    default: m.AdminConsolePage,
  }))
)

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
    firstTokenMs:
      typeof raw.firstTokenMs === 'number' ? raw.firstTokenMs : undefined,
    totalMs: Number(raw.totalMs ?? 0),
    httpStatus: Number(raw.httpStatus ?? 0),
    redFlags: Array.isArray(raw.redFlags) ? (raw.redFlags as string[]) : [],
    errorMessage: raw.errorMessage ? String(raw.errorMessage) : undefined,
    promptId:
      typeof raw.promptId === 'number' && raw.promptId > 0
        ? raw.promptId
        : undefined,
    promptTitle: raw.promptTitle ? String(raw.promptTitle) : undefined,
    reviewGroupId: raw.reviewGroupId ? String(raw.reviewGroupId) : undefined,
    attemptNo:
      typeof raw.attemptNo === 'number' && raw.attemptNo > 0
        ? raw.attemptNo
        : undefined,
    parentRunUid: raw.parentRunUid ? String(raw.parentRunUid) : undefined,
    reviewStatus: raw.reviewStatus
      ? (String(raw.reviewStatus) as SVGReviewStatus)
      : undefined,
    reviewReason: raw.reviewReason ? String(raw.reviewReason) : undefined,
    reviewedAt: raw.reviewedAt ? String(raw.reviewedAt) : undefined,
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
  const [adminLoadError, setAdminLoadError] = useState<string>('')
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
  const [pendingSvgReviewCount, setPendingSvgReviewCount] = useState<number>(0)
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
  // P1-25: Track active manual probes per channel so concurrent manual probes never clobber each other.
  const [probingJobs, setProbingJobs] = useState<
    Record<number, ActiveManualProbeJob>
  >({})
  const adminTokenRef = useRef(adminToken)
  adminTokenRef.current = adminToken
  const publicReqSeqRef = useRef(0)
  const publicAbortRef = useRef<AbortController | null>(null)
  // R3-M02: Track whether current public load or preview state relied on an admin session so logout cancels/wipes it
  // without disturbing independent URL embed_token views.
  const publicAdminPreviewRef = useRef(false)
  const previewEmbedTokenRef = useRef<string>('')
  const adminReqSeqRef = useRef(0)
  // R2-M01: Monotonic session epoch bumped on logout/login so in-flight PATCH/save requests completing
  // after logout NEVER invoke loadLiveAdmin with a stale token or mutate wiped admin state.
  const adminSessionEpochRef = useRef(0)
  const adminAbortRef = useRef<AbortController | null>(null)
  const probePollControllersRef = useRef<Map<number, AbortController>>(new Map())
  const lastAdminLoadedTokenRef = useRef<string>('')
  const weightTimersRef = useRef<Map<number, ReturnType<typeof setTimeout>>>(
    new Map()
  )
  const weightPendingRef = useRef<Map<number, number>>(new Map())
  const weightInFlightRef = useRef<Map<number, number>>(new Map())
  const weightCommittedRef = useRef<Map<number, { weight: number; seq: number }>>(
    new Map()
  )
  // R1-M07: Track last server-confirmed weight per channel for immediate optimistic rollback on PATCH failure.
  const weightConfirmedRef = useRef<Map<number, number>>(new Map())
  const weightNeedsRefreshRef = useRef(false)

  useEffect(() => {
    document.documentElement.classList.toggle('dark', isDark)
  }, [isDark])

  useEffect(() => {
    const onMessage = (event: MessageEvent) => {
      // P2-05: Only accept theme sync messages from the parent frame (or same origin) with valid payload.
      if (window.parent !== window && event.source !== window.parent) return
      if (
        event.data?.type === 'sub2hub:theme' &&
        (event.data.theme === 'dark' || event.data.theme === 'light')
      ) {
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
      const adminEpoch = adminSessionEpochRef.current
      const usingAdminPreview = Boolean(
        !embedToken && !initialEmbedded && (overrideAdminToken ?? adminTokenRef.current)
      )
      publicAdminPreviewRef.current = usingAdminPreview

      setPublicLoading(true)
      setPublicError('')
      try {
        const res = await hubApi.getPublicLines(embedToken, controller.signal)
        if (seq !== publicReqSeqRef.current) return
        publicAdminPreviewRef.current = false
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
        // R3-M02: Guard preview token issuance & writeback with adminSessionEpochRef so logout aborts cleanly.
        if (
          !embedToken &&
          isMissingEmbedToken &&
          effectiveAdminToken &&
          !initialEmbedded &&
          adminEpoch === adminSessionEpochRef.current &&
          Boolean(adminTokenRef.current)
        ) {
          publicAdminPreviewRef.current = true
          try {
            const issued = await hubApi.issueEmbedToken(
              effectiveAdminToken,
              600,
              controller.signal
            )
            if (
              controller.signal.aborted ||
              seq !== publicReqSeqRef.current ||
              adminEpoch !== adminSessionEpochRef.current
            )
              return
            previewEmbedTokenRef.current = issued.embedToken
            const res = await hubApi.getPublicLines(
              issued.embedToken,
              controller.signal
            )
            if (
              controller.signal.aborted ||
              seq !== publicReqSeqRef.current ||
              adminEpoch !== adminSessionEpochRef.current
            )
              return
            setIsLiveBackend(true)
            setLivePublicLines((res.lines ?? []) as PublicVirtualLineSummary[])
            setPublicError('')
            return
          } catch (previewErr) {
            if (
              controller.signal.aborted ||
              seq !== publicReqSeqRef.current ||
              adminEpoch !== adminSessionEpochRef.current
            )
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
    const epoch = adminSessionEpochRef.current
    const seq = ++adminReqSeqRef.current
    adminAbortRef.current?.abort()
    const controller = new AbortController()
    adminAbortRef.current = controller
    try {
      const data = await hubApi.getAdminOverview(token, controller.signal)
      if (
        controller.signal.aborted ||
        seq !== adminReqSeqRef.current ||
        epoch !== adminSessionEpochRef.current
      )
        return false
      lastAdminLoadedTokenRef.current = token
      setAdminAuthError('')
      setAdminLoadError('')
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
              weightConfirmedRef.current.set(ch.id, ch.weight)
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
      if (typeof data.pendingSvgReviewCount === 'number') {
        setPendingSvgReviewCount(data.pendingSvgReviewCount)
      }
      return true
    } catch (err) {
      if (
        controller.signal.aborted ||
        seq !== adminReqSeqRef.current ||
        epoch !== adminSessionEpochRef.current
      )
        return false
      // P1-26: Distinguish 401/403 auth errors from transient 5xx/network load failures.
      if (err instanceof ApiError && (err.status === 401 || err.status === 403)) {
        setAdminAuthError(err.message || '管理员口令无效或已过期')
      } else {
        setAdminLoadError(
          err instanceof Error ? err.message : '加载管理后台数据失败，请重试'
        )
      }
      return false
    }
  }, [])

  useEffect(() => {
    // P1-26: Avoid redundant /api/public/lines fetch on initial mount when opening /admin directly.
    if (viewMode === 'embed') {
      void loadLivePublic()
    }
    return () => {
      publicAbortRef.current?.abort()
      adminAbortRef.current?.abort()
      for (const ctrl of probePollControllersRef.current.values()) {
        ctrl.abort()
      }
      probePollControllersRef.current.clear()
      for (const timer of weightTimersRef.current.values()) {
        clearTimeout(timer)
      }
      weightTimersRef.current.clear()
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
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

  // P1-28: Skip mock aggregation completely in live backend mode to eliminate wasted work on every render.
  const mockPublicSummaries = useMemo(
    () => (isLiveBackend ? [] : computePublicVirtualLines(virtualLines, groups)),
    [isLiveBackend, virtualLines, groups]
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
      setTokenInput('')
    }
  }

  // R1-M05 / R2-M01 / R3-M02: Complete logout cleanup — bump session epoch, abort all in-flight admin/poll
  // and admin-initiated preview requests, clear timers, and wipe all admin memory state.
  const handleAdminLogout = () => {
    adminSessionEpochRef.current++
    adminReqSeqRef.current++
    adminAbortRef.current?.abort()
    if (!embedToken && publicAdminPreviewRef.current) {
      publicReqSeqRef.current++
      publicAbortRef.current?.abort()
      publicAdminPreviewRef.current = false
      previewEmbedTokenRef.current = ''
      setPublicLoading(false)
      setLivePublicLines(null)
    } else {
      previewEmbedTokenRef.current = ''
    }
    for (const ctrl of probePollControllersRef.current.values()) {
      ctrl.abort()
    }
    probePollControllersRef.current.clear()
    for (const timer of weightTimersRef.current.values()) {
      clearTimeout(timer)
    }
    weightTimersRef.current.clear()
    weightPendingRef.current.clear()
    weightInFlightRef.current.clear()
    weightCommittedRef.current.clear()
    weightConfirmedRef.current.clear()
    weightNeedsRefreshRef.current = false
    setProbingJobs({})
    setStoredAdminToken('')
    setAdminToken('')
    adminTokenRef.current = ''
    lastAdminLoadedTokenRef.current = ''
    setAdminAuthError('')
    setAdminLoadError('')
    setActionBanner(null)
    if (isLiveBackend) {
      setSources([])
      setGroups([])
      setVirtualLines([])
      setProbeRuns([])
      setAdminPublicSummaries(null)
      setVisionJudge(INITIAL_VISION_JUDGE)
      setSvgPrompts(DEFAULT_SVG_PROMPTS_OVERVIEW)
    setPendingSvgReviewCount(0)
    }
  }

  const handleToggleVirtualLinePublic = async (lineId: number) => {
    const target = virtualLines.find((l) => l.id === lineId)
    if (!target) return
    const nextVal = !target.visibleToPublic
    if (isLiveBackend && adminToken) {
      const epoch = adminSessionEpochRef.current
      try {
        await hubApi.patchVirtualLine(adminToken, lineId, {
          visibleToPublic: nextVal,
        })
        if (epoch !== adminSessionEpochRef.current) return
        await loadLiveAdmin(adminToken)
      } catch (err) {
        if (epoch !== adminSessionEpochRef.current) return
        setActionBanner({
          type: 'err',
          text: `切换线路公开状态失败：${err instanceof Error ? err.message : String(err)}`,
        })
      }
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
      const epoch = adminSessionEpochRef.current
      try {
        await hubApi.updateChannel(adminToken, channelId, {
          probeEnabled: nextVal,
        })
        if (epoch !== adminSessionEpochRef.current) return
        await loadLiveAdmin(adminToken)
      } catch (err) {
        if (epoch !== adminSessionEpochRef.current) return
        setActionBanner({
          type: 'err',
          text: `切换渠道探测开关失败：${err instanceof Error ? err.message : String(err)}`,
        })
      }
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
      const epoch = adminSessionEpochRef.current
      try {
        await hubApi.updateChannel(adminToken, channelId, {
          excludedFromPublic: nextVal,
        })
        if (epoch !== adminSessionEpochRef.current) return
        await loadLiveAdmin(adminToken)
      } catch (err) {
        if (epoch !== adminSessionEpochRef.current) return
        setActionBanner({
          type: 'err',
          text: `切换汇总排除状态失败：${err instanceof Error ? err.message : String(err)}`,
        })
      }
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
      const epoch = adminSessionEpochRef.current
      let hadError = false
      try {
        while (weightPendingRef.current.has(channelId)) {
          if (epoch !== adminSessionEpochRef.current) return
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
          if (epoch !== adminSessionEpochRef.current) return
          weightConfirmedRef.current.set(channelId, nextWeight)
          weightCommittedRef.current.set(channelId, {
            weight: nextWeight,
            seq: ++adminReqSeqRef.current,
          })
          weightNeedsRefreshRef.current = true
        }
      } catch (err) {
        if (epoch !== adminSessionEpochRef.current) return
        hadError = true
        weightCommittedRef.current.delete(channelId)
        // R1-M07: Immediately roll back to the last server-confirmed weight if no newer edit is pending.
        const confirmedW = weightConfirmedRef.current.get(channelId)
        if (confirmedW !== undefined && !weightPendingRef.current.has(channelId)) {
          setGroups((prev) =>
            prev.map((g) => ({
              ...g,
              channels: g.channels.map((ch) =>
                ch.id === channelId ? { ...ch, weight: confirmedW } : ch
              ),
            }))
          )
        }
        setActionBanner({
          type: 'err',
          text: `更新渠道权重失败${confirmedW !== undefined ? '（已回滚至最近确认值）' : ''}：${err instanceof Error ? err.message : String(err)}`,
        })
      } finally {
        weightInFlightRef.current.delete(channelId)
        if (epoch !== adminSessionEpochRef.current) return
        if (weightPendingRef.current.has(channelId)) {
          void flushChannelWeight(channelId)
        } else if (
          (hadError || weightNeedsRefreshRef.current) &&
          adminTokenRef.current &&
          weightInFlightRef.current.size === 0 &&
          weightPendingRef.current.size === 0 &&
          weightTimersRef.current.size === 0
        ) {
          weightNeedsRefreshRef.current = false
          const token = adminTokenRef.current
          void loadLiveAdmin(token)
        }
      }
    },
    [loadLiveAdmin]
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
      const epoch = adminSessionEpochRef.current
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
      if (epoch !== adminSessionEpochRef.current) return
      await loadLiveAdmin(adminToken)
      if (epoch !== adminSessionEpochRef.current) return
      await loadLivePublic(adminToken)
      if (epoch !== adminSessionEpochRef.current) return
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
      const epoch = adminSessionEpochRef.current
      try {
        await hubApi.updateGroupPolicy(adminToken, group.id, {
          enabled: nextEnabled,
        })
        if (epoch !== adminSessionEpochRef.current) return
        await loadLiveAdmin(adminToken)
        if (epoch !== adminSessionEpochRef.current) return
        await loadLivePublic(adminToken)
        if (epoch !== adminSessionEpochRef.current) return
        setActionBanner({
          type: 'ok',
          text: `${group.displayAlias} 已${nextEnabled ? '恢复自动定时探测' : '暂停自动定时探测（后续调度与排队任务停止，已在途请求不受影响；仍可手动测糖果/测 SVG）'}`,
        })
      } catch (err) {
        if (epoch !== adminSessionEpochRef.current) return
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

  const handleFetchPublicArtwork = useCallback(
    async (
      slug: string,
      runUid: string,
      signal?: AbortSignal
    ): Promise<PandaArtworkSample | null> => {
      if (!isLiveBackend) return null
      const tokenToUse = embedToken ?? (previewEmbedTokenRef.current || undefined)
      try {
        const res = await hubApi.getPublicArtwork(slug, runUid, tokenToUse, signal)
        return res.artwork ?? null
      } catch (err) {
        if (signal?.aborted) throw err
        const errMsg = err instanceof Error ? err.message : ''
        const isAuthRetryable =
          errMsg.trim().toLowerCase() === 'missing embed_token' ||
          errMsg.trim().toLowerCase().includes('embed_token')
        const effectiveAdminToken = adminTokenRef.current
        const adminEpoch = adminSessionEpochRef.current
        if (
          !embedToken &&
          !initialEmbedded &&
          effectiveAdminToken &&
          isAuthRetryable
        ) {
          const issued = await hubApi.issueEmbedToken(
            effectiveAdminToken,
            600,
            signal
          )
          if (signal?.aborted || adminEpoch !== adminSessionEpochRef.current) {
            return null
          }
          previewEmbedTokenRef.current = issued.embedToken
          const res = await hubApi.getPublicArtwork(
            slug,
            runUid,
            issued.embedToken,
            signal
          )
          return res.artwork ?? null
        }
        throw err
      }
    },
    [embedToken, initialEmbedded, isLiveBackend]
  )

  const handleFetchSvgReviews = useCallback(
    async (
      status: 'pending_review' | 'approved' | 'rejected' | 'all',
      offset = 0,
      signal?: AbortSignal
    ): Promise<SVGReviewsResponseDTO> => {
      const tok = adminTokenRef.current
      if (isLiveBackend && tok) {
        return hubApi.getSvgReviews(tok, status, 15, offset, signal)
      }
      return {
        config: {
          reviewEnabled: true,
          autoApproveMinTokens: 2000,
          retryOnLowTokens: true,
          retryRequireManualReview: true,
        },
        counts: { pending: 0, approved: 0, rejected: 0, total: 0 },
        pagination: { offset: 0, limit: 15, total: 0, hasMore: false, nextOffset: 0 },
        groups: [],
      }
    },
    [isLiveBackend]
  )

  const handleDecideSvgReview = useCallback(
    async (
      runUid: string,
      payload: {
        decision: 'approve' | 'reject'
        expectedStatus?: string
        rejectSiblings?: boolean
        note?: string
      }
    ) => {
      const tok = adminTokenRef.current
      if (isLiveBackend && tok) {
        const epoch = adminSessionEpochRef.current
        await hubApi.decideSvgReview(tok, runUid, payload)
        if (epoch !== adminSessionEpochRef.current) return
        await loadLiveAdmin(tok)
        if (epoch !== adminSessionEpochRef.current) return
        void loadLivePublic(tok)
      }
    },
    [isLiveBackend, loadLiveAdmin, loadLivePublic]
  )

  const handleRejectSvgReviewGroup = useCallback(
    async (groupId: string) => {
      const tok = adminTokenRef.current
      if (isLiveBackend && tok) {
        const epoch = adminSessionEpochRef.current
        await hubApi.rejectSvgReviewGroup(tok, groupId)
        if (epoch !== adminSessionEpochRef.current) return
        await loadLiveAdmin(tok)
        if (epoch !== adminSessionEpochRef.current) return
        void loadLivePublic(tok)
      }
    },
    [isLiveBackend, loadLiveAdmin, loadLivePublic]
  )

  const handleTriggerChannelProbe = async (
    policyId: number,
    channelId: number,
    suite: 'candy' | 'panda' = 'candy',
    svgPromptId?: number
  ) => {
    const group = groups.find(
      (g) => g.id === policyId || g.channels.some((ch) => ch.id === channelId)
    )
    const channel = group?.channels.find((ch) => ch.id === channelId)
    if (!group || !channel) return

    const pinnedPrompt =
      suite === 'panda' && svgPromptId
        ? svgPrompts.items.find((p) => p.id === svgPromptId)
        : undefined
    const pinnedPromptLabel = pinnedPrompt
      ? pinnedPrompt.title.trim() || pinnedPrompt.content.slice(0, 18)
      : ''

    probePollControllersRef.current.get(channelId)?.abort()
    const pollController = new AbortController()
    probePollControllersRef.current.set(channelId, pollController)
    const epoch = adminSessionEpochRef.current

    setProbingJobs((prev) => ({
      ...prev,
      [channelId]: {
        channelId,
        suite,
        svgPromptId: pinnedPrompt?.id,
        svgPromptTitle: pinnedPromptLabel || undefined,
        elapsedSec: 0,
      },
    }))
    setActionBanner(null)
    const suiteLabel =
      suite === 'panda'
        ? pinnedPromptLabel
          ? `SVG 创作 · ${pinnedPromptLabel}`
          : 'SVG 创作'
        : '糖果答题'
    try {
      if (isLiveBackend && adminToken) {
        const res = await hubApi.triggerChannelProbe(
          adminToken,
          channelId,
          suite,
          true,
          true,
          suite === 'panda' ? svgPromptId : undefined
        )
        if (epoch !== adminSessionEpochRef.current || pollController.signal.aborted)
          return

        if (res.jobId && res.status === 'running') {
          const isOwner = () =>
            epoch === adminSessionEpochRef.current &&
            probePollControllersRef.current.get(channelId) === pollController &&
            !pollController.signal.aborted
          if (isOwner()) {
            setProbingJobs((prev) => ({
              ...prev,
              [channelId]: {
                channelId,
                suite,
                svgPromptId: pinnedPrompt?.id,
                svgPromptTitle: pinnedPromptLabel || undefined,
                jobId: res.jobId,
                elapsedSec: 0,
              },
            }))
            setActionBanner({
              type: 'ok',
              text: `已在后台启动 ${channel.name}（${suiteLabel}）探测，正在等待上游完成...`,
            })
          }
          const startedAt = Date.now()
          const maxWaitMs = 420_000
          let finalJob: Awaited<ReturnType<typeof hubApi.getProbeJob>> | null =
            null
          let pollAttempt = 0
          let consecutiveErrs = 0
          while (Date.now() - startedAt < maxWaitMs && isOwner()) {
            // Progressive poll backoff (2s -> 3s -> 5s) cuts idle polling load while keeping short probes snappy.
            const intervalMs =
              pollAttempt < 5 ? 2000 : pollAttempt < 15 ? 3000 : 5000
            pollAttempt++
            await new Promise((r) => setTimeout(r, intervalMs))
            if (!isOwner()) return
            try {
              const job = await hubApi.getProbeJob(
                adminToken,
                res.jobId,
                pollController.signal
              )
              consecutiveErrs = 0
              if (job.status === 'running') {
                const sec = Math.max(1, Math.round(job.elapsedMs / 1000))
                if (isOwner()) {
                  setProbingJobs((prev) => ({
                    ...prev,
                    [channelId]: {
                      channelId,
                      suite,
                      svgPromptId: pinnedPrompt?.id,
                      svgPromptTitle: pinnedPromptLabel || undefined,
                      jobId: res.jobId,
                      elapsedSec: sec,
                    },
                  }))
                }
                continue
              }
              finalJob = job
              break
            } catch {
              if (!isOwner()) return
              consecutiveErrs++
              if (consecutiveErrs >= 3) {
                setActionBanner({
                  type: 'err',
                  text: `${channel.name}（${suiteLabel}）状态轮询暂时中断（任务 ${res.jobId} 可能仍在后台运行，请勿重复点击，稍后刷新「探测流水」确认）`,
                })
                return
              }
            }
          }
          if (!isOwner()) return
          await loadLiveAdmin(adminToken)
          if (!isOwner()) return

          if (!finalJob) {
            setActionBanner({
              type: 'err',
              text: `${channel.name}（${suiteLabel}）探测（${res.jobId}）仍在后台运行，请稍后刷新「探测流水」查看完整记录`,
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
        if (epoch !== adminSessionEpochRef.current || pollController.signal.aborted)
          return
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
      if (
        epoch !== adminSessionEpochRef.current ||
        pollController.signal.aborted ||
        probePollControllersRef.current.get(channelId) !== pollController
      ) {
        return
      }
      if (isLiveBackend && adminToken) {
        void loadLiveAdmin(adminToken)
      }
      setActionBanner({
        type: 'err',
        text: `触发探测失败：${err instanceof Error ? err.message : String(err)}`,
      })
    } finally {
      // R1-M06: Only the active controller may clear this channel's probing UI state!
      if (probePollControllersRef.current.get(channelId) === pollController) {
        probePollControllersRef.current.delete(channelId)
        setProbingJobs((prev) => {
          if (!prev[channelId]) return prev
          const next = { ...prev }
          delete next[channelId]
          return next
        })
      }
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
              {viewMode === 'admin' && isLiveBackend && adminToken && (
                <button
                  type='button'
                  onClick={handleAdminLogout}
                  title='退出管理后台并清除本地登录凭证'
                  className='hover:bg-muted-surface inline-flex items-center gap-1.5 rounded-lg border px-2.5 py-1.5 text-xs font-medium'
                >
                  <LogOut className='h-3.5 w-3.5' />
                  退出登录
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
      ) : !initialEmbedded ? (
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
          <button
            type='button'
            onClick={() => setSimulateEmbedded(false)}
            className='bg-card-surface hover:bg-muted-surface inline-flex items-center gap-1.5 rounded-full border px-3 py-1.5 text-xs font-medium shadow-md'
          >
            <Minimize2 className='h-3.5 w-3.5' />
            退出纯净嵌入预览
          </button>
        </div>
      ) : null}

      {adminLoadError && viewMode === 'admin' && adminToken && !adminAuthError && (
        <div className='mx-auto max-w-[1400px] px-4 pt-3 lg:px-6'>
          <div className='flex items-center justify-between gap-3 rounded-xl border border-amber-500/35 bg-amber-500/10 px-4 py-2.5 text-xs text-amber-800 dark:text-amber-300'>
            <span>加载管理后台数据异常：{adminLoadError}</span>
            <button
              type='button'
              onClick={() => void loadLiveAdmin(adminToken)}
              className='shrink-0 rounded-md border border-amber-500/40 px-2.5 py-1 text-[11px] font-medium hover:bg-amber-500/15'
            >
              重新加载
            </button>
          </div>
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
            onFetchArtwork={isLiveBackend ? handleFetchPublicArtwork : undefined}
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
            {(adminAuthError || adminLoadError) && (
              <div className='text-xs text-rose-500'>
                {adminAuthError || `服务暂时异常：${adminLoadError}`}
              </div>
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
        <Suspense
          fallback={
            <div className='text-muted-copy mx-auto max-w-[1400px] px-4 py-16 text-center text-xs'>
              正在加载管理后台...
            </div>
          }
        >
        <AdminConsolePage
          groups={groups}
          virtualLines={virtualLines}
          publicSummaries={adminSidebarSummaries}
          probeRuns={probeRuns}
          sources={sources}
          visionJudge={visionJudge}
          svgPrompts={svgPrompts}
          pendingSvgReviewCount={pendingSvgReviewCount}
          errorLogs={MOCK_SUB2_ERROR_LOGS}
          probingJobs={probingJobs}
          isLiveBackend={isLiveBackend}
          onCreateSvgPrompt={async (payload) => {
            if (isLiveBackend && adminToken) {
              const epoch = adminSessionEpochRef.current
              const next = await hubApi.createSvgPrompt(adminToken, payload)
              if (epoch !== adminSessionEpochRef.current) return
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
              const epoch = adminSessionEpochRef.current
              const next = await hubApi.updateSvgPrompt(adminToken, id, payload)
              if (epoch !== adminSessionEpochRef.current) return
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
              const epoch = adminSessionEpochRef.current
              const next = await hubApi.deleteSvgPrompt(adminToken, id)
              if (epoch !== adminSessionEpochRef.current) return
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
            reviewEnabled?: boolean
            autoApproveMinTokens?: number
            retryOnLowTokens?: boolean
            retryRequireManualReview?: boolean
          }) => {
            if (isLiveBackend && adminToken) {
              const epoch = adminSessionEpochRef.current
              const next = await hubApi.updateSvgPromptConfig(
                adminToken,
                payload
              )
              if (epoch !== adminSessionEpochRef.current) return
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
                reviewEnabled:
                  payload.reviewEnabled ?? prev.config.reviewEnabled,
                autoApproveMinTokens:
                  payload.autoApproveMinTokens ??
                  prev.config.autoApproveMinTokens,
                retryOnLowTokens:
                  payload.retryOnLowTokens ?? prev.config.retryOnLowTokens,
                retryRequireManualReview:
                  payload.retryRequireManualReview ??
                  prev.config.retryRequireManualReview,
              },
            }))
          }}
          onFetchSvgReviews={handleFetchSvgReviews}
          onDecideSvgReview={handleDecideSvgReview}
          onRejectSvgReviewGroup={handleRejectSvgReviewGroup}
          onPendingSvgReviewCountChange={setPendingSvgReviewCount}
          onReorderSvgPrompts={async (ids) => {
            if (isLiveBackend && adminToken) {
              const epoch = adminSessionEpochRef.current
              const next = await hubApi.reorderSvgPrompts(adminToken, ids)
              if (epoch !== adminSessionEpochRef.current) return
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
              const epoch = adminSessionEpochRef.current
              const next = await hubApi.resetDefaultSvgPrompts(adminToken)
              if (epoch !== adminSessionEpochRef.current) return
              setSvgPrompts(next)
            }
          }}
          onFetchRunArtwork={handleFetchRunArtwork}
          onDeleteProbeRun={async (runUid) => {
            if (isLiveBackend && adminToken) {
              const epoch = adminSessionEpochRef.current
              await hubApi.deleteProbeRun(adminToken, runUid)
              if (epoch !== adminSessionEpochRef.current) return
              await loadLiveAdmin(adminToken)
              if (epoch !== adminSessionEpochRef.current) return
              void loadLivePublic(adminToken)
              return
            }
            setProbeRuns((prev) => prev.filter((r) => r.id !== runUid))
          }}
          onBatchDeleteProbeRuns={async (payload) => {
            if (isLiveBackend && adminToken) {
              const epoch = adminSessionEpochRef.current
              const res = await hubApi.batchDeleteProbeRuns(adminToken, payload)
              if (epoch !== adminSessionEpochRef.current) return res
              await loadLiveAdmin(adminToken)
              if (epoch !== adminSessionEpochRef.current) return res
              void loadLivePublic(adminToken)
              return res
            }
            const uidSet = new Set(payload.runUids ?? [])
            let removed = 0
            setProbeRuns((prev) => {
              const kept = prev.filter((r) => {
                const matchUid = uidSet.size === 0 || uidSet.has(r.id)
                const matchSuite = !payload.suite || r.suite === payload.suite
                const matchVerdict =
                  !payload.verdict || r.verdict === payload.verdict
                const matchGroup =
                  !payload.groupId || r.sub2GroupId === payload.groupId
                const matchChannel =
                  !payload.channelId || r.channelId === payload.channelId
                const shouldDel =
                  matchUid &&
                  matchSuite &&
                  matchVerdict &&
                  matchGroup &&
                  matchChannel
                if (shouldDel) removed++
                return !shouldDel
              })
              return kept
            })
            return { deleted: removed, affectedChannels: 0 }
          }}
          onSaveSource={async (payload) => {
            const epoch = adminSessionEpochRef.current
            const saved = await hubApi.upsertSource(adminToken, payload)
            if (epoch !== adminSessionEpochRef.current) return saved
            await loadLiveAdmin(adminToken)
            return saved
          }}
          onSyncSource={async (sourceId) => {
            const epoch = adminSessionEpochRef.current
            await hubApi.syncSource(adminToken, sourceId)
            if (epoch !== adminSessionEpochRef.current) return
            await loadLiveAdmin(adminToken)
          }}
          onSaveVisionJudge={async (payload) => {
            const epoch = adminSessionEpochRef.current
            await hubApi.updateVisionJudge(adminToken, payload)
            if (epoch !== adminSessionEpochRef.current) return
            await loadLiveAdmin(adminToken)
          }}
          onCreateVirtualLine={async (payload) => {
            if (isLiveBackend && adminToken) {
              const epoch = adminSessionEpochRef.current
              await hubApi.upsertVirtualLine(adminToken, payload)
              if (epoch !== adminSessionEpochRef.current) return
              await loadLiveAdmin(adminToken)
              if (epoch !== adminSessionEpochRef.current) return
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
        </Suspense>
      )}
    </div>
  )
}
