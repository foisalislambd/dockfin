import { useEffect, useState } from 'react'
import { api, type PanelHTTPSInfo } from '../lib/api'
import { Btn } from './ui/Button'
import { safeExternalHref } from '../lib/url'

const STATE_LABEL: Record<string, string> = {
  active: 'Active',
  issuing: 'Issuing certificate…',
  waiting: 'Waiting to issue',
  failed: 'Issuance failed — will retry',
  invalid_ip: 'No public IP configured',
  disabled: 'Disabled',
}

export function PanelHTTPSView({
  info,
  canEdit,
  busy,
  onRenew,
  onToggle,
}: {
  info: PanelHTTPSInfo | null
  canEdit: boolean
  busy: boolean
  onRenew: () => void
  onToggle: (enabled: boolean) => void
}) {
  const state = info?.state ?? 'waiting'
  const dot =
    state === 'active'
      ? 'bg-emerald-500'
      : state === 'issuing' || state === 'waiting'
        ? 'bg-amber-500'
        : 'bg-red-500'
  return (
    <div className="rounded-lg border border-gray-200 p-3 text-sm dark:border-gray-800">
      <div className="flex flex-wrap items-center gap-2">
        <span className={`h-2 w-2 rounded-full ${dot}`} aria-hidden />
        <span className="font-medium text-gray-900 dark:text-white">
          Panel HTTPS: {STATE_LABEL[state] ?? state}
        </span>
        {info?.identifier && (
          <span className="text-xs text-gray-500">
            {info.is_ip ? 'IP certificate' : 'Domain certificate'} for {info.identifier}
          </span>
        )}
      </div>
      {info?.url && state === 'active' && safeExternalHref(info.url)?.startsWith('https://') && (
        <p className="mt-1 text-xs text-gray-500">
          Secure panel:{' '}
          <a className="underline" href={safeExternalHref(info.url)}>
            {info.url}
          </a>
          {info.issuer ? ` · issued by ${info.issuer}` : ''}
          {info.not_after
            ? ` · expires ${new Date(info.not_after).toLocaleString()} (auto-renews)`
            : ''}
        </p>
      )}
      {info?.last_error && state !== 'active' && (
        <p className="mt-1 break-words font-mono text-xs text-red-600 dark:text-red-400">
          {info.last_error}
        </p>
      )}
      <p className="mt-1 text-xs text-gray-500">
        Let's Encrypt certificate via the proxy (https on :443), auto-renewed. Plain HTTP on :8000 stays available as a
        fallback, so you can never be locked out.
      </p>
      <div className="mt-2 flex flex-wrap items-center gap-3">
        <label className="flex items-center gap-2 text-sm text-gray-700 dark:text-gray-200">
          <input
            type="checkbox"
            className="h-4 w-4 accent-[var(--color-accent)]"
            checked={!!info?.enabled}
            disabled={!canEdit || busy}
            onChange={(e) => onToggle(e.target.checked)}
          />
          Enabled
        </label>
        <Btn
          
          onClick={onRenew}
          disabled={!canEdit || busy || !info?.enabled || state === 'issuing'}
        >
          Renew now
        </Btn>
      </div>
    </div>
  )
}

export function PanelHTTPSPanel({ canEdit }: { canEdit: boolean }) {
  const [info, setInfo] = useState<PanelHTTPSInfo | null>(null)
  const [busy, setBusy] = useState(false)

  const load = async () => {
    try {
      setInfo(await api.panelHTTPSStatus())
    } catch {
      /* status is best-effort */
    }
  }
  useEffect(() => {
    void load()
    const t = setInterval(load, 15000)
    return () => clearInterval(t)
  }, [])

  const renew = async () => {
    setBusy(true)
    try {
      setInfo(await api.panelHTTPSRenew())
      setTimeout(load, 3000)
    } catch {
      void load()
    } finally {
      setBusy(false)
    }
  }
  const toggle = async (enabled: boolean) => {
    setBusy(true)
    try {
      setInfo(await api.panelHTTPSToggle(enabled))
    } catch {
      void load()
    } finally {
      setBusy(false)
    }
  }
  return <PanelHTTPSView info={info} canEdit={canEdit} busy={busy} onRenew={renew} onToggle={toggle} />
}
