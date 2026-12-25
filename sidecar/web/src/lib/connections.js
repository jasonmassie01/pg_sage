// A browser opens six connections to one host over plain HTTP, and every
// visible dashboard tab holds one for its event stream (WEB-01). Before a
// stop or resume the sending tab asks all tabs to give theirs back, so the
// request cannot wait behind them.

const CHANNEL = 'pg_sage_live'
const RELEASE = 'release'
export const PAUSE_MS = 15_000

let channel = null
let sending = 0
let timer = null
const members = new Set()

// connectionsHeld: while true, no stream is opened and no read starts.
export function connectionsHeld() {
  return sending > 0 || timer !== null
}

function resumeAll() {
  if (connectionsHeld()) return
  members.forEach(member => member.resume())
}

function releaseAll() {
  members.forEach(member => member.release())
}

function pause() {
  clearTimeout(timer)
  timer = setTimeout(() => {
    timer = null
    resumeAll()
  }, PAUSE_MS)
  releaseAll()
}

function openChannel() {
  if (channel || typeof BroadcastChannel !== 'function') return
  try {
    channel = new BroadcastChannel(CHANNEL)
    channel.onmessage = event => {
      if (event.data === RELEASE) pause()
    }
  } catch (error) {
    if (!(error instanceof DOMException)) throw error
    // A browser can expose the API while denying access to this origin.
    channel = null
  }
}

// joinConnections registers a stream or a poll: release() gives its
// connection back, resume() may take one again. It returns the way out.
export function joinConnections(member) {
  openChannel()
  members.add(member)
  return () => members.delete(member)
}

// releaseConnections frees the connections of every tab. This tab waits
// until the returned function is called, the others for PAUSE_MS.
export function releaseConnections() {
  openChannel()
  try {
    channel?.postMessage(RELEASE)
  } catch (error) {
    if (!(error instanceof DOMException)) throw error
    // Cross-tab coordination is optional. Always release our own stream.
    channel?.close?.()
    channel = null
  }
  sending += 1
  releaseAll()
  let done = false
  return () => {
    if (done) return
    done = true
    sending -= 1
    resumeAll()
  }
}
