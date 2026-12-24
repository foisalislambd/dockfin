import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Check, Copy, RefreshCw } from 'lucide-react'
import { useState } from 'react'
import { api, ApiError, type UpdaterInfo } from '../lib/api'
import { Btn } from './ui/Button'
import { useConfirm } from './ConfirmDialog'

export const UPDATER_REPAIR_COMMAND = 'cd /data/dockfin && docker compose up -d dockfin-updater'

const STATE_LABEL: Record<UpdaterInfo['state'], string> = {
  healthy: 'Healthy',
  unreachable: 'Unreachable',
  not_configured: 'Not configured (legacy)',
}

const STATE_DOT: Record<UpdaterInfo['state'], string> = {
  healthy: 'bg-emerald-500',
  unreachable: 'bg-red-500',
  not_configured: 'bg-amber-500',
}

export function UpdaterStatusView({
  info,
  loading,
  checking,
  updating,
  updateNote,
  canEdit,
  onCheck,
  onUpdate,
}: {
  info?: UpdaterInfo
  loading?: boolean
  checking?: boolean
  updating?: boolean
  updateNote?: string
  canEdit: boolean
  onCheck: () => void
  onUpdate: () => void
}) {
  const [copied, setCopied] = useState(false)
  const healthy = info?.state === 'healthy'
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(UPDATER_REPAIR_COMMAND)
      setCopied(true)
      setTimeout(() => setCopied(false), 2000)
    } catch {
      /* clipboard unavailable; the command is visible to copy manually */
    }
  }
  return (
    <div className="panel-card space-y-3 p-4">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="min-w-0">
          <div className="flex items-center gap-2 text-sm font-medium text-gray-900 dark:text-white">
            <span
              className={`h-2 w-2 shrink-0 rounded-full ${info ? STATE_DOT[info.state] : 'bg-gray-400'}`}
              aria-hidden
            />
            Updater helper: {loading && !info ? 'Checking…' : info ? STATE_LABEL[info.state] : 'Unknown'}
            {info?.helper_status ? (
              <span className="text-xs font-normal text-gray-500 dark:text-gray-400">
                ({info.helper_status})
              </span>
            ) : null}
          </div>
          {info?.message ? (
            <p className="mt-1 text-xs text-gray-500 dark:text-gray-400">{info.message}</p>
          ) : null}
        </div>
        <div className="flex shrink-0 flex-wrap gap-2">
          <Btn type="button" onClick={onCheck} disabled={checking || loading}>
            <span className="inline-flex items-center gap-1.5">
              <RefreshCw className={`h-3.5 w-3.5 ${checking ? 'animate-spin' : ''}`} />
              {checking ? 'Checking…' : 'Check now'}
            </span>
          </Btn>
          <Btn
            type="button"
            primary
            onClick={onUpdate}
            disabled={!canEdit || !healthy || updating}
            title={
              !canEdit
                ? 'Instance admin required'
                : healthy
                  ? 'Pull the latest Dockfin image and recreate now'
                  : 'Updater helper must be healthy first'
            }
          >
            {updating ? 'Starting…' : 'Update now'}
          </Btn>
        </div>
      </div>

      {info && !healthy ? (
        <div className="rounded-lg border border-amber-500/40 bg-amber-500/10 px-3 py-2.5 text-xs text-amber-800 dark:text-amber-300">
          <p>
            The panel cannot restart the helper itself — by design it has no Docker socket. On the
            server, run:
          </p>
          <div className="mt-2 flex items-center gap-2">
            <code className="min-w-0 flex-1 overflow-x-auto rounded-md bg-black/5 px-2 py-1.5 font-mono whitespace-nowrap dark:bg-white/10">
              {UPDATER_REPAIR_COMMAND}
            </code>
            <button
              type="button"
              onClick={copy}
              className="inline-flex shrink-0 items-center gap-1 rounded-md border border-amber-500/40 px-2 py-1.5 font-medium hover:bg-amber-500/10"
            >
              {copied ? <Check className="h-3.5 w-3.5" /> : <Copy className="h-3.5 w-3.5" />}
              {copied ? 'Copied' : 'Copy'}
            </button>
          </div>
          <p className="mt-2">
            If that says there is no such service, re-run the installer to add the helper. Then
            press “Check now”.
          </p>
        </div>
      ) : null}

      {updateNote ? (
        <p className="text-xs text-gray-600 dark:text-gray-300" role="status">
          {updateNote}
        </p>
      ) : null}
    </div>
  )
}

export function UpdaterStatusPanel({ canEdit }: { canEdit: boolean }) {
  const qc = useQueryClient()
  const confirm = useConfirm()
  const [updateNote, setUpdateNote] = useState('')
  const status = useQuery({
    queryKey: ['updater-status'],
    queryFn: api.updaterStatus,
    refetchInterval: (q) => (q.state.data?.updater.state === 'healthy' ? false : 15_000),
  })
  const update = useMutation({
    mutationFn: api.triggerUpdate,
    onSuccess: (res) => {
      setUpdateNote(
        `Update started for ${res.image}. The panel will restart when the new image is pulled; progress shows under Last run.`,
      )
      void qc.invalidateQueries({ queryKey: ['instance-settings'] })
      void qc.invalidateQueries({ queryKey: ['updater-status'] })
    },
    onError: (e) => {
      if (e instanceof ApiError && e.status === 409) {
        setUpdateNote('An update is already in progress — wait for it to finish, then check again.')
      } else {
        setUpdateNote(e instanceof Error ? e.message : 'Update could not be started.')
      }
      void qc.invalidateQueries({ queryKey: ['updater-status'] })
    },
  })
  return (
    <UpdaterStatusView
      info={status.data?.updater}
      loading={status.isLoading}
      checking={status.isFetching && !status.isLoading}
      updating={update.isPending}
      updateNote={updateNote}
      canEdit={canEdit}
      onCheck={() => void status.refetch()}
      onUpdate={() => {
        void (async () => {
          if (
            await confirm({
              title: 'Update Dockfin now',
              message:
                'Pull the latest Dockfin image and recreate the panel? The dashboard will restart and be briefly unavailable.',
              confirmLabel: 'Update now',
              danger: true,
            })
          ) {
            update.mutate()
          }
        })()
      }}
    />
  )
}
