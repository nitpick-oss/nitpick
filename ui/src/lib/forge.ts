// Links from the hub to the forge a review ran on.
//
// A review records its repository as owner/name and its pull request as pull/N, text a
// client posted, and not which host they are on. The server names the host in a meta tag.
// Every link built here is followed by a signed-in browser, so nothing posted is put into
// one without being checked first, and a value that fails the check gives no link at all.

const NAME = /^[A-Za-z0-9_.-]+$/
const ALL_DOTS = /^\.+$/
const PULL = /^pull\/([1-9][0-9]{0,8})$/
const COMMIT = /^[0-9a-fA-F]{7,64}$/
const MAX_LINE = 10_000_000

/**
 * The address of the forge, from the page, or '' when there is none that can be followed.
 * The server checks it before it writes it, and it is checked again here, since a page from
 * an older server has no tag and the tag is read as text.
 */
export function forgeBase(): string {
  const raw = document.querySelector<HTMLMetaElement>('meta[name="nitpick-forge"]')?.content?.trim() ?? ''
  if (!raw || /[?#\s]/.test(raw)) return ''
  try {
    const u = new URL(raw)
    if ((u.protocol !== 'https:' && u.protocol !== 'http:') || u.username || u.password || !u.hostname) return ''
    return `${u.origin}${u.pathname.replace(/\/+$/, '')}`
  } catch {
    return ''
  }
}

/**
 * owner/name as a path, or null for anything else: a name with a slash in it, or one made only
 * of dots, would leave its place in the address. What NAME allows needs no encoding, so a
 * name that passes is written as it is.
 */
function repoPath(repo: string): string | null {
  const parts = repo.split('/')
  if (parts.length !== 2 || parts.some((p) => !NAME.test(p) || ALL_DOTS.test(p))) return null
  return repo
}

/** The pull request a ref names, as a number, or null for a ref that is not one. */
export function pullNumber(ref: string | undefined): string | null {
  return ref?.match(PULL)?.[1] ?? null
}

/** The pull request page, or null when the repository or the ref cannot be linked. */
export function pullUrl(base: string, repo: string, ref: string | undefined): string | null {
  const path = repoPath(repo)
  const n = pullNumber(ref)
  return base && path && n ? `${base}/${path}/pull/${n}` : null
}

/**
 * A file at the reviewed commit, with the lines a finding covers selected. A path that goes
 * up a directory, or has an empty part, is refused: the browser would resolve it to a place
 * outside the repository.
 */
export function fileUrl(base: string, repo: string, commit: string | undefined, path: string, line?: number, endLine?: number): string | null {
  const repoPart = repoPath(repo)
  const parts = path.split('/')
  if (!base || !repoPart || !commit || !COMMIT.test(commit) || parts.some((p) => p === '' || ALL_DOTS.test(p))) return null
  const file = parts.map(encodeURIComponent).join('/')
  const valid = (n: number | undefined): n is number => Number.isInteger(n) && n! >= 1 && n! <= MAX_LINE
  const lines = !valid(line) ? '' : valid(endLine) && endLine > line ? `#L${line}-L${endLine}` : `#L${line}`
  return `${base}/${repoPart}/blob/${commit}/${file}${lines}`
}
