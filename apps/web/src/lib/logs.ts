const ANSI_RE = /\u001b\[[0-9;?]*[ -/]*[@-~]|\u001b\][^\u0007\u001b]*(?:\u0007|\u001b\\)|\u001b[@-Z\\-_]/g
// Keep tab; drop other C0/C1 controls so log output cannot spoof lines via CR/backspace tricks.
const CONTROL_RE = /[\u0000-\u0008\u000b-\u001f\u007f-\u009f]/g

/** Strip ANSI escapes and control characters from untrusted log text before rendering. */
export function cleanLogLine(line: string): string {
  return line.replace(ANSI_RE, '').replace(CONTROL_RE, '')
}

export const MAX_LOG_LINES = 2000

export function appendLogLines(prev: string[], next: string[], max = MAX_LOG_LINES): string[] {
  if (!next.length) return prev
  const merged = prev.length + next.length <= max ? [...prev, ...next] : [...prev, ...next].slice(-max)
  return merged
}
