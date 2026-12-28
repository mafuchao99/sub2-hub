import { getChannelSkipReason } from '@/mock/data'
import type { Sub2Group, UpstreamChannel } from '@/types/monitor'

export type ChannelCategory = 'active' | 'standby' | 'filtered'

export function isSub2GroupActive(group: Sub2Group): boolean {
  return (group.sub2Status ?? 'active').trim().toLowerCase() === 'active'
}

export function isSub2ChannelActive(channel: UpstreamChannel): boolean {
  const status = (channel.sub2Status ?? 'active').trim().toLowerCase()
  return status === 'active' && channel.sub2Schedulable
}

export function isDirectApiKeyType(accountType: string): boolean {
  const t = (accountType ?? '').trim().toLowerCase()
  return t === 'apikey' || t === 'api_key'
}

/**
 * Returns a blocking reason from sub2 state or group filter rules independent of probeEnabled.
 * When null, the channel is eligible to be probed as soon as probeEnabled is toggled on.
 */
export function getChannelRuleBlockReason(
  group: Sub2Group,
  channel: UpstreamChannel
): string | null {
  const rules = group.probeConfig.filterRules
  const chStatus = (channel.sub2Status ?? 'active').trim().toLowerCase()
  if (chStatus === 'removed') {
    return '已在 sub2api 中删除或移出分组'
  }
  if (rules.onlyApiKey && !isDirectApiKeyType(channel.accountType)) {
    return '非 apikey 账号'
  }
  if (rules.onlySchedulable && (!channel.sub2Schedulable || chStatus !== 'active')) {
    return chStatus !== 'active' ? `sub2 状态：${chStatus}` : 'sub2 已停调度'
  }
  const matchedKw = rules.excludeKeywords.find(
    (kw) =>
      kw.trim() && channel.name.toLowerCase().includes(kw.trim().toLowerCase())
  )
  if (matchedKw) {
    return `命中排除词「${matchedKw}」`
  }
  return null
}

export function resolveChannelSkipReason(
  group: Sub2Group,
  channel: UpstreamChannel,
  isLiveBackend: boolean
): string | null {
  if (isLiveBackend && typeof channel.skipReason === 'string') {
    return channel.skipReason.trim() ? channel.skipReason : null
  }
  return getChannelSkipReason(group, channel)
}

export function classifyChannel(
  group: Sub2Group,
  channel: UpstreamChannel,
  skipReason: string | null
): ChannelCategory {
  if (skipReason === null) return 'active'
  const ruleBlock = getChannelRuleBlockReason(group, channel)
  if (ruleBlock !== null) return 'filtered'
  return 'standby'
}

export function getSub2ChannelLabel(channel: UpstreamChannel): {
  label: string
  active: boolean
} {
  const status = (channel.sub2Status ?? 'active').trim().toLowerCase()
  if (status === 'active' && channel.sub2Schedulable) {
    return { label: 'sub2 在线', active: true }
  }
  if (status === 'active' && !channel.sub2Schedulable) {
    return { label: 'sub2 停调度', active: false }
  }
  if (status === 'inactive' || status === 'disabled') {
    return { label: 'sub2 已停用', active: false }
  }
  if (status === 'error') {
    return { label: 'sub2 异常', active: false }
  }
  return { label: `sub2 ${status || '停用'}`, active: false }
}
