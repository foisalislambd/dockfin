import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useEffect, useState } from 'react'
import { Link } from '@tanstack/react-router'
import { api } from '../lib/api'
import { Btn } from './ui/Button'
import { useConfirm } from './ConfirmDialog'
import { MaskedSecret } from './SecretValue'
import { PanelSkeleton, Skeleton } from './ui/Skeleton'

type Props = {
  serviceId: string
}

export function ServiceWebhooksPanel({ serviceId }: Props) {
  const qc = useQueryClient()
  const confirm = useConfirm()
  const info = useQuery({
    queryKey: ['service-webhook', serviceId],
    queryFn: () => api.serviceWebhook(serviceId),
  })
  const [secret, setSecret] = useState<string | null>(null)
  const [copied, setCopied] = useState('')
  const [copyError, setCopyError] = useState('')
  useEffect(() => {
    setSecret(null)
    setCopied('')
    setCopyError('')
  }, [serviceId])

  const gen = useMutation({
    mutationFn: () => api.setServiceWebhookSecret(serviceId),
    onSuccess: (data) => {
      setSecret(data.secret)
      void qc.invalidateQueries({ queryKey: ['service-webhook', serviceId] })
    },
  })

  const copy = async (label: string, value: string) => {
    try {
      await navigator.clipboard.writeText(value)
      setCopyError('')
      setCopied(label)
      setTimeout(() => setCopied(''), 1500)
    } catch {
      setCopyError('Copy failed — select the text and copy it manually.')
    }
  }

  const deployUrl = info.data?.deploy_url || ''
  const webhookUrl = info.data?.deploy_webhook_url || ''
  const tokenHint = '<DEPLOY_TOKEN>'

  const curlApi = deployUrl
    ? `curl --request GET '${deployUrl}' \\\n  --header 'Authorization: Bearer <API_TOKEN_WITH_DEPLOY>'`
    : ''
  const curlSecret = webhookUrl
    ? `curl --request POST '${webhookUrl}' \\\n  --header 'Authorization: Bearer ${tokenHint}'`
    : ''

  if (info.isError) {
    return (
      <div className="panel-card space-y-3 p-5">
        <p className="text-sm text-error-500" role="alert">Could not load webhook settings. {info.error.message}</p>
        <Btn type="button" onClick={() => void info.refetch()}>Retry</Btn>
      </div>
    )
  }
  if (info.isLoading) {
    return (
      <div className="space-y-4" role="status" aria-label="Loading">
        <Skeleton className="h-6 w-28" />
        <div className="panel-card p-5">
          <PanelSkeleton rows={3} showHeader={false} />
        </div>
        <div className="panel-card p-5">
          <PanelSkeleton rows={2} showHeader={false} />
        </div>
      </div>
    )
  }

  return (
    <div className="space-y-4">
      <h2 className="text-lg font-semibold tracking-tight text-gray-900 dark:text-white">Webhooks</h2>

      <section className="panel-card space-y-4 p-4 sm:p-5">
        <div className="flex flex-wrap items-start justify-between gap-3">
          <h3 className="text-sm font-semibold text-gray-900 dark:text-white">Deploy webhook</h3>
          <Link
            to="/security"
            search={{ tab: 'api-tokens' }}
            className="text-xs font-medium text-brand-600 hover:underline dark:text-brand-400"
          >
            API tokens
          </Link>
        </div>
        <CopyRow
          label="Deploy URL"
          value={deployUrl}
          copied={copied === 'url'}
          onCopy={() => void copy('url', deployUrl)}
        />
        <ExampleBlock label="Example (API token)" text={curlApi} />
        <p className="text-xs text-gray-500 dark:text-gray-400">
          Use an API token with the <code className="font-mono">deploy</code> ability. GET and POST both work.
          Add <code className="font-mono">&amp;force=true</code> to recreate containers.
        </p>
      </section>

      <section className="panel-card space-y-4 p-4 sm:p-5">
        <div className="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
          <h3 className="text-sm font-semibold text-gray-900 dark:text-white">Resource deploy token</h3>
          <Btn
            primary
            type="button"
            disabled={gen.isPending}
            onClick={() => {
              if (!info.data?.has_secret) {
                gen.mutate()
                return
              }
              void (async () => {
                if (
                  await confirm({
                    title: 'Rotate deploy token',
                    message: 'The current token stops working immediately. Anything using it must be updated with the new token.',
                    confirmLabel: 'Rotate',
                    danger: true,
                  })
                ) {
                  gen.mutate()
                }
              })()
            }}
          >
            {gen.isPending ? 'Generating…' : info.data?.has_secret ? 'Rotate token' : 'Generate token'}
          </Btn>
        </div>
        <CopyRow
          label="Webhook URL"
          value={webhookUrl}
          copied={copied === 'hook'}
          onCopy={() => void copy('hook', webhookUrl)}
        />
        {info.data?.has_secret && !secret ? (
          <p className="text-xs text-gray-500 dark:text-gray-400">A token is already set. Its value stays hidden.</p>
        ) : null}
        {secret ? (
          <div className="rounded-lg border border-amber-500/30 bg-amber-500/10 p-3">
            <p className="text-xs font-medium text-amber-800 dark:text-amber-200">
              Copy this token now. It will not be shown again.
            </p>
            <MaskedSecret value={secret} label="deploy token" className="mt-2 w-full" />
            <div className="mt-3 flex flex-wrap gap-2">
              <Btn type="button" onClick={() => void copy('secret', secret)}>
                {copied === 'secret' ? 'Copied' : 'Copy token'}
              </Btn>
              <Btn type="button" onClick={() => setSecret(null)}>
                Hide token
              </Btn>
            </div>
          </div>
        ) : null}
        {(secret || info.data?.has_secret) && <ExampleBlock label="Example (resource token)" text={curlSecret} />}
        {gen.error ? <p className="text-sm text-error-500">{gen.error.message}</p> : null}
        {copyError ? <p className="text-sm text-error-500" role="alert">{copyError}</p> : null}
      </section>
    </div>
  )
}

function CopyRow({
  label,
  value,
  copied,
  onCopy,
}: {
  label: string
  value: string
  copied: boolean
  onCopy: () => void
}) {
  return (
    <div className="min-w-0">
      <div className="mb-1.5 text-xs font-medium text-gray-500 dark:text-gray-400">{label}</div>
      <div className="flex min-w-0 flex-col gap-2 sm:flex-row sm:items-center">
        <code
          title={value}
          className="block min-w-0 flex-1 truncate rounded-lg border border-gray-200 bg-gray-50 px-3 py-2 font-mono text-xs text-gray-800 dark:border-gray-800 dark:bg-white/5 dark:text-gray-200"
        >
          {value || '—'}
        </code>
        <div className="shrink-0">
          <Btn type="button" disabled={!value} onClick={onCopy}>
            {copied ? 'Copied' : 'Copy'}
          </Btn>
        </div>
      </div>
    </div>
  )
}

function ExampleBlock({ label, text }: { label: string; text: string }) {
  return (
    <div className="min-w-0">
      <div className="mb-1.5 text-xs font-medium text-gray-500 dark:text-gray-400">{label}</div>
      <pre className="max-w-full overflow-x-auto whitespace-pre-wrap break-all rounded-lg border border-gray-200 bg-gray-50 p-3 font-mono text-[11px] leading-5 text-gray-700 dark:border-gray-800 dark:bg-white/5 dark:text-gray-300">
        {text || '—'}
      </pre>
    </div>
  )
}
