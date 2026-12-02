/** Names the forge in the page, as the server's tag does. Null removes it, as a page from an older server has none. */
export function pageNamesForge(content: string | null) {
  document.head.querySelectorAll('meta[name="nitpick-forge"]').forEach((m) => m.remove())
  if (content === null) return
  const meta = document.createElement('meta')
  meta.name = 'nitpick-forge'
  meta.content = content
  document.head.append(meta)
}
