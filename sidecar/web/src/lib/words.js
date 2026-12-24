import { zonedParts } from './time'

const units = ['MB', 'GB', 'TB']
const months = 'Jan Feb Mar Apr May Jun Jul Aug Sep Oct Nov Dec'.split(' ')
const number = new Intl.NumberFormat('en-US', { maximumFractionDigits: 1 })
const valid = value => Number.isFinite(value) && value >= 0
const nearest = (n, digits = 0) => Math.round(n * 10 ** digits) / 10 ** digits

export function count(n) {
  if (!valid(n) || !Number.isSafeInteger(n)) return ''
  if (n < 1000) return String(n)
  if (n < 1e6) {
    const step = 10 ** (Math.floor(Math.log10(n)) - 1)
    const rounded = Math.round(n / step) * step
    if (rounded < 1e6) return number.format(rounded)
  }
  const millions = nearest(n / 1e6, 1)
  return millions >= 1000 ? nearest(n / 1e9, 1) + ' billion' : millions + ' million'
}

export function countOf(n, one, many) {
  const text = count(n)
  return text && text + ' ' + (n === 1 ? one : many)
}

export function percent(n) {
  if (!valid(n)) return ''
  return n > 0 && n < 1 ? 'less than 1%' : Math.floor(n) + '%'
}

export function slower(n) {
  if (!valid(n)) return ''
  return n < 100 ? percent(n) + ' slower' : Math.round(1 + n / 100) + ' times slower'
}

export function size(bytes) {
  if (!valid(bytes)) return ''
  if (bytes < 1024 ** 2) return 'less than 1 MB'
  let n = bytes / 1024 ** 2
  let unit = 0
  while (n >= 1024 && unit < units.length - 1) { n /= 1024; unit++ }
  return nearest(n, n < 10 ? 1 : 0) + ' ' + units[unit]
}

export function duration(seconds) {
  if (!valid(seconds)) return ''
  if (seconds < 0.001) return 'less than 0.001 seconds'
  if (seconds < 1) {
    const rounded = nearest(seconds, -Math.floor(Math.log10(seconds)))
    return rounded + (rounded === 1 ? ' second' : ' seconds')
  }
  const [divisor, label] = seconds < 90 ? [1, 'second'] :
    seconds < 5400 ? [60, 'minute'] : seconds < 259200 ? [3600, 'hour'] :
      seconds < 5184000 ? [86400, 'day'] : [2592000, 'month']
  const n = Math.round(seconds / divisor)
  return n + ' ' + label + (n === 1 ? '' : 's')
}

function parts(value, zone) {
  try {
    const p = zonedParts(value, zone)
    if (typeof p === 'object') return p
  } catch (err) {
    if (!(err instanceof RangeError)) throw err
    const p = zonedParts(value, 'utc')
    if (typeof p === 'object') return { ...p, fallback: ' UTC' }
  }
  return null
}

const dateLabel = p => Number(p.day) + ' ' + months[Number(p.month) - 1]

export function day(value, zone) {
  const p = parts(value, zone)
  return p ? dateLabel(p) + ' ' + p.year + (p.fallback || '') : ''
}

export function clock(value, now = Date.now(), zone) {
  const p = parts(value, zone)
  const current = parts(now, zone)
  if (!p || !current) return ''
  let prefix = ''
  if (p.year !== current.year) prefix = dateLabel(p) + ' ' + p.year + ' '
  else if (p.month !== current.month || p.day !== current.day) prefix = dateLabel(p) + ' '
  return prefix + p.hour + ':' + p.minute + (p.fallback || '')
}
