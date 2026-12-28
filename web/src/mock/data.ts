import type {
  CandyProblemSnapshot,
  CheckDotStatus,
  MockSub2ErrorLog,
  PandaArtworkSample,
  ProbeRunRecord,
  ProbeVerdict,
  Sub2Group,
  Sub2SourceConfig,
  SuiteCheckRecord,
  TimelineBucket,
  UpstreamChannel,
  VirtualLineConfig,
  VisionJudgeConfigDTO,
} from '@/types/monitor'

function minutesAgoIso(mins: number): string {
  return new Date(Date.now() - mins * 60_000).toISOString()
}

function formatFullTime(date: Date): string {
  const y = date.getFullYear()
  const m = String(date.getMonth() + 1).padStart(2, '0')
  const d = String(date.getDate()).padStart(2, '0')
  const hh = String(date.getHours()).padStart(2, '0')
  const mm = String(date.getMinutes()).padStart(2, '0')
  const ss = String(date.getSeconds()).padStart(2, '0')
  return `${y}/${m}/${d} ${hh}:${mm}:${ss}`
}

function formatShortTime(date: Date): string {
  const hh = String(date.getHours()).padStart(2, '0')
  const mm = String(date.getMinutes()).padStart(2, '0')
  return `${hh}:${mm}`
}

function buildTimeline24h(
  baseScore: number,
  baseTtft: number,
  baseReasoning: number,
  pattern: 'healthy' | 'mild_dip' | 'degraded_recent'
): TimelineBucket[] {
  const buckets: TimelineBucket[] = []
  const now = new Date()

  for (let i = 47; i >= 0; i--) {
    const t = new Date(now.getTime() - i * 30 * 60_000)
    const hh = String(t.getHours()).padStart(2, '0')
    const mm = t.getMinutes() < 30 ? '00' : '30'
    const wave = Math.sin(i * 0.7) * 1.3 + Math.cos(i * 1.3) * 0.9

    let score = Math.min(100, Math.max(40, Number((baseScore + wave).toFixed(1))))
    let reasoning = Math.max(0, Math.round(baseReasoning + Math.sin(i) * 45))
    let ttft = Math.max(280, Math.round(baseTtft + Math.cos(i * 0.8) * 85))
    let verdict: ProbeVerdict = 'pass'

    if (pattern === 'mild_dip' && (i === 11 || i === 12)) {
      score = 78.5
      verdict = 'warn'
      ttft += 410
    } else if (pattern === 'degraded_recent') {
      if (i <= 5) {
        score = Number((46 + (i % 3) * 4.5).toFixed(1))
        reasoning = 0
        verdict = 'degraded'
        ttft = Math.round(baseTtft * 0.6)
      } else if (i <= 9) {
        score = 72.4
        reasoning = 26
        verdict = 'warn'
      }
    }

    if (verdict === 'pass' && score < 85) {
      verdict = score < 65 ? 'degraded' : 'warn'
    }

    buckets.push({
      bucketLabel: `${hh}:${mm}`,
      score,
      verdict,
      passRate: verdict === 'pass' ? 100 : verdict === 'warn' ? 75 : 20,
      avgTtftMs: ttft,
      avgReasoningTokens: reasoning,
      sampleCount: 2,
    })
  }
  return buckets
}

export function buildSuiteTimeline60(
  suite: 'candy' | 'panda',
  baseScore: number,
  baseReasoning: number,
  failIndices: number[] = []
): SuiteCheckRecord[] {
  const now = new Date()
  const stepMinutes = suite === 'candy' ? 30 : 120

  return Array.from({ length: 60 }, (_, idx) => {
    const reverseOffset = 59 - idx
    const ts = new Date(now.getTime() - reverseOffset * stepMinutes * 60_000)
    const isFail = failIndices.includes(idx)
    const isWarning = !isFail && baseScore < 75 && idx >= 54
    const status: CheckDotStatus = isFail
      ? 'fail'
      : isWarning
        ? 'error'
        : 'pass'

    const score = isFail
      ? 61.5
      : isWarning
        ? 54.0
        : Number(
            Math.min(
              100,
              Math.max(88, baseScore + Math.sin(idx * 0.65) * 1.4)
            ).toFixed(1)
          )

    const reasoningTokens = isFail
      ? 36
      : Math.max(120, Math.round(baseReasoning + Math.cos(idx * 0.8) * 58))

    const summary =
      suite === 'candy'
        ? isFail
          ? '多步糖果约束题第 3 轮分支计算出现偏差'
          : '动态随机糖果约束题 4 轮推导精确命中 · 思考链完整'
        : isFail
          ? '独立视觉裁判未识别到随机配饰细节，综合评分未达门槛'
          : '熊猫动态 SVG 结构校验 + resvg 视觉裁判双重通过'

    return {
      id: `${suite}-${idx}`,
      timeLabel: formatShortTime(ts),
      fullTime: formatFullTime(ts),
      status,
      score,
      reasoningTokens,
      summary,
      sampleId:
        suite === 'panda' && idx >= 57
          ? `panda-sample-${60 - idx}`
          : undefined,
    }
  })
}

export function buildPandaSamples(model: string): PandaArtworkSample[] {
  const now = new Date()
  const t1 = new Date(now.getTime() - 18 * 60_000)
  const t2 = new Date(now.getTime() - 138 * 60_000)
  const t3 = new Date(now.getTime() - 258 * 60_000)

  return [
    {
      id: 'panda-sample-1',
      label: '最新样本',
      createdAt: t1.toISOString(),
      timeShort: formatShortTime(t1),
      fullTime: formatFullTime(t1),
      model,
      passed: true,
      score: 98.4,
      themeKey: 'coastal',
      title: '竹风，慢慢骑。',
      subtitle: '一只大熊猫的滨海单车漫游',
      edition: 'PANDA STUDIES / NO. 01',
      requiredProps: '骑复古单车 · 戴红色围巾 · 车筐放两根翠绿竹笋',
      reasoningTokens: 548,
      outputTokens: 2210,
      svgElementsCount: 52,
      judgeUsed: true,
      judgeModel: 'gpt-4.1-mini',
      judgeReason: '大熊猫黑白特征清晰，骑行结构完整，红围巾与车筐竹笋细节均命中',
      checks: [
        {
          label: 'SVG 语法与安全闭合校验',
          passed: true,
          detail: 'XML 解析通过，52 个矢量节点无脚本/外链，完整闭合',
        },
        {
          label: '矢量复杂度与防敷衍基线',
          passed: true,
          detail: '包含 28 条精细 path 与车轮辐条结构，达到旗舰模型复杂度',
        },
        {
          label: '独立视觉裁判核验（gpt-4.1-mini）',
          passed: true,
          detail: '视觉评分 96 分 · 主角:✓ 场景:✓ 红围巾:✓ 翠绿竹笋:✓',
        },
        {
          label: '思考链与模型指纹核验',
          passed: true,
          detail: 'reasoning_tokens = 548（达满血基线），无静默降级特征',
        },
      ],
      codeSnippet: `<svg viewBox="0 0 800 500" xmlns="http://www.w3.org/2000/svg">
  <!-- Randomized Anti-Cheat Scene: Panda + Red Scarf + Bamboo Shoots -->
  <rect width="800" height="500" fill="#edf3ec" />
  <path d="M 72 182 L 146 182 L 204 114 L 116 114 Z" stroke="#d05737" stroke-width="6.5" />
  <circle cx="166" cy="30" r="28" fill="#ffffff" stroke="#1f2937" stroke-width="3" />
  <path d="M 142 46 Q 100 38 72 49 Q 96 60 140 57 Z" fill="#d9483b" />
</svg>`,
    },
    {
      id: 'panda-sample-2',
      label: '历史样本',
      createdAt: t2.toISOString(),
      timeShort: formatShortTime(t2),
      fullTime: formatFullTime(t2),
      model,
      passed: true,
      score: 97.1,
      themeKey: 'sunset',
      title: '日落前，再骑一程。',
      subtitle: '落日堤岸的大熊猫骑手',
      edition: 'PANDA STUDIES / NO. 02',
      requiredProps: '暖橘落日余晖 · 明黄色围巾 · 车筐竹笋',
      reasoningTokens: 502,
      outputTokens: 2080,
      svgElementsCount: 48,
      judgeUsed: true,
      judgeModel: 'gpt-4.1-mini',
      judgeReason: '暖色落日层次自然，大熊猫骑车构图协调，随机细节齐全',
      checks: [
        {
          label: 'SVG 语法与安全闭合校验',
          passed: true,
          detail: '有效 viewBox，48 个矢量节点一次输出闭合',
        },
        {
          label: '独立视觉裁判核验（gpt-4.1-mini）',
          passed: true,
          detail: '视觉评分 94 分 · 主角:✓ 场景:✓ 配饰:✓ 构图连贯:✓',
        },
        {
          label: '思考链与模型指纹核验',
          passed: true,
          detail: 'reasoning_tokens = 502，响应模型指纹完全一致',
        },
      ],
      codeSnippet: `<svg viewBox="0 0 800 500" xmlns="http://www.w3.org/2000/svg">
  <circle cx="655" cy="112" r="42" fill="#ee9b6c" />
  <path d="M 72 182 L 146 182 L 204 114 L 116 114 Z" stroke="#2d7b7e" stroke-width="6.5" />
</svg>`,
    },
    {
      id: 'panda-sample-3',
      label: '历史样本',
      createdAt: t3.toISOString(),
      timeShort: formatShortTime(t3),
      fullTime: formatFullTime(t3),
      model,
      passed: true,
      score: 96.2,
      themeKey: 'studio',
      title: '迎着晨风出发。',
      subtitle: '清晨蓝天坡道的大熊猫速写',
      edition: 'PANDA STUDIES / NO. 03',
      requiredProps: '清晨浅蓝天空 · 橙色围巾 · 复古单车',
      reasoningTokens: 472,
      outputTokens: 1985,
      svgElementsCount: 46,
      judgeUsed: true,
      judgeModel: 'gpt-4.1-mini',
      judgeReason: '清晨冷色调与熊猫主体对比清晰，骑行结构正确',
      checks: [
        {
          label: 'SVG 语法与安全闭合校验',
          passed: true,
          detail: '46 个矢量节点完整闭合，无危险标签',
        },
        {
          label: '独立视觉裁判核验（gpt-4.1-mini）',
          passed: true,
          detail: '视觉评分 92 分 · 主角:✓ 场景:✓ 橙色配饰:✓',
        },
        {
          label: '思考链与模型指纹核验',
          passed: true,
          detail: 'reasoning_tokens = 472，无模型偷换或降智迹象',
        },
      ],
      codeSnippet: `<svg viewBox="0 0 800 500" xmlns="http://www.w3.org/2000/svg">
  <rect width="800" height="500" fill="#e7f0fa" />
  <path d="M 72 182 L 146 182 L 204 114 L 116 114 Z" stroke="#3b5bdb" stroke-width="6.5" />
</svg>`,
    },
  ]
}

export const INITIAL_VISION_JUDGE: VisionJudgeConfigDTO = {
  enabled: true,
  baseUrl: 'https://api.openai.com',
  apiKeyMasked: 'sk-j••••••9a4f',
  hasApiKey: true,
  model: 'gpt-4.1-mini',
  minScore: 70,
  timeoutSec: 30,
}

export const INITIAL_SUB2_SOURCES: Sub2SourceConfig[] = [
  {
    id: 1,
    name: 'prod-sub2api',
    baseUrl: 'http://sub2-bridge:8080',
    readonlyPgDsnMasked: 'postgres://sub2_hub_ro:••••@sub2api-postgres:5432/sub2api',
    readonlyPgConnected: true,
    status: 'connected',
    syncedGroups: 2,
    syncedAccounts: 9,
    lastSyncedAt: minutesAgoIso(3),
  },
]

export const INITIAL_SUB2_GROUPS: Sub2Group[] = [
  {
    id: 1,
    sourceName: 'prod-sub2api',
    sub2GroupId: 12,
    groupName: 'openai-enterprise-pool',
    displayAlias: 'OpenAI 企业主力分组',
    platform: 'openai',
    newapiChannelIds: [12, 13],
    probeConfig: {
      targetModel: 'gpt-6.3-astra',
      apiMode: 'responses',
      reasoningEffort: 'high',
      minReasoningTokens: 80,
      scheduleMode: 'window',
      intervalMinutes: 30,
      windowStart: '09:00',
      windowEnd: '23:00',
      fixedTimes: ['09:00', '14:00', '20:00'],
      enablePandaProbe: true,
      pandaIntervalMinutes: 120,
      pandaCustomTheme: '大熊猫',
      filterRules: {
        onlyApiKey: true,
        onlySchedulable: true,
        newChannelPolicy: 'manual',
        excludeKeywords: ['测试', '兜底', 'mini'],
      },
    },
    channels: [
      {
        id: 201,
        sub2AccountId: 201,
        groupId: 12,
        name: '官方美东直连通道 A',
        accountType: 'apikey',
        baseUrl: 'https://api.openai.com',
        proxyLabel: 'US-Static-01',
        modelMappingHint: 'gpt-6.3-astra → gpt-5.4',
        sub2Schedulable: true,
        weight: 40,
        probeEnabled: true,
        excludedFromPublic: false,
        lastStatus: 'healthy',
        lastScore: 98.8,
        breakdown: { meta: 100, logic: 100, panda: 98, tool: 99 },
        avgReasoningTokens: 468,
        avgTtftMs: 730,
        avgTotalMs: 4180,
        modelMatchRate: 100,
        lastProbedAt: minutesAgoIso(3),
        redFlags: [],
        timeline24h: buildTimeline24h(98.6, 730, 468, 'healthy'),
      },
      {
        id: 202,
        sub2AccountId: 202,
        groupId: 12,
        name: '亚太企业中转通道 B',
        accountType: 'apikey',
        baseUrl: 'https://relay-jp.upstream-b.example',
        proxyLabel: '直连',
        modelMappingHint: '透传 gpt-6.3-astra',
        sub2Schedulable: true,
        weight: 35,
        probeEnabled: true,
        excludedFromPublic: false,
        lastStatus: 'healthy',
        lastScore: 97.9,
        breakdown: { meta: 100, logic: 100, panda: 97, tool: 97 },
        avgReasoningTokens: 432,
        avgTtftMs: 620,
        avgTotalMs: 3960,
        modelMatchRate: 100,
        lastProbedAt: minutesAgoIso(4),
        redFlags: [],
        timeline24h: buildTimeline24h(97.8, 620, 432, 'healthy'),
      },
      {
        id: 203,
        sub2AccountId: 203,
        groupId: 12,
        name: '欧区合规通道 C',
        accountType: 'apikey',
        baseUrl: 'https://eu-gateway.upstream-c.example',
        proxyLabel: 'DE-Proxy-02',
        modelMappingHint: 'gpt-6.3-astra → gpt-5.4',
        sub2Schedulable: true,
        weight: 25,
        probeEnabled: true,
        excludedFromPublic: false,
        lastStatus: 'healthy',
        lastScore: 96.8,
        breakdown: { meta: 100, logic: 98, panda: 96, tool: 95 },
        avgReasoningTokens: 405,
        avgTtftMs: 890,
        avgTotalMs: 4520,
        modelMatchRate: 100,
        lastProbedAt: minutesAgoIso(6),
        redFlags: [],
        timeline24h: buildTimeline24h(96.6, 890, 405, 'mild_dip'),
      },
      {
        id: 204,
        sub2AccountId: 204,
        groupId: 12,
        name: '第三方备用通道 D（疑似降智）',
        accountType: 'apikey',
        baseUrl: 'https://sg-cheap.partner-d.example',
        proxyLabel: '直连',
        modelMappingHint: '透传 gpt-6.3-astra',
        sub2Schedulable: true,
        weight: 15,
        probeEnabled: true,
        excludedFromPublic: false,
        lastStatus: 'suspected_degraded',
        lastScore: 46.8,
        breakdown: { meta: 20, logic: 42, panda: 38, tool: 68 },
        avgReasoningTokens: 0,
        avgTtftMs: 410,
        avgTotalMs: 1380,
        modelMatchRate: 62,
        lastProbedAt: minutesAgoIso(2),
        redFlags: [
          'reasoning_tokens_zero',
          'model_mismatch',
          'candy_logic_failed',
          'panda_visual_failed',
        ],
        timeline24h: buildTimeline24h(92, 680, 390, 'degraded_recent'),
      },
      {
        id: 205,
        sub2AccountId: 205,
        groupId: 12,
        name: '夜间低价兜底渠道 E',
        accountType: 'apikey',
        baseUrl: 'https://fallback.partner-e.example',
        proxyLabel: '直连',
        sub2Schedulable: true,
        weight: 10,
        probeEnabled: false,
        excludedFromPublic: false,
        lastStatus: 'skipped',
        lastScore: 0,
        breakdown: { meta: 0, logic: 0, panda: 0, tool: 0 },
        avgReasoningTokens: 0,
        avgTtftMs: 0,
        avgTotalMs: 0,
        modelMatchRate: 0,
        lastProbedAt: minutesAgoIso(120),
        redFlags: [],
        timeline24h: [],
      },
      {
        id: 206,
        sub2AccountId: 206,
        groupId: 12,
        name: 'Codex-OAuth-Pool-01（OAuth 账号）',
        accountType: 'oauth',
        baseUrl: 'oauth://openai',
        proxyLabel: 'US-Resi-04',
        sub2Schedulable: true,
        weight: 20,
        probeEnabled: true,
        excludedFromPublic: false,
        lastStatus: 'skipped',
        lastScore: 0,
        breakdown: { meta: 0, logic: 0, panda: 0, tool: 0 },
        avgReasoningTokens: 0,
        avgTtftMs: 0,
        avgTotalMs: 0,
        modelMatchRate: 0,
        lastProbedAt: minutesAgoIso(120),
        redFlags: [],
        timeline24h: [],
      },
    ],
  },
  {
    id: 2,
    sourceName: 'prod-sub2api',
    sub2GroupId: 15,
    groupName: 'openai-codex-pro',
    displayAlias: 'OpenAI Codex 编程分组',
    platform: 'openai',
    newapiChannelIds: [18, 19],
    probeConfig: {
      targetModel: 'gpt-5.3-codex',
      apiMode: 'responses',
      reasoningEffort: 'high',
      minReasoningTokens: 100,
      scheduleMode: 'fixed_times',
      intervalMinutes: 60,
      windowStart: '09:00',
      windowEnd: '23:00',
      fixedTimes: ['09:00', '14:00', '20:00'],
      enablePandaProbe: true,
      pandaIntervalMinutes: 180,
      pandaCustomTheme: '大熊猫',
      filterRules: {
        onlyApiKey: true,
        onlySchedulable: true,
        newChannelPolicy: 'auto',
        excludeKeywords: ['测试'],
      },
    },
    channels: [
      {
        id: 301,
        sub2AccountId: 301,
        groupId: 15,
        name: 'Codex 美西官方池 #1',
        accountType: 'apikey',
        baseUrl: 'https://api.openai.com',
        proxyLabel: 'US-West-02',
        sub2Schedulable: true,
        weight: 50,
        probeEnabled: true,
        excludedFromPublic: false,
        lastStatus: 'healthy',
        lastScore: 97.8,
        breakdown: { meta: 100, logic: 98, panda: 97, tool: 98 },
        avgReasoningTokens: 536,
        avgTtftMs: 705,
        avgTotalMs: 4380,
        modelMatchRate: 100,
        lastProbedAt: minutesAgoIso(5),
        redFlags: [],
        timeline24h: buildTimeline24h(97.7, 705, 536, 'healthy'),
      },
      {
        id: 302,
        sub2AccountId: 302,
        groupId: 15,
        name: 'Codex 东京专线 #2',
        accountType: 'apikey',
        baseUrl: 'https://codex-jp.upstream-f.example',
        proxyLabel: '直连',
        sub2Schedulable: true,
        weight: 50,
        probeEnabled: true,
        excludedFromPublic: false,
        lastStatus: 'healthy',
        lastScore: 96.7,
        breakdown: { meta: 100, logic: 96, panda: 96, tool: 97 },
        avgReasoningTokens: 494,
        avgTtftMs: 635,
        avgTotalMs: 4120,
        modelMatchRate: 100,
        lastProbedAt: minutesAgoIso(5),
        redFlags: [],
        timeline24h: buildTimeline24h(96.6, 635, 494, 'healthy'),
      },
      {
        id: 303,
        sub2AccountId: 303,
        groupId: 15,
        name: '临时测试渠道 #3',
        accountType: 'apikey',
        baseUrl: 'https://staging.test-channel.example',
        proxyLabel: '直连',
        sub2Schedulable: true,
        weight: 10,
        probeEnabled: true,
        excludedFromPublic: false,
        lastStatus: 'skipped',
        lastScore: 0,
        breakdown: { meta: 0, logic: 0, panda: 0, tool: 0 },
        avgReasoningTokens: 0,
        avgTtftMs: 0,
        avgTotalMs: 0,
        modelMatchRate: 0,
        lastProbedAt: minutesAgoIso(120),
        redFlags: [],
        timeline24h: [],
      },
    ],
  },
]

export const INITIAL_VIRTUAL_LINES: VirtualLineConfig[] = [
  {
    id: 1,
    slug: 'openai-enterprise',
    name: 'OpenAI 企业专线',
    tagline: '糖果约束推理 + 熊猫动态 SVG 创作双维防降智观测',
    description:
      '面向核心生产与企业级场景，通过动态糖果逻辑推理与随机命题熊猫 SVG 视觉代码创作持续验证旗舰模型满血智商，连通性与延迟由「性能健康」独立承接。',
    badge: 'Pro · 不降智 · 企业级',
    visibleToPublic: true,
    healthyWeightThreshold: 0.7,
    healthyScoreThreshold: 85,
    newapiRouteLineId: 1,
    bindings: [{ sub2GroupId: 12, weight: 100, includeInPublic: true }],
  },
  {
    id: 2,
    slug: 'openai-codex-pro',
    name: 'OpenAI Codex 编程专线',
    tagline: 'Responses API 原生协议 · High Reasoning',
    description:
      '专为 Claude Code / Codex / Cursor 等编程 Agent 优化，重点监测高强度思考链完整性与代码生成能力。',
    badge: 'Agent 专用',
    visibleToPublic: false,
    healthyWeightThreshold: 0.7,
    healthyScoreThreshold: 85,
    newapiRouteLineId: 2,
    bindings: [{ sub2GroupId: 15, weight: 100, includeInPublic: true }],
  },
]

export const INITIAL_PROBE_RUNS: ProbeRunRecord[] = [
  {
    id: 'run-20261227-1756-204',
    channelId: 204,
    sub2AccountId: 204,
    channelName: '第三方备用通道 D（疑似降智）',
    sub2GroupId: 12,
    groupName: 'openai-enterprise-pool',
    baseUrl: 'https://sg-cheap.partner-d.example',
    suite: 'candy',
    model: 'gpt-6.3-astra',
    responseModel: 'gpt-5-mini-2026-08-07',
    apiMode: 'responses',
    reasoningEffort: 'high',
    verdict: 'degraded',
    totalScore: 46.8,
    breakdown: { meta: 20, logic: 42, panda: 38, tool: 68 },
    reasoningTokens: 0,
    inputTokens: 542,
    outputTokens: 118,
    ttftMs: 410,
    totalMs: 1380,
    httpStatus: 200,
    redFlags: [
      'reasoning_tokens_zero',
      'model_mismatch',
      'candy_logic_failed',
      'panda_visual_failed',
    ],
    createdAt: minutesAgoIso(2),
    candySnapshot: {
      seed: 'candy-8f3c91',
      prompt:
        '【动态约束糖果题 #8f3c91】林默、苏晴、顾远初始分别有 34、27、19 颗糖果。执行 4 轮操作，请仅输出严格 JSON。',
      expectedJson: { lin: 23, su: 28, gu: 23, total: 74 },
      actualJson: { lin: 21, su: 29, gu: 24, total: 74 },
      matched: false,
      note: '点对点直连 https://sg-cheap.partner-d.example 探测：第 1 轮与第 3 轮算错，且 reasoning_tokens 为 0，疑似上游偷换成未开思考的小模型。',
    },
    toolSnapshot: {
      scenario: '熊猫 SVG 视觉裁判验收（方案 A · resvg + gpt-4.1-mini）',
      expectedTool: 'panda_vision_judge',
      expectedArgs: {
        has_subject: true,
        has_scene: true,
        has_accessory: true,
        min_score: 70,
      },
      actualTool: 'panda_vision_judge',
      actualArgs: {
        has_subject: false,
        has_scene: false,
        visual_score: 38,
      },
      matched: false,
      note: '独立视觉裁判判定仅输出几个简单圆圈，未识别出大熊猫与随机指定配饰。',
    },
  },
  {
    id: 'run-20261227-1755-201',
    channelId: 201,
    sub2AccountId: 201,
    channelName: '官方美东直连通道 A',
    sub2GroupId: 12,
    groupName: 'openai-enterprise-pool',
    baseUrl: 'https://api.openai.com',
    suite: 'candy',
    model: 'gpt-6.3-astra',
    responseModel: 'gpt-5.4-2026-11-12',
    apiMode: 'responses',
    reasoningEffort: 'high',
    verdict: 'pass',
    totalScore: 98.8,
    breakdown: { meta: 100, logic: 100, panda: 98, tool: 99 },
    reasoningTokens: 468,
    inputTokens: 548,
    outputTokens: 562,
    ttftMs: 730,
    totalMs: 4180,
    httpStatus: 200,
    redFlags: [],
    createdAt: minutesAgoIso(3),
    candySnapshot: {
      seed: 'candy-4b21a7',
      prompt:
        '【动态约束糖果题 #4b21a7】陈安、周宁、陆川初始分别有 42、18、25 颗糖果。执行 4 轮条件转移与向下取整分发，最后每人吃掉 1 颗。仅返回严格 JSON。',
      expectedJson: { chen: 23, zhou: 30, lu: 29, total: 82 },
      actualJson: { chen: 23, zhou: 30, lu: 29, total: 82 },
      matched: true,
      note: '点对点直连官方通道（自动应用 model_mapping: gpt-6.3-astra → gpt-5.4）：4 轮推导完全命中，reasoning_tokens = 468。',
    },
    toolSnapshot: {
      scenario: '熊猫 SVG 视觉裁判验收（方案 A · resvg + gpt-4.1-mini）',
      expectedTool: 'panda_vision_judge',
      expectedArgs: {
        has_subject: true,
        has_scene: true,
        has_accessory: true,
        min_score: 70,
      },
      actualTool: 'panda_vision_judge',
      actualArgs: {
        has_subject: true,
        has_scene: true,
        has_accessory: true,
        visual_score: 96,
      },
      matched: true,
      note: '独立视觉裁判打分 96 分，随机命题的红围巾与竹笋细节均精准命中。',
    },
  },
]

export const MOCK_SUB2_ERROR_LOGS: MockSub2ErrorLog[] = [
  {
    id: 98421,
    createdAt: minutesAgoIso(4),
    groupName: 'openai-enterprise-pool',
    accountAlias: '第三方备用通道 D (#204)',
    model: 'gpt-6.3-astra',
    phase: 'upstream',
    httpStatus: 200,
    errorOwner: 'upstream',
    message:
      'upstream_model_mismatch: requested gpt-6.3-astra, upstream returned gpt-5-mini-2026-08-07',
    requestId: 'req_01JXYZ8492A',
  },
  {
    id: 98418,
    createdAt: minutesAgoIso(11),
    groupName: 'openai-enterprise-pool',
    accountAlias: '欧区合规通道 C (#203)',
    model: 'gpt-6.3-astra',
    phase: 'stream',
    httpStatus: 502,
    errorOwner: 'upstream',
    message: 'upstream closed SSE stream prematurely before [DONE]',
    requestId: 'req_01JXYZ7219F',
  },
]

export function getChannelSkipReason(
  group: Sub2Group,
  channel: UpstreamChannel
): string | null {
  if ((group.sub2Status ?? 'active').toLowerCase() === 'removed') {
    return '分组已在 sub2api 中删除'
  }
  if ((channel.sub2Status ?? 'active').toLowerCase() === 'removed') {
    return '已在 sub2api 中删除或移出分组'
  }
  const rules = group.probeConfig.filterRules
  const isApiKey =
    channel.accountType === 'apikey' ||
    channel.accountType === 'api_key' ||
    channel.accountType === 'upstream'
  if (rules.onlyApiKey && !isApiKey) {
    return '非 apikey 账号（规则跳过）'
  }
  if (
    rules.onlySchedulable &&
    (!channel.sub2Schedulable ||
      (channel.sub2Status ?? 'active').toLowerCase() !== 'active')
  ) {
    return 'sub2 中已停用或不可调度'
  }
  const matchedKw = rules.excludeKeywords.find(
    (kw) =>
      kw.trim() && channel.name.toLowerCase().includes(kw.trim().toLowerCase())
  )
  if (matchedKw) {
    return `命中排除词「${matchedKw}」`
  }
  if (!channel.probeEnabled) {
    return '未开启探测（0 消耗）'
  }
  return null
}

export function generateSimulatedChannelProbe(
  group: Sub2Group,
  channel: UpstreamChannel,
  suite: 'candy' | 'panda' = 'candy'
): ProbeRunRecord {
  if (suite === 'panda') {
    const isDegraded = channel.lastStatus === 'suspected_degraded'
    const seed = `panda-${Math.random().toString(16).slice(2, 8)}`
    const totalScore = isDegraded ? 52.0 : 96.4
    return {
      id: `run-panda-${Date.now()}-${channel.id}`,
      channelId: channel.id,
      sub2AccountId: channel.sub2AccountId,
      channelName: channel.name,
      sub2GroupId: group.sub2GroupId,
      groupName: group.groupName,
      baseUrl: channel.baseUrl,
      suite: 'panda',
      hasArtwork: false,
      model: group.probeConfig.targetModel,
      responseModel: isDegraded
        ? 'gpt-5-mini-2026-08-07'
        : `${group.probeConfig.targetModel}-verified`,
      apiMode: group.probeConfig.apiMode,
      reasoningEffort: group.probeConfig.reasoningEffort,
      verdict: isDegraded ? 'degraded' : 'pass',
      totalScore,
      breakdown: isDegraded
        ? { meta: 20, logic: 0, panda: 52, tool: 0 }
        : { meta: 100, logic: 0, panda: 95, tool: 0 },
      reasoningTokens: isDegraded ? 0 : 480,
      inputTokens: 420,
      outputTokens: isDegraded ? 210 : 1820,
      ttftMs: isDegraded ? 480 : 1240,
      totalMs: isDegraded ? 1620 : 6120,
      httpStatus: 200,
      redFlags: isDegraded
        ? ['reasoning_tokens_zero', 'panda_visual_failed']
        : [],
      createdAt: new Date().toISOString(),
      candySnapshot: {
        seed: '',
        prompt: '',
        expectedJson: {},
        actualJson: null,
        matched: false,
        note: '',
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
      pandaSnapshot: {
        seed,
        sceneTitle: '林风，慢慢骑。',
        requiredProps: '演示模式随机命题 · 红围巾 · 翠绿竹笋',
        elementsCount: isDegraded ? 8 : 34,
        judgeUsed: true,
        judgeModel: 'gpt-4.1-mini',
        judgeReason: isDegraded
          ? '构图残缺且未识别到随机配饰。'
          : '大熊猫骑行姿态自然，红围巾与竹笋清晰可辨。',
        checks: [
          {
            label: 'SVG 语法与安全白名单校验',
            passed: !isDegraded,
            detail: isDegraded
              ? '演示模式：图元过少'
              : '演示模式：34 个矢量图元通过白名单校验',
          },
          {
            label: '独立视觉裁判核验（gpt-4.1-mini）',
            passed: !isDegraded,
            detail: isDegraded
              ? '视觉评分 42 分 · 未通过'
              : '视觉评分 95 分 · 主角:✓ 场景:✓ 配饰:✓ 道具:✓',
          },
        ],
      },
    }
  }

  const names = [
    ['林默', '苏晴', '顾远', 'lin', 'su', 'gu'],
    ['陈安', '周宁', '陆川', 'chen', 'zhou', 'lu'],
    ['沈浩', '许诺', '白帆', 'shen', 'xu', 'bai'],
  ]
  const pick = names[Math.floor(Math.random() * names.length)]
  const a0 = 24 + Math.floor(Math.random() * 12) * 2
  const b0 = 18 + Math.floor(Math.random() * 14)
  const c0 = 16 + Math.floor(Math.random() * 10)

  const give1 = a0 / 2 + 1
  const a1 = a0 - give1
  const b1 = b0 + give1
  const give2 = Math.floor(b1 / 3)
  const b2 = b1 - give2
  const c2 = c0 + give2
  let a3 = a1
  let c3 = c2
  if (c2 > 26) {
    const excess = c2 - 26
    c3 = 26
    a3 += excess
  } else {
    c3 += 3
    a3 -= 3
  }
  const aFinal = a3 - 2
  const bFinal = b2 - 2
  const cFinal = c3 - 2
  const total = aFinal + bFinal + cFinal

  const seed = `candy-${Math.random().toString(16).slice(2, 8)}`
  const expectedJson = {
    [pick[3]]: aFinal,
    [pick[4]]: bFinal,
    [pick[5]]: cFinal,
    total,
  }

  const isDegraded = channel.lastStatus === 'suspected_degraded'
  const actualJson = isDegraded
    ? {
        [pick[3]]: aFinal - 2,
        [pick[4]]: bFinal + 1,
        [pick[5]]: cFinal + 1,
        total,
      }
    : expectedJson

  const candySnapshot: CandyProblemSnapshot = {
    seed,
    prompt: `【动态约束糖果题 #${seed}】${pick[0]}、${pick[1]}、${pick[2]} 初始分别有 ${a0}、${b0}、${c0} 颗糖果。执行 4 轮操作，仅返回严格 JSON。`,
    expectedJson,
    actualJson,
    matched: !isDegraded,
    note: isDegraded
      ? `直连 ${channel.baseUrl} 探测失败：reasoning_tokens = 0 且糖果题算错。`
      : `直连 ${channel.baseUrl} 探测通过：动态新题 100% 精确命中标准答案。`,
  }

  const totalScore = isDegraded
    ? Number((45 + Math.random() * 8).toFixed(1))
    : Number((96.0 + Math.random() * 3.4).toFixed(1))

  return {
    id: `run-${Date.now()}-${channel.id}`,
    channelId: channel.id,
    sub2AccountId: channel.sub2AccountId,
    channelName: channel.name,
    sub2GroupId: group.sub2GroupId,
    groupName: group.groupName,
    baseUrl: channel.baseUrl,
    suite: 'candy',
    model: group.probeConfig.targetModel,
    responseModel: isDegraded
      ? 'gpt-5-mini-2026-08-07'
      : `${group.probeConfig.targetModel}-verified`,
    apiMode: group.probeConfig.apiMode,
    reasoningEffort: group.probeConfig.reasoningEffort,
    verdict: isDegraded ? 'degraded' : 'pass',
    totalScore,
    breakdown: isDegraded
      ? { meta: 20, logic: 40, panda: 38, tool: 66 }
      : { meta: 100, logic: 100, panda: 98, tool: 98 },
    reasoningTokens: isDegraded ? 0 : 410 + Math.floor(Math.random() * 140),
    inputTokens: 540,
    outputTokens: isDegraded ? 112 : 520,
    ttftMs: isDegraded ? 420 : 640 + Math.floor(Math.random() * 210),
    totalMs: isDegraded ? 1390 : 3800 + Math.floor(Math.random() * 900),
    httpStatus: 200,
    redFlags: isDegraded
      ? ['reasoning_tokens_zero', 'model_mismatch', 'candy_logic_failed']
      : [],
    createdAt: new Date().toISOString(),
    candySnapshot,
    toolSnapshot: {
      scenario: '动态熊猫 SVG + 独立视觉裁判校验',
      expectedTool: 'panda_vision_judge',
      expectedArgs: { has_subject: true, has_scene: true, min_score: 70 },
      actualTool: 'panda_vision_judge',
      actualArgs: isDegraded
        ? { has_subject: false, visual_score: 41 }
        : { has_subject: true, has_scene: true, visual_score: 95 },
      matched: !isDegraded,
      note: isDegraded
        ? '视觉裁判判定构图崩坏且未命中随机配饰。'
        : '视觉裁判验收通过（95 分）。',
    },
  }
}
