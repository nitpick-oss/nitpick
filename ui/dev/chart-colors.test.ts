import { readdirSync, readFileSync } from 'node:fs'
import path from 'node:path'
import { describe, expect, it } from 'vitest'
import { MEASURES } from '../src/lib/measures.ts'

const components = path.resolve(import.meta.dirname, '../src/components')
const css = readFileSync(path.resolve(import.meta.dirname, '../src/index.css'), 'utf8')

/** The declarations of a rule such as `:root` or `.dark`, which hold no nested braces. */
function block(selector: string): Record<string, string> {
  const m = new RegExp(`(?:^|\\n)\\s*${selector.replace('.', '\\.')}\\s*\\{([^}]*)\\}`).exec(css)
  if (!m) throw new Error(`index.css has no ${selector} rule`)
  const out: Record<string, string> = {}
  for (const d of m[1].matchAll(/(--[\w-]+)\s*:\s*([^;]+);/g)) out[d[1]] = d[2].trim()
  return out
}

/** The value a chart color resolves to under a theme: its own declaration, through any var(). */
function resolve(theme: Record<string, string>, name: string): string {
  let v = theme[name] ?? block('.chart-usage')[name]
  for (let i = 0; v?.startsWith('var(') && i < 5; i++) v = theme[v.slice(4, -1)]
  if (!v) throw new Error(`${name} does not resolve`)
  return v
}

// WCAG relative luminance of a color given as #rrggbb or oklch(L C h).
function luminance(color: string): number {
  const hex = /^#([0-9a-f]{6})$/i.exec(color)
  if (hex) {
    const [r, g, b] = [0, 2, 4].map((i) => parseInt(hex[1].slice(i, i + 2), 16) / 255).map((c) => (c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4))
    return 0.2126 * r + 0.7152 * g + 0.0722 * b
  }
  const ok = /^oklch\(\s*([\d.]+)\s+([\d.]+)\s+([\d.]+)/.exec(color)
  if (!ok) throw new Error(`cannot read the color ${color}`)
  const [L, C, h] = [Number(ok[1]), Number(ok[2]), (Number(ok[3]) * Math.PI) / 180]
  const [a, b] = [C * Math.cos(h), C * Math.sin(h)]
  const [l, m, s] = [L + 0.3963377774 * a + 0.2158037573 * b, L - 0.1055613458 * a - 0.0638541728 * b, L - 0.0894841775 * a - 1.291485548 * b].map((x) => x ** 3)
  const lin = [4.0767416621 * l - 3.3077115913 * m + 0.2309699292 * s, -1.2684380046 * l + 2.6097574011 * m - 0.3413193965 * s, -0.0041960863 * l - 0.7034186147 * m + 1.707614701 * s].map((x) => Math.min(1, Math.max(0, x)))
  return 0.2126 * lin[0] + 0.7152 * lin[1] + 0.0722 * lin[2]
}

const contrast = (a: string, b: string) => {
  const [hi, lo] = [luminance(a), luminance(b)].sort((x, y) => y - x)
  return (hi + 0.05) / (lo + 0.05)
}

const themes = { light: block(':root'), dark: block('.dark') }

describe('the usage chart colors', () => {
  it('defines a color for every figure a chart can draw, so a bar is never painted with the SVG default of black', () => {
    expect(MEASURES.length).toBeGreaterThan(0) // Rule 10: a loop over nothing passes
    const defined = block('.chart-usage')
    for (const m of MEASURES) expect(defined[`--color-${m}`], `--color-${m}`).toMatch(/^var\(--chart-\d\)$/)
  })

  // A graphical object needs 3:1 against what it sits on (WCAG 1.4.11). Black bars on the dark card
  // measured 1.05:1, which is why they could not be seen.
  it.each(Object.entries(themes))('draws every bar at least 3:1 against the card in the %s theme', (_, theme) => {
    for (const m of MEASURES) {
      const ratio = contrast(resolve(theme, `--color-${m}`), theme['--card'])
      expect(ratio, `${m} against the card`).toBeGreaterThanOrEqual(3)
    }
  })

  it('would have caught the black bar: the SVG default does not clear 3:1 on the dark card', () => {
    expect(contrast('#000000', themes.dark['--card'])).toBeLessThan(3)
  })
})

describe('every chart container', () => {
  // shadcn writes series colors in an inline <style>, which the page's policy forbids, so a chart gets
  // them only from a class in index.css. A new chart without one is drawn black.
  it('carries a color class that index.css defines', () => {
    const sources = readdirSync(components).filter((f) => f.endsWith('.tsx') && !f.includes('.test.'))
    const charts = sources.map((f) => ({ f, text: readFileSync(path.join(components, f), 'utf8') })).filter(({ text }) => text.includes('<ChartContainer'))
    expect(charts.length).toBeGreaterThanOrEqual(2)
    for (const { f, text } of charts) {
      const cls = /<ChartContainer[^>]*className="([^"]*)"/.exec(text)?.[1].split(/\s+/).find((c) => c.startsWith('chart-'))
      expect(cls, `${f} names a chart-* class`).toBeTruthy()
      expect(css, `${f} uses ${cls}`).toMatch(new RegExp(`\\.${cls}\\s*\\{`))
    }
  })
})
