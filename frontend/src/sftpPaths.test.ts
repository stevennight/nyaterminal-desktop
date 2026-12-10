import { describe, expect, it } from 'vitest'
import { parentRemotePath, resolveRemotePath, resolveRemotePathInput } from './sftpPaths'

describe('sftpPaths remote path handling', () => {
  it('supports ~ and ~/... paths without prepending the current directory', () => {
    expect(resolveRemotePath('/var/log', '~')).toBe('~')
    expect(resolveRemotePath('/var/log', '~/app/logs')).toBe('~/app/logs')
    expect(resolveRemotePathInput('/var/log', '~/app/../config')).toBe('~/config')
    expect(parentRemotePath('~/config')).toBe('~')
    expect(parentRemotePath('~')).toBe('~')
  })

  it('supports Windows OpenSSH drive paths without self-duplicating', () => {
    expect(resolveRemotePathInput('C:/Users/Administrator', 'C:/Users/Administrator/Desktop'))
      .toBe('C:/Users/Administrator/Desktop')
    expect(resolveRemotePath('C:/Users/Administrator', 'C:\\Program Files'))
      .toBe('C:/Program Files')
    expect(parentRemotePath('C:/Users')).toBe('C:/')
    expect(parentRemotePath('C:/')).toBe('C:/')
  })

  it('does not self-duplicate edited relative paths in the address bar', () => {
    expect(resolveRemotePathInput('var/log', 'var/log/nginx')).toBe('var/log/nginx')
    expect(resolveRemotePathInput('.', 'app/logs')).toBe('app/logs')
    // Child directory joining still appends same-named subdirectories properly.
    expect(resolveRemotePath('app', 'app')).toBe('app/app')
  })

  it('resolves POSIX absolute and parent paths cleanly', () => {
    expect(resolveRemotePathInput('/var/log/nginx', '..')).toBe('/var/log')
    expect(parentRemotePath('/var')).toBe('/')
    expect(parentRemotePath('/')).toBe('/')
  })
})
