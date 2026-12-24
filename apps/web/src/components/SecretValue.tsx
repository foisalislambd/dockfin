import { Copy, Eye, EyeOff } from 'lucide-react'
import { useEffect, useRef, useState } from 'react'
import { isSecretEnv } from '../lib/secrets'

const MASK = '••••••••••••'

export function SecretValue({
  value,
  secret = true,
  className = '',
  hasValue,
  onReveal,
  identityKey,
}: {
  value?: string | null
  secret?: boolean
  className?: string
  /** Masked-list mode: plaintext is fetched via onReveal only on eye click. */
  hasValue?: boolean
  onReveal?: () => Promise<string>
  /** Row/resource identity. Changing it re-masks and drops any revealed
   *  plaintext, even when value/hasValue look identical (masked lists). */
  identityKey?: string
}) {
  const [open, setOpen] = useState(false)
  const [revealed, setRevealed] = useState<string | null>(null)
  const [revealError, setRevealError] = useState('')
  const text = revealed ?? value ?? ''
  const present = text !== '' || !!hasValue
  // A reused row must not auto-reveal the next secret.
  const revealGen = useRef(0)
  useEffect(() => {
    revealGen.current++
    setOpen(false)
    setRevealed(null)
    setRevealError('')
  }, [value, hasValue, identityKey])

  if (!secret && !onReveal) {
    return (
      <span className={`font-mono text-xs break-all text-gray-600 dark:text-gray-300 ${className}`}>
        {text || '—'}
      </span>
    )
  }

  const show = open && text !== ''
  return (
    <span className={`inline-flex max-w-full items-center gap-1.5 ${className}`}>
      <span className="min-w-0 flex-1 font-mono text-xs break-all text-gray-600 dark:text-gray-300">
        {show ? text : present ? MASK : '—'}
        {revealError ? <span className="text-error-500"> {revealError}</span> : null}
      </span>
      {present ? (
        <button
          type="button"
          className="inline-flex h-7 w-7 shrink-0 items-center justify-center rounded-md text-gray-400 transition hover:bg-gray-100 hover:text-gray-700 dark:hover:bg-white/10 dark:hover:text-gray-200"
          aria-label={show ? 'Hide value' : 'Show value'}
          title={show ? 'Hide' : 'Show'}
          onClick={() => {
            if (!open && revealed === null && (value ?? '') === '' && onReveal) {
              const gen = revealGen.current
              void onReveal()
                .then((v) => {
                  // Row changed while fetching: never show the old secret.
                  if (gen !== revealGen.current) return
                  setRevealed(v)
                  setOpen(true)
                })
                .catch((e: unknown) =>
                  setRevealError(e instanceof Error ? e.message : 'Reveal failed'),
                )
              return
            }
            setOpen((v) => !v)
          }}
        >
          {show ? <EyeOff className="h-3.5 w-3.5" /> : <Eye className="h-3.5 w-3.5" />}
        </button>
      ) : null}
    </span>
  )
}

export function EnvSecretCell({
  envKey,
  value,
  hasValue,
  onReveal,
  identityKey,
}: {
  envKey: string
  value?: string | null
  hasValue?: boolean
  onReveal?: () => Promise<string>
  identityKey?: string
}) {
  return (
    <SecretValue
      identityKey={identityKey ?? envKey}
      value={value}
      secret={isSecretEnv(envKey, value) || !!onReveal}
      hasValue={hasValue}
      onReveal={onReveal}
    />
  )
}

/** Password-style input with eye toggle. */
export function SecretInput({
  label,
  value,
  onChange,
  secret = true,
  required,
}: {
  label: string
  value: string
  onChange: (v: string) => void
  secret?: boolean
  required?: boolean
}) {
  const [open, setOpen] = useState(false)
  return (
    <label className="block text-sm">
      <span className="mb-1 block text-gray-500 dark:text-gray-400">{label}</span>
      <span className="relative block">
        <input
          required={required}
          type={secret && !open ? 'password' : 'text'}
          value={value}
          onChange={(e) => onChange(e.target.value)}
          autoComplete="off"
          spellCheck={false}
          className="panel-field w-full rounded-lg py-2 pr-10 pl-3 outline-none focus:border-brand-400 focus:ring-2 focus:ring-brand-500/20"
        />
        {secret ? (
          <button
            type="button"
            className="absolute top-1/2 right-1.5 inline-flex h-7 w-7 -translate-y-1/2 items-center justify-center rounded-md text-gray-400 hover:bg-gray-100 hover:text-gray-700 dark:hover:bg-white/10 dark:hover:text-gray-200"
            aria-label={open ? 'Hide value' : 'Show value'}
            onClick={() => setOpen((v) => !v)}
          >
            {open ? <EyeOff className="h-3.5 w-3.5" /> : <Eye className="h-3.5 w-3.5" />}
          </button>
        ) : null}
      </span>
    </label>
  )
}

/**
 * One-time plaintext (new token / secret / invite link): masked by default
 * so it is not sitting readable on screen (shoulder-surfing, screenshots,
 * screen shares) until the user explicitly reveals it. Copy works masked.
 */
export function MaskedSecret({
  value,
  label,
  className = '',
}: {
  value: string
  label: string
  className?: string
}) {
  const [open, setOpen] = useState(false)
  const [copied, setCopied] = useState(false)
  const [copyError, setCopyError] = useState(false)
  useEffect(() => {
    setOpen(false)
    setCopied(false)
    setCopyError(false)
  }, [value])
  return (
    <span className={`inline-flex max-w-full flex-wrap items-center gap-2 ${className}`}>
      <code className="min-w-0 flex-1 break-all font-mono text-sm">
        {open ? value : MASK}
      </code>
      <button
        type="button"
        className="inline-flex h-7 shrink-0 items-center gap-1 rounded-md px-2 text-xs font-medium text-brand-600 hover:underline dark:text-brand-400"
        aria-label={open ? `Hide ${label}` : `Reveal ${label}`}
        onClick={() => setOpen((v) => !v)}
      >
        {open ? <EyeOff className="h-3.5 w-3.5" aria-hidden /> : <Eye className="h-3.5 w-3.5" aria-hidden />}
        {open ? 'Hide' : 'Reveal'}
      </button>
      <button
        type="button"
        className="inline-flex h-7 shrink-0 items-center gap-1 rounded-md px-2 text-xs font-medium text-brand-600 hover:underline dark:text-brand-400"
        aria-label={`Copy ${label}`}
        onClick={() => {
          void navigator.clipboard.writeText(value).then(
            () => {
              setCopied(true)
              setCopyError(false)
            },
            () => setCopyError(true),
          )
        }}
      >
        <Copy className="h-3.5 w-3.5" aria-hidden />
        {copied ? 'Copied' : 'Copy'}
      </button>
      {copyError ? (
        <span className="text-xs text-error-500" role="alert">
          Copy failed — reveal it and copy manually.
        </span>
      ) : null}
    </span>
  )
}
