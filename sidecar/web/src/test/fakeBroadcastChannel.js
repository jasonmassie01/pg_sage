// FakeBroadcastChannel delivers a message at once to every other channel of
// the same name, so a test can play a second tab: open one, post to it and
// read what it received.
export class FakeBroadcastChannel {
  static open = new Set()

  constructor(name) {
    this.name = name
    this.onmessage = null
    this.received = []
    FakeBroadcastChannel.open.add(this)
  }

  postMessage(data) {
    for (const other of [...FakeBroadcastChannel.open]) {
      if (other === this || other.name !== this.name) continue
      other.received.push(data)
      other.onmessage?.(new MessageEvent('message', { data }))
    }
  }

  close() { FakeBroadcastChannel.open.delete(this) }
}
