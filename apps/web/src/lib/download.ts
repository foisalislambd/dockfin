/** Download text as a file. Revoke is delayed: immediate revoke can cancel the download in some browsers. */
export function downloadText(filename: string, text: string, type = 'text/plain'): void {
  const safeName = filename.replace(/[\\/:*?"<>|]/g, '_') || 'download.txt'
  const blob = new Blob([text], { type })
  const url = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = url
  a.download = safeName
  document.body.appendChild(a)
  a.click()
  a.remove()
  window.setTimeout(() => URL.revokeObjectURL(url), 4000)
}
