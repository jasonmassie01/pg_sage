// Protect a pending draft when the picker changes the scope or a hash link
// replaces the mounted route. A guard can take ownership of this transition.
export function withNavigation(proceed, onHold) {
  const event = new CustomEvent('sage:before-navigation', { cancelable: true, detail: proceed })
  if (window.dispatchEvent(event)) proceed()
  else onHold?.()
}
