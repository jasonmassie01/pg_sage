import { writeFile } from 'node:fs/promises'

// Executed in Chromium. There is no API object in this context. Allow ordinary
// vertical scrolling, while checking all text fragments for local clipping.
function readGuide(panel) {
  const root = document.documentElement
  function fits(rect, parent) {
    if (rect.left < -1 || rect.right > root.clientWidth + 1 ||
        rect.top + scrollY < -1 || rect.bottom + scrollY > root.scrollHeight + 1) return false
    for (let node = parent; node && node !== document.body; node = node.parentElement) {
      const style = getComputedStyle(node)
      const box = node.getBoundingClientRect()
      if (style.clipPath !== 'none' || style.color === 'rgba(0, 0, 0, 0)') return false
      if (style.overflowX !== 'visible' &&
          (rect.left < box.left - 1 || rect.right > box.right + 1)) return false
      if (style.overflowY !== 'visible' &&
          (rect.top < box.top - 1 || rect.bottom > box.bottom + 1)) return false
    }
    return rect.width > 0 && rect.height > 0
  }
  function visible(node) {
    const walker = document.createTreeWalker(node, NodeFilter.SHOW_TEXT)
    while (walker.nextNode()) {
      const text = walker.currentNode
      if (!text.data.trim()) continue
      const parent = text.parentElement
      if (!parent.checkVisibility({ opacityProperty: true, visibilityProperty: true })) return false
      const range = document.createRange()
      range.selectNodeContents(text)
      const rects = Array.from(range.getClientRects()).filter(r => r.width > 0)
      if (!rects.length || !rects.every(r => fits(r, parent))) return false
    }
    return true
  }
  function readRow(item) {
    const details = item.querySelectorAll(':scope > p')
    const detail = details[0]?.innerText ?? ''
    const text = item.innerText
    const header = detail && text.endsWith(detail) ? text.slice(0, -detail.length).trim() : ''
    const range = document.createRange()
    if (details[0]) range.selectNodeContents(details[0])
    const rects = Array.from(range.getClientRects()).filter(r => r.width > 0)
    const lines = new Set(rects.map(r => Math.round(r.top))).size
    const left = rects.length ? Math.floor(Math.min(...rects.map(r => r.left))) : -1
    const right = rects.length ? Math.ceil(Math.max(...rects.map(r => r.right))) : -1
    return { header, detail, lines, left, right, visible: details.length === 1 && visible(item) }
  }
  const rows = Array.from(panel.querySelectorAll('ol > li'), readRow)
  const note = panel.querySelector(':scope > p')
  const scope = note && visible(note) ? note.innerText : ''
  return { rows, scope, body: document.body.innerText, viewport: innerWidth }
}

function summarize({ rows, scope, body, viewport }) {
  const others = body.replace(rows[4]?.detail ?? '', '')
  const terms = /pg_column_compression|default_toast_compression|compress\w*|lz4|pglz|\bTOAST\b/gi
  const receipts = body.match(/(?:Saved as|Reused) revision \d+\./g) ?? []
  return { rows, scope, receipts, outside: (others.match(terms) ?? []).slice(0, 16), viewport }
}

// A separate, bounded layout capture beside the original screenshots. Keep
// the two driver stdout schemas and byte limits unchanged. No app requests.
export async function captureGuide(page, step, width) {
  if (!Number.isInteger(step) || step < 1 || step > 20 || ![390, 1280].includes(width)) {
    throw new Error('guide-position')
  }
  const heading = page.getByRole('heading', { name: 'Steps', exact: true })
  const screen = await heading.locator('..').evaluate(readGuide)
  const data = JSON.stringify(summarize(screen)) + '\n'
  if (Buffer.byteLength(data) > 8192) throw new Error('guide-size')
  const path = new URL('./brief-capture/guide-' + step + '-' + width + '.json', import.meta.url)
  await writeFile(path, data, { flag: 'wx', mode: 0o600 })
}
