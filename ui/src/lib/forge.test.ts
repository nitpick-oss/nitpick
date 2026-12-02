import { afterEach, describe, expect, it } from 'vitest'
import { fileUrl, forgeBase, pullNumber, pullUrl } from './forge'

function pageNames(content: string | null) {
  document.head.querySelectorAll('meta[name="nitpick-forge"]').forEach((m) => m.remove())
  if (content === null) return
  const meta = document.createElement('meta')
  meta.name = 'nitpick-forge'
  meta.content = content
  document.head.append(meta)
}
afterEach(() => pageNames(null))

const B = 'https://github.com'

describe('forgeBase', () => {
  it('is the address the page names, without a trailing slash, and keeps a path', () => {
    pageNames('https://github.com')
    expect(forgeBase()).toBe('https://github.com')
    pageNames('https://ghe.example.com/')
    expect(forgeBase()).toBe('https://ghe.example.com')
    pageNames('https://example.com/git/')
    expect(forgeBase()).toBe('https://example.com/git')
    pageNames('http://git.internal:8080')
    expect(forgeBase()).toBe('http://git.internal:8080')
  })

  // Rule 10: no tag is no links, which is what a page from a server that predates this shows.
  it('is empty when the page names none, so there are no links and not links to nowhere', () => {
    pageNames(null)
    expect(forgeBase()).toBe('')
    pageNames('')
    expect(forgeBase()).toBe('')
    pageNames('   ')
    expect(forgeBase()).toBe('')
  })

  it('refuses what is not a plain web address, though the server checks it too', () => {
    for (const bad of ['javascript:alert(1)', 'data:text/html,x', 'ftp://example.com', '//example.com', 'example.com', 'https://', 'https://user:pass@example.com', 'https://example.com?x=1', 'https://example.com#x', 'https://example.com?', 'https://exa mple.com', 'not a url']) {
      pageNames(bad)
      expect(forgeBase(), bad).toBe('')
    }
  })
})

describe('pullNumber', () => {
  it('reads pull/N and nothing else', () => {
    expect(pullNumber('pull/337')).toBe('337')
    expect(pullNumber('pull/1')).toBe('1')
    for (const bad of [undefined, '', 'pull/0', 'pull/-1', 'pull/01', 'pull/1.5', 'pull/12345678901', 'pull/1/files', 'pull/1/../x', 'refs/pull/1/head', 'pulls/1', 'PULL/1', ' pull/1', 'pull/1 ', 'pull/', 'pull/x', 'main']) {
      expect(pullNumber(bad), String(bad)).toBeNull()
    }
  })
})

describe('pullUrl', () => {
  it('links the pull request of an owner/name repository', () => {
    expect(pullUrl(B, 'nitpick-oss/nitpick', 'pull/337')).toBe('https://github.com/nitpick-oss/nitpick/pull/337')
    expect(pullUrl('https://example.com/git', 'a/b.c_d-e', 'pull/2')).toBe('https://example.com/git/a/b.c_d-e/pull/2')
  })

  it('gives no link when any part is missing or cannot be trusted', () => {
    expect(pullUrl('', 'a/b', 'pull/1')).toBeNull() // no forge
    expect(pullUrl(B, 'a/b', undefined)).toBeNull() // no pull request
    for (const repo of ['', 'a', 'a/b/c', '/a/b', 'a/b/', 'a//b', '../b', 'a/..', './b', 'a/.', '...', 'a b/c', 'a/b c', 'a/b?x=1', 'a/b#x', 'a/b%2F..', 'a\\b/c', 'a/b\n', 'ö/b', 'javascript:alert(1)//x']) {
      expect(pullUrl(B, repo, 'pull/1'), repo).toBeNull()
    }
  })
})

describe('fileUrl', () => {
  const sha = 'a1b2c3d4e5f6'
  it('links a file at the commit, with the lines selected', () => {
    expect(fileUrl(B, 'a/b', sha, 'pkg/x.go', 8)).toBe(`https://github.com/a/b/blob/${sha}/pkg/x.go#L8`)
    expect(fileUrl(B, 'a/b', sha, 'pkg/x.go', 8, 12)).toBe(`https://github.com/a/b/blob/${sha}/pkg/x.go#L8-L12`)
    expect(fileUrl(B, 'a/b', sha, 'x.go')).toBe(`https://github.com/a/b/blob/${sha}/x.go`) // no line: the file
  })

  it('selects one line when the end is not after the start, or is not a line', () => {
    for (const end of [8, 3, 0, -1, 1.5, NaN, undefined]) expect(fileUrl(B, 'a/b', sha, 'x.go', 8, end)).toBe(`https://github.com/a/b/blob/${sha}/x.go#L8`)
  })

  it('names no line for a line that is not one', () => {
    for (const line of [0, -3, 2.5, NaN, 10_000_001, undefined]) expect(fileUrl(B, 'a/b', sha, 'x.go', line as number)).toBe(`https://github.com/a/b/blob/${sha}/x.go`)
  })

  it('encodes each part of a path, so a name cannot start a query or a fragment or climb out', () => {
    expect(fileUrl(B, 'a/b', sha, 'my dir/a#b?c%d.go', 1)).toBe(`https://github.com/a/b/blob/${sha}/my%20dir/a%23b%3Fc%25d.go#L1`)
    expect(fileUrl(B, 'a/b', sha, 'ünï/ö.go', 1)).toContain('/%C3%BCn%C3%AF/%C3%B6.go')
  })

  it('gives no link for a path that leaves the repository or has an empty part', () => {
    for (const path of ['', '../x.go', 'a/../b.go', 'a/..', '..', '.', './x.go', 'a/./b.go', '/x.go', 'a//b.go', 'a/', '...']) expect(fileUrl(B, 'a/b', sha, path, 1), path).toBeNull()
  })

  it('gives no link for a commit that is not a hash, or a repository that cannot be linked', () => {
    for (const commit of [undefined, '', 'main', 'abc', 'a1b2c3', 'zzzzzzz', `${sha}/../x`, `${sha} `, 'a1b2c3d?x', 'a'.repeat(65)]) expect(fileUrl(B, 'a/b', commit, 'x.go', 1), String(commit)).toBeNull()
    expect(fileUrl(B, 'a/b/c', sha, 'x.go', 1)).toBeNull()
    expect(fileUrl('', 'a/b', sha, 'x.go', 1)).toBeNull()
  })
})
