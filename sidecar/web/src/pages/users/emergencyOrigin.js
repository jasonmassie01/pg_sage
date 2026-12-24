export function safeForEmergency(location) {
  const loopback = ['127.0.0.1', 'localhost', '[::1]']
  return location.protocol === 'https:' ||
    (location.protocol === 'http:' && loopback.includes(location.hostname))
}
