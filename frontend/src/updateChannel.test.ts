import { describe, expect, it } from 'vitest'
import {
  defaultUpdateChannelForVersion,
  normalizeUpdateChannel,
  resolveUpdateChannel,
} from './updateChannel'

describe('updateChannel', () => {
  it('defaults to beta for SemVer prerelease versions and stable otherwise', () => {
    expect(defaultUpdateChannelForVersion('1.0.24')).toBe('stable')
    expect(defaultUpdateChannelForVersion('v1.0.24')).toBe('stable')
    expect(defaultUpdateChannelForVersion('1.0.24-beta.1')).toBe('beta')
    expect(defaultUpdateChannelForVersion('v1.0.24-beta.10')).toBe('beta')
    expect(defaultUpdateChannelForVersion('1.0.24-rc.1')).toBe('beta')
    expect(defaultUpdateChannelForVersion('0.1.0-dev')).toBe('stable')
    expect(defaultUpdateChannelForVersion('dev')).toBe('stable')
    expect(defaultUpdateChannelForVersion('')).toBe('stable')
  })

  it('normalizes explicit channel values', () => {
    expect(normalizeUpdateChannel('stable')).toBe('stable')
    expect(normalizeUpdateChannel(' BETA ')).toBe('beta')
    expect(normalizeUpdateChannel('nightly')).toBe('')
    expect(normalizeUpdateChannel(undefined)).toBe('')
  })

  it('prefers explicit user selection over smart default', () => {
    expect(resolveUpdateChannel('stable', '1.0.24-beta.1')).toBe('stable')
    expect(resolveUpdateChannel('beta', '1.0.24')).toBe('beta')
    expect(resolveUpdateChannel('', '1.0.24-beta.1')).toBe('beta')
    expect(resolveUpdateChannel('', '1.0.24')).toBe('stable')
  })
})
