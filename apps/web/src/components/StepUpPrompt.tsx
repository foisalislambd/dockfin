import { useEffect, useRef, useState } from 'react'
import { api, ApiError, setStepUpHandler } from '../lib/api'
import { Btn } from './ui/Button'
import { Input } from './ui/Input'
import { Modal } from './ui/Modal'

// StepUpPrompt registers the step-up handler used by lib/api: when a
// sensitive action returns 403 step_up_required, this modal asks for the
// password or a TOTP code, posts /auth/step-up, and the original request
// retries once. Mount it on pages with sensitive actions (Security,
// Settings). Cancelling resolves false and the original error surfaces.
export function StepUpPrompt() {
  const [open, setOpen] = useState(false)
  const [password, setPassword] = useState('')
  const [code, setCode] = useState('')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const resolveRef = useRef<((ok: boolean) => void) | null>(null)

  useEffect(() => {
    setStepUpHandler(
      () =>
        new Promise<boolean>((resolve) => {
          // A second concurrent prompt joins the first instead of stacking.
          if (resolveRef.current) {
            const prev = resolveRef.current
            resolveRef.current = (ok) => {
              prev(ok)
              resolve(ok)
            }
            return
          }
          resolveRef.current = resolve
          setPassword('')
          setCode('')
          setError('')
          setOpen(true)
        }),
    )
    return () => setStepUpHandler(null)
  }, [])

  const finish = (ok: boolean) => {
    setOpen(false)
    setPassword('')
    setCode('')
    const resolve = resolveRef.current
    resolveRef.current = null
    resolve?.(ok)
  }

  const submit = async () => {
    if (busy) return
    setBusy(true)
    setError('')
    try {
      await api.stepUp({
        password: password || undefined,
        code: code.trim() || undefined,
      })
      finish(true)
    } catch (e) {
      if (e instanceof ApiError && e.code === 'step_up_unavailable') {
        setError('This account has no password or authenticator code. Sign in again, then retry.')
      } else {
        setError(e instanceof Error ? e.message : 'Verification failed')
      }
    } finally {
      setBusy(false)
    }
  }

  if (!open) return null
  return (
    <Modal title="Confirm it's you" onClose={() => finish(false)}>
      <div className="space-y-4">
        <p className="text-sm text-gray-600 dark:text-gray-400">
          This action needs a recent sign-in. Enter your password or an authenticator code to
          continue.
        </p>
        <Input
          label="Password"
          type="password"
          autoComplete="current-password"
          required={false}
          value={password}
          onChange={setPassword}
        />
        <Input
          label="Authenticator code"
          autoComplete="one-time-code"
          required={false}
          value={code}
          onChange={setCode}
        />
        {error && <p className="text-sm text-red-600 dark:text-red-400">{error}</p>}
        <div className="flex justify-end gap-2">
          <Btn onClick={() => finish(false)} disabled={busy}>
            Cancel
          </Btn>
          <Btn primary onClick={submit} disabled={busy || (!password && !code.trim())}>
            {busy ? 'Verifying…' : 'Confirm'}
          </Btn>
        </div>
      </div>
    </Modal>
  )
}
