import {
  buildPandaSamples,
  buildSuiteTimeline60,
  getChannelSkipReason,
} from '@/mock/data'
import type {
  GroupProbeConfig,
  LineStatus,
  PublicModelSummary,
  PublicVirtualLineSummary,
  Sub2Group,
  UpstreamChannel,
  VirtualLineConfig,
} from '@/types/monitor'

function formatFullTimestamp(iso: string): string {
  const d = new Date(iso)
  const y = d.getFullYear()
  const m = String(d.getMonth() + 1).padStart(2, '0')
  const day = String(d.getDate()).padStart(2, '0')
  const hh = String(d.getHours()).padStart(2, '0')
  const mm = String(d.getMinutes()).padStart(2, '0')
  const ss = String(d.getSeconds()).padStart(2, '0')
  return `${y}/${m}/${day} ${hh}:${mm}:${ss}`
}

function formatCadenceLabel(cfg: GroupProbeConfig, enabled = true): string {
  if (!enabled) return '自动定时探测已暂停（保留历史与手动抽检）'
  if (cfg.scheduleMode === 'interval') {
    return cfg.intervalMinutes >= 60 && cfg.intervalMinutes % 60 === 0
      ? `每 ${cfg.intervalMinutes / 60} 小时自动执行`
      : `每 ${cfg.intervalMinutes} 分钟自动执行`
  }
  if (cfg.scheduleMode === 'window') {
    return `${cfg.windowStart}–${cfg.windowEnd} · 每 ${cfg.intervalMinutes} 分钟自动执行`
  }
  return `每日定时 ${cfg.fixedTimes.join(' / ')} 自动执行`
}

function formatPandaCadence(cfg: GroupProbeConfig, enabled = true): string {
  if (!enabled) return '自动定时探测已暂停（保留历史作品样本）'
  if (!cfg.enablePandaProbe) return '已暂停 SVG 创作核验'
  if (cfg.pandaIntervalMinutes >= 60 && cfg.pandaIntervalMinutes % 60 === 0) {
    return `每 ${cfg.pandaIntervalMinutes / 60} 小时生成 1 份动态 SVG 创作样本`
  }
  return `每 ${cfg.pandaIntervalMinutes} 分钟生成 1 份动态 SVG 创作样本`
}

export function computePublicVirtualLines(
  virtualLines: VirtualLineConfig[],
  groups: Sub2Group[]
): PublicVirtualLineSummary[] {
  const groupMap = new Map(groups.map((g) => [g.sub2GroupId, g]))

  return virtualLines
    .filter((line) => line.visibleToPublic)
    .map((line) => {
      const boundGroups = line.bindings
        .filter((b) => b.includeInPublic)
        .map((b) => groupMap.get(b.sub2GroupId))
        .filter((g): g is Sub2Group => Boolean(g))

      const models: PublicModelSummary[] = []
      let totalActiveWeight = 0
      let totalHealthyWeight = 0

      for (const group of boundGroups) {
        const probedChannels = group.channels.filter(
          (ch) => getChannelSkipReason(group, ch) === null
        )
        const nonExcluded = probedChannels.filter((ch) => !ch.excludedFromPublic)
        const activeChannels =
          nonExcluded.length > 0 ? nonExcluded : probedChannels

        if (activeChannels.length === 0) continue

        const groupTotalW = activeChannels.reduce((s, c) => s + c.weight, 0)
        const healthyChannels = activeChannels.filter(
          (c) => c.lastStatus === 'healthy'
        )
        const groupHealthyW = healthyChannels.reduce((s, c) => s + c.weight, 0)

        totalActiveWeight += groupTotalW
        totalHealthyWeight += groupHealthyW

        const healthyRatio = groupTotalW > 0 ? groupHealthyW / groupTotalW : 0
        const pool =
          healthyRatio >= line.healthyWeightThreshold &&
          healthyChannels.length > 0
            ? healthyChannels
            : activeChannels

        models.push(aggregateGroupModel(group, pool, healthyRatio, line))
      }

      const healthyWeightRatio =
        totalActiveWeight > 0 ? totalHealthyWeight / totalActiveWeight : 0

      const overallScore =
        models.length > 0
          ? Number(
              (
                models.reduce((acc, m) => acc + m.score, 0) / models.length
              ).toFixed(1)
            )
          : 0

      const reasoningIntegrityRate =
        models.length > 0
          ? Number(
              (
                models.reduce((acc, m) => acc + m.reasoningIntegrityRate, 0) /
                models.length
              ).toFixed(1)
            )
          : 0

      const modelConsistencyRate =
        models.length > 0
          ? Number(
              (
                models.reduce((acc, m) => acc + m.modelConsistencyRate, 0) /
                models.length
              ).toFixed(1)
            )
          : 0

      const status = resolveLineStatus(
        healthyWeightRatio,
        overallScore,
        line.healthyWeightThreshold,
        line.healthyScoreThreshold
      )

      const latestCheck =
        models
          .map((m) => m.lastCheckedAt)
          .sort()
          .at(-1) ?? new Date().toISOString()

      return {
        id: line.id,
        slug: line.slug,
        name: line.name,
        tagline: line.tagline,
        description: line.description,
        badge: line.badge,
        status,
        overallScore,
        healthyWeightRatio: Number(healthyWeightRatio.toFixed(2)),
        reasoningIntegrityRate,
        modelConsistencyRate,
        lastCheckedAt: latestCheck,
        models,
      }
    })
}

function aggregateGroupModel(
  group: Sub2Group,
  pool: UpstreamChannel[],
  healthyRatio: number,
  line: VirtualLineConfig
): PublicModelSummary {
  const poolWeight = pool.reduce((s, c) => s + c.weight, 0) || 1
  const weightedAvg = (fn: (c: UpstreamChannel) => number) =>
    Number(
      (pool.reduce((s, c) => s + fn(c) * c.weight, 0) / poolWeight).toFixed(1)
    )

  const score = weightedAvg((c) => c.lastScore)
  const breakdown = {
    meta: weightedAvg((c) => c.breakdown.meta),
    logic: weightedAvg((c) => c.breakdown.logic),
    panda: weightedAvg((c) => c.breakdown.panda),
    tool: weightedAvg((c) => c.breakdown.tool),
  }

  const avgReasoningTokens = Math.round(weightedAvg((c) => c.avgReasoningTokens))
  const reasoningIntegrityRate = Number(
    Math.min(100, breakdown.meta * 0.7 + score * 0.3).toFixed(1)
  )
  const modelConsistencyRate = weightedAvg((c) => c.modelMatchRate)
  const status = resolveLineStatus(
    healthyRatio,
    score,
    line.healthyWeightThreshold,
    line.healthyScoreThreshold
  )

  const candyFailIndices = status === 'healthy' ? [] : [53, 56, 58]
  const pandaFailIndices = status === 'healthy' ? [13] : [41, 54, 57]

  const candyTimeline60 = buildSuiteTimeline60(
    'candy',
    breakdown.logic,
    avgReasoningTokens,
    candyFailIndices
  )
  const pandaTimeline60 = buildSuiteTimeline60(
    'panda',
    breakdown.panda,
    Math.round(avgReasoningTokens * 1.15),
    pandaFailIndices
  )

  const candyPassCount = candyTimeline60.filter((c) => c.status === 'pass').length
  const pandaPassCount = pandaTimeline60.filter((c) => c.status === 'pass').length
  const pandaFailCount = pandaTimeline60.length - pandaPassCount

  const candyPassRate = Number(
    ((candyPassCount / candyTimeline60.length) * 100).toFixed(1)
  )
  const pandaPassRate = Number(
    ((pandaPassCount / pandaTimeline60.length) * 100).toFixed(1)
  )

  const qualityTrend24 = candyTimeline60.slice(-24).map((item) => ({
    time: item.timeLabel,
    score: item.score,
    reasoningTokens: item.reasoningTokens,
  }))

  const recent5 = qualityTrend24.slice(-5)
  const recentAvgScore =
    recent5.length > 0
      ? Number(
          (
            recent5.reduce((acc, item) => acc + item.score, 0) / recent5.length
          ).toFixed(1)
        )
      : score

  const lastCheckedAt = pool[0]?.lastProbedAt ?? new Date().toISOString()
  const lastCheckedFullTime = formatFullTimestamp(lastCheckedAt)

  return {
    model: group.probeConfig.targetModel,
    apiMode: group.probeConfig.apiMode,
    reasoningEffort: group.probeConfig.reasoningEffort,
    status,
    score,
    recentAvgScore,
    breakdown,
    reasoningIntegrityRate,
    modelConsistencyRate,
    logicPassRate: candyPassRate,
    pandaPassRate,
    avgReasoningTokens,
    scheduleSummary: formatCadenceLabel(group.probeConfig, group.enabled ?? true),
    pandaScheduleSummary: formatPandaCadence(
      group.probeConfig,
      group.enabled ?? true
    ),
    lastCheckedAt,
    lastCheckedFullTime,
    qualityTrend24,
    candyPassCount,
    candyTotalCount: candyTimeline60.length,
    candyTimeline60,
    pandaPassCount,
    pandaTotalCount: pandaTimeline60.length,
    pandaFailCount,
    pandaTimeline60,
    pandaSamples: buildPandaSamples(group.probeConfig.targetModel),
    latestCandySample: {
      seed: 'candy-4b21a7',
      timeLabel: '3 分钟前',
      fullTime: lastCheckedFullTime,
      prompt:
        '【动态约束糖果题 #4b21a7】陈安、周宁、陆川初始分别有 42、18、25 颗糖果。执行 4 轮操作：\n1) 若陈安为偶数，给周宁自己一半再加 1 颗；\n2) 周宁把自己当前糖果按向下取整分成 3 份，把其中 1 份给陆川；\n3) 若陆川此时超过 26 颗，把超出 26 颗的部分退回给陈安，否则从陈安拿走 3 颗；\n4) 最后每人吃掉 1 颗。仅返回严格 JSON：{"chen": int, "zhou": int, "lu": int, "total": int}。',
      expectedJson: { chen: 23, zhou: 30, lu: 29, total: 82 },
      actualJson: { chen: 23, zhou: 30, lu: 29, total: 82 },
      reasoningTokens: avgReasoningTokens,
      passed: status === 'healthy',
      note: '每次探测由 Go 后端随机抽模板并生成新参数与标准答案，杜绝上游缓存与背题；四轮条件分支与取整推导 100% 精确命中。',
    },
  }
}

function resolveLineStatus(
  healthyWeightRatio: number,
  score: number,
  weightThreshold: number,
  scoreThreshold: number
): LineStatus {
  if (healthyWeightRatio >= weightThreshold && score >= scoreThreshold) {
    return 'healthy'
  }
  if (healthyWeightRatio >= 0.4 && score >= 65) {
    return 'degraded'
  }
  return 'unhealthy'
}
