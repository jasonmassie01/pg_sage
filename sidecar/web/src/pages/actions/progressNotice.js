// Do not keep approval material or a durable browser queue. Only a live,
// matching decision can start a read-only follow-up on this page.
export const progressEvent = 'sage:change-started'

export function announceProgress(offer) {
  if (offer) window.dispatchEvent(new CustomEvent(progressEvent, { detail: offer }))
}
