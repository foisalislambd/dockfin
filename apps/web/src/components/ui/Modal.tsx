import { useEffect, useId, useRef, type ReactNode } from 'react'
import { createPortal } from 'react-dom'

// Stack of open modals: Escape/backdrop only affect the top one, and body
// scroll-lock is released only when the last modal closes.
const modalStack: symbol[] = []
let savedOverflow: string | null = null

export function Modal({
  title,
  children,
  onClose,
  wide,
}: {
  title: string
  children: ReactNode
  onClose: () => void
  wide?: boolean
}) {
  const dialogRef = useRef<HTMLDivElement>(null)
  const titleId = useId()
  // Callers pass inline onClose arrows; depending on it would re-run the
  // effect on every parent render and steal focus back to the first control
  // while the user types in the modal.
  const onCloseRef = useRef(onClose)
  onCloseRef.current = onClose

  useEffect(() => {
    const token = Symbol('modal')
    modalStack.push(token)
    const isTop = () => modalStack[modalStack.length - 1] === token
    const root = dialogRef.current
    const focusable = () =>
      root
        ? [...root.querySelectorAll<HTMLElement>('button, [href], input, select, textarea, [tabindex]:not([tabindex="-1"])')].filter(
            (el) => !el.hasAttribute('disabled') && (el.checkVisibility?.() ?? true),
          )
        : []
    const previous = document.activeElement instanceof HTMLElement ? document.activeElement : null
    focusable()[0]?.focus()
    const onKey = (e: KeyboardEvent) => {
      if (!isTop()) return
      if (e.key === 'Escape') {
        e.stopPropagation()
        onCloseRef.current()
        return
      }
      if (e.key !== 'Tab') return
      const items = focusable()
      if (!items.length) return
      const first = items[0]
      const last = items[items.length - 1]
      if (e.shiftKey && document.activeElement === first) {
        e.preventDefault()
        last.focus()
      } else if (!e.shiftKey && document.activeElement === last) {
        e.preventDefault()
        first.focus()
      }
    }
    window.addEventListener('keydown', onKey)
    if (savedOverflow === null) {
      savedOverflow = document.body.style.overflow
      document.body.style.overflow = 'hidden'
    }
    return () => {
      window.removeEventListener('keydown', onKey)
      const idx = modalStack.indexOf(token)
      if (idx >= 0) modalStack.splice(idx, 1)
      if (modalStack.length === 0 && savedOverflow !== null) {
        document.body.style.overflow = savedOverflow
        savedOverflow = null
      }
      previous?.focus()
    }
  }, [])

  return createPortal(
    <div
      className="panel-modal-backdrop"
      onClick={() => onCloseRef.current()}
      role="presentation"
    >
      <div
        ref={dialogRef}
        className={`panel-modal w-full p-5 ${wide ? 'max-w-xl' : 'max-w-md'}`}
        role="dialog"
        aria-modal="true"
        aria-labelledby={titleId}
        onClick={(e) => e.stopPropagation()}
      >
        <div className="mb-4 flex items-center justify-between">
          <h3 id={titleId} className="text-lg font-medium text-gray-900 dark:text-white">{title}</h3>
          <button
            type="button"
            onClick={() => onCloseRef.current()}
            className="rounded-md p-1 text-gray-500 hover:bg-gray-100 dark:text-gray-400 dark:hover:bg-white/10"
            aria-label="Close"
          >
            ✕
          </button>
        </div>
        {children}
      </div>
    </div>,
    document.body,
  )
}
