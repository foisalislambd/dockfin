const ANSI_RE = /\u001b\[[0-9;?]*[ -/]*[@-~]|\u001b\][^\u0007\u001b]*(?:\u0007|\u001b\\)|\u001b[@-Z\\-_]/g
// Keep tab; drop other C0/C1 controls so log output cannot spoof lines via CR/backspace tricks.
const CONTROL_RE = /[\u0000-\u0008\u000b-\u001f\u007f-\u009f]/g
// Bidi overrides/isolates and zero-width chars let untrusted log output
// visually reorder or hide text (Trojan-Source style spoofing in the panel).
const BIDI_RE = /[\u200b-\u200f\u202a-\u202e\u2060-\u2064\u2066-\u2069\ufeff]/g

export const MAX_LOG_LINE_CHARS = 8192

/** Strip ANSI escapes and control characters from untrusted log text before rendering. */
export function cleanLogLine(line: string): string {
  const clean = line.replace(ANSI_RE, '').replace(CONTROL_RE, '').replace(BIDI_RE, '')
  // One unbounded line (minified blob, binary spew) must not balloon the DOM.
  return clean.length > MAX_LOG_LINE_CHARS
    ? `${clean.slice(0, MAX_LOG_LINE_CHARS)}… [truncated]`
    : clean
}

export const MAX_LOG_LINES = 2000

export function appendLogLines(prev: string[], next: string[], max = MAX_LOG_LINES): string[] {
  if (!next.length) return prev
  const merged = prev.length + next.length <= max ? [...prev, ...next] : [...prev, ...next].slice(-max)
  return merged
}
