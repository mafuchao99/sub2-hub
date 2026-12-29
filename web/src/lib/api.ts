const ADMIN_TOKEN_KEY = 'sub2_hub_admin_token'

export function getStoredAdminToken(): string {
  try {
    return localStorage.getItem(ADMIN_TOKEN_KEY) ?? ''
  } catch {
    return ''
  }
}

export function setStoredAdminToken(token: string) {
  try {
    if (token) {
      localStorage.setItem(ADMIN_TOKEN_KEY, token)
    } else {
      localStorage.removeItem(ADMIN_TOKEN_KEY)
    }
  } catch {
    // ignore storage errors in restricted iframe contexts
  }
}

export class ApiError extends Error {
  status: number
  constructor(status: number, message: string) {
    super(message)
    this.name = 'ApiError'
    this.status = status
  }
}

async function requestJson<T>(
  path: string,
  options: RequestInit = {},
  adminToken?: string
): Promise<T> {
  const headers = new Headers(options.headers)
  if (!headers.has('Content-Type') && options.body) {
    headers.set('Content-Type', 'application/json')
  }
  if (adminToken) {
    headers.set('Authorization', `Bearer ${adminToken}`)
  }

  const res = await fetch(path, {
    ...options,
    headers,
  })
  if (!res.ok) {
    let msg = `HTTP ${res.status}`
    try {
      const data = (await res.json()) as { error?: string }
      if (data.error) msg = data.error
    } catch {
      // ignore non-json error bodies
    }
    throw new ApiError(res.status, msg)
  }
  return (await res.json()) as T
}

export const hubApi = {
  getPublicLines(embedToken?: string, signal?: AbortSignal) {
    const headers: Record<string, string> = {}
    if (embedToken) {
      headers['X-Embed-Token'] = embedToken
    }
    return requestJson<{ lines: unknown[] }>('/api/public/lines', {
      method: 'GET',
      headers,
      signal,
    })
  },

  getPublicArtwork(
    slug: string,
    runUid: string,
    embedToken?: string,
    signal?: AbortSignal
  ) {
    const headers: Record<string, string> = {}
    if (embedToken) {
      headers['X-Embed-Token'] = embedToken
    }
    return requestJson<{ artwork: import('@/types/monitor').PandaArtworkSample }>(
      `/api/public/lines/${encodeURIComponent(slug)}/artworks/${encodeURIComponent(runUid)}`,
      {
        method: 'GET',
        headers,
        signal,
      }
    )
  },

  getAdminOverview(token: string, signal?: AbortSignal) {
    return requestJson<Record<string, unknown>>(
      '/api/admin/overview',
      { method: 'GET', signal },
      token
    )
  },

  upsertSource(
    token: string,
    payload: {
      id?: number
      name: string
      baseUrl: string
      readonlyPgDsn: string
      enabled?: boolean
      createOnly?: boolean
    }
  ) {
    return requestJson<{ id: number; name: string }>(
      '/api/admin/sources',
      { method: 'POST', body: JSON.stringify(payload) },
      token
    )
  },

  testSource(token: string, id: number) {
    return requestJson<{ ok: boolean }>(
      `/api/admin/sources/${id}/test`,
      { method: 'POST' },
      token
    )
  },

  syncSource(token: string, id: number) {
    return requestJson<{
      groups_synced: number
      accounts_synced: number
      synced_at: string
    }>(`/api/admin/sources/${id}/sync`, { method: 'POST' }, token)
  },

  updateGroupPolicy(token: string, id: number, payload: Record<string, unknown>) {
    return requestJson<{ ok: boolean }>(
      `/api/admin/groups/${id}/policy`,
      { method: 'PUT', body: JSON.stringify(payload) },
      token
    )
  },

  updateChannel(
    token: string,
    id: number,
    payload: {
      probeEnabled?: boolean
      excludedFromPublic?: boolean
      weight?: number
    }
  ) {
    return requestJson<{ ok: boolean }>(
      `/api/admin/channels/${id}`,
      { method: 'PATCH', body: JSON.stringify(payload) },
      token
    )
  },

  triggerChannelProbe(
    token: string,
    id: number,
    suite: 'candy' | 'panda',
    force = true,
    async = true,
    svgPromptId?: number
  ) {
    const payload: Record<string, unknown> = { suite, force, async }
    if (suite === 'panda' && svgPromptId && svgPromptId > 0) {
      payload.svgPromptId = svgPromptId
    }
    return requestJson<{
      jobId?: string
      status?: 'running' | 'done' | 'error'
      runUid?: string
      suite: string
      svgPromptId?: number
      svgPromptTitle?: string
      verdict?: string
      totalScore?: number
      reasoningTokens?: number
      responseModel?: string
      errorMessage?: string
    }>(
      `/api/admin/channels/${id}/probe`,
      { method: 'POST', body: JSON.stringify(payload) },
      token
    )
  },

  getProbeJob(token: string, jobId: string, signal?: AbortSignal) {
    return requestJson<{
      jobId: string
      channelId: number
      suite: 'candy' | 'panda'
      status: 'running' | 'done' | 'error'
      httpStatus?: number
      runUid?: string
      verdict?: string
      totalScore?: number
      reasoningTokens?: number
      responseModel?: string
      errorMessage?: string
      elapsedMs: number
    }>(`/api/admin/probe-jobs/${encodeURIComponent(jobId)}`, { method: 'GET', signal }, token)
  },

  issueEmbedToken(token: string, ttlSeconds = 600, signal?: AbortSignal) {
    return requestJson<{ embedToken: string; expiresAt: number }>(
      '/api/admin/embed-token',
      {
        method: 'POST',
        body: JSON.stringify({ role: 'admin_preview', ttlSeconds }),
        signal,
      },
      token
    )
  },

  getRunArtwork(token: string, runUid: string, signal?: AbortSignal) {
    return requestJson<import('@/types/monitor').RunArtworkDTO>(
      `/api/admin/runs/${encodeURIComponent(runUid)}/artwork`,
      { method: 'GET', signal },
      token
    )
  },

  deleteProbeRun(token: string, runUid: string) {
    return requestJson<{ deleted: number; affectedChannels: number }>(
      `/api/admin/runs/${encodeURIComponent(runUid)}`,
      { method: 'DELETE' },
      token
    )
  },

  batchDeleteProbeRuns(
    token: string,
    payload: {
      runUids?: string[]
      suite?: 'candy' | 'panda'
      verdict?: string
      groupId?: number
      channelId?: number
    }
  ) {
    return requestJson<{ deleted: number; affectedChannels: number }>(
      '/api/admin/runs/batch-delete',
      { method: 'POST', body: JSON.stringify(payload) },
      token
    )
  },

  upsertVirtualLine(token: string, payload: Record<string, unknown>) {
    return requestJson<{ ok: boolean; id: number }>(
      '/api/admin/virtual-lines',
      { method: 'POST', body: JSON.stringify(payload) },
      token
    )
  },

  patchVirtualLine(
    token: string,
    id: number,
    payload: { visibleToPublic?: boolean; name?: string; badge?: string }
  ) {
    return requestJson<{ ok: boolean }>(
      `/api/admin/virtual-lines/${id}`,
      { method: 'PATCH', body: JSON.stringify(payload) },
      token
    )
  },

  updateVisionJudge(
    token: string,
    payload: {
      enabled: boolean
      baseUrl: string
      apiKey?: string
      model: string
      minScore: number
      timeoutSec: number
    }
  ) {
    return requestJson<Record<string, unknown>>(
      '/api/admin/vision-judge',
      { method: 'PUT', body: JSON.stringify(payload) },
      token
    )
  },

  getSvgPrompts(token: string) {
    return requestJson<import('@/types/monitor').SVGPromptsOverviewDTO>(
      '/api/admin/svg-prompts',
      { method: 'GET' },
      token
    )
  },

  createSvgPrompt(
    token: string,
    payload: { title?: string; content: string; enabled?: boolean }
  ) {
    return requestJson<import('@/types/monitor').SVGPromptsOverviewDTO>(
      '/api/admin/svg-prompts',
      { method: 'POST', body: JSON.stringify(payload) },
      token
    )
  },

  updateSvgPrompt(
    token: string,
    id: number,
    payload: {
      title?: string
      content?: string
      enabled?: boolean
      sortOrder?: number
    }
  ) {
    return requestJson<import('@/types/monitor').SVGPromptsOverviewDTO>(
      `/api/admin/svg-prompts/${id}`,
      { method: 'PUT', body: JSON.stringify(payload) },
      token
    )
  },

  deleteSvgPrompt(token: string, id: number) {
    return requestJson<import('@/types/monitor').SVGPromptsOverviewDTO>(
      `/api/admin/svg-prompts/${id}`,
      { method: 'DELETE' },
      token
    )
  },

  updateSvgPromptConfig(
    token: string,
    payload: {
      selectionMode?: import('@/types/monitor').SVGPromptSelectionMode
      selectedPromptIds?: number[]
      fixedPromptId?: number
      resetCursor?: boolean
      reviewEnabled?: boolean
      autoApproveMinTokens?: number
      retryOnLowTokens?: boolean
      retryRequireManualReview?: boolean
    }
  ) {
    return requestJson<import('@/types/monitor').SVGPromptsOverviewDTO>(
      '/api/admin/svg-prompts/config',
      { method: 'PUT', body: JSON.stringify(payload) },
      token
    )
  },

  getSvgReviews(
    token: string,
    status: 'pending_review' | 'approved' | 'rejected' | 'all' = 'pending_review',
    limit = 15,
    offset = 0,
    signal?: AbortSignal
  ) {
    const qs = new URLSearchParams({
      status,
      limit: String(limit),
      offset: String(offset),
    })
    return requestJson<import('@/types/monitor').SVGReviewsResponseDTO>(
      `/api/admin/svg-reviews?${qs.toString()}`,
      { method: 'GET', signal },
      token
    )
  },

  decideSvgReview(
    token: string,
    runUid: string,
    payload: {
      decision: 'approve' | 'reject'
      expectedStatus?: string
      rejectSiblings?: boolean
      note?: string
    }
  ) {
    return requestJson<{ ok: boolean; runUid: string; reviewStatus: string }>(
      `/api/admin/svg-reviews/${encodeURIComponent(runUid)}/decision`,
      { method: 'POST', body: JSON.stringify(payload) },
      token
    )
  },

  rejectSvgReviewGroup(token: string, groupId: string) {
    return requestJson<{ ok: boolean; rejected: number }>(
      `/api/admin/svg-reviews/groups/${encodeURIComponent(groupId)}/reject-all`,
      { method: 'POST' },
      token
    )
  },

  reorderSvgPrompts(token: string, ids: number[]) {
    return requestJson<import('@/types/monitor').SVGPromptsOverviewDTO>(
      '/api/admin/svg-prompts/reorder',
      { method: 'POST', body: JSON.stringify({ ids }) },
      token
    )
  },

  resetDefaultSvgPrompts(token: string) {
    return requestJson<import('@/types/monitor').SVGPromptsOverviewDTO>(
      '/api/admin/svg-prompts/reset-defaults',
      { method: 'POST' },
      token
    )
  },
}
