import type { UpdateChannel } from './types'

const SEMVER_WITH_OPTIONAL_PRE = /^v?(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-((?:0|[1-9][0-9]*|[0-9A-Za-z-]*[A-Za-z-][0-9A-Za-z-]*)(?:\.(?:0|[1-9][0-9]*|[0-9A-Za-z-]*[A-Za-z-][0-9A-Za-z-]*))*))?$/

export const UPDATE_CHANNEL_LABELS: Record<UpdateChannel, string> = {
  stable: '稳定版',
  beta: 'Beta 版',
}

export function normalizeUpdateChannel(value: string | undefined): UpdateChannel | '' {
  const normalized = value?.trim().toLowerCase()
  if (normalized === 'stable' || normalized === 'beta') return normalized
  return ''
}

export function defaultUpdateChannelForVersion(version: string | undefined): UpdateChannel {
  const trimmed = version?.trim() ?? ''
  const match = SEMVER_WITH_OPTIONAL_PRE.exec(trimmed)
  if (!match) return 'stable'
  const prerelease = match[4]
  if (!prerelease) return 'stable'
  const firstIdentifier = prerelease.split('.')[0] ?? ''
  if (firstIdentifier.toLowerCase() === 'dev') return 'stable'
  return 'beta'
}

export function resolveUpdateChannel(
  explicitChannel: string | undefined,
  version: string | undefined
): UpdateChannel {
  return normalizeUpdateChannel(explicitChannel) || defaultUpdateChannelForVersion(version)
}
