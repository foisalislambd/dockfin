import { useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { api, type BackupExecution } from '../lib/api'
import { useConfirm } from './ConfirmDialog'
import { useToast } from './Toast'
import { Btn } from './ui/Button'

const MAX_IMPORT_BYTES = 2 * 1024 * 1024 * 1024 // 2 GiB, matches the API cap

function UploadProgress({ percent }: { percent: number | null }) {
  if (percent === null) return null
  return (
    <div className="h-2 w-full overflow-hidden rounded bg-gray-200 dark:bg-white/10" role="progressbar" aria-valuenow={percent} aria-valuemin={0} aria-valuemax={100}>
      <div className="h-full bg-brand-500 transition-all" style={{ width: `${percent}%` }} />
    </div>
  )
}

// Volume-archive import for an application or service. Accepts a
// Dockfin backup archive (host dirs + named volumes) or a plain
// tar.gz of one volume's contents (then a target volume is needed
// unless the stack has exactly one named volume).
export function VolumeImportPanel({
  kind,
  resourceId,
  invalidateKey,
}: {
  kind: 'application' | 'service'
  resourceId: string
  invalidateKey: unknown[]
}) {
  const qc = useQueryClient()
  const confirm = useConfirm()
  const toast = useToast()
  const [file, setFile] = useState<File | null>(null)
  const [restore, setRestore] = useState(true)
  const [volume, setVolume] = useState('')
  const [progress, setProgress] = useState<number | null>(null)

  const importBackup = useMutation({
    mutationFn: async () => {
      if (!file) throw new Error('Choose a .tar.gz archive to import')
      if (file.size > MAX_IMPORT_BYTES) throw new Error('Archive is larger than the 2 GiB import limit')
      setProgress(0)
      const opts = { restore, volume: volume.trim() || undefined }
      try {
        return kind === 'service'
          ? await api.importServiceBackup(resourceId, file, opts, setProgress)
          : await api.importApplicationBackup(resourceId, file, opts, setProgress)
      } finally {
        setProgress(null)
      }
    },
    onSuccess: (res) => {
      setFile(null)
      toast.success(
        res.status === 'imported_and_restored'
          ? `Imported and restored ${res.filename}`
          : `Imported ${res.filename}`,
      )
      void qc.invalidateQueries({ queryKey: invalidateKey })
    },
    onError: (e: Error) => toast.error(e.message || 'Import failed'),
  })

  return (
    <div className="panel-card space-y-3 p-5">
      <h3 className="text-sm font-semibold text-gray-900 dark:text-white">Import volume backup</h3>
      <p className="text-sm text-gray-500 dark:text-gray-400">
        Upload a <span className="font-mono text-xs">.tar.gz</span> archive (max 2 GiB, streamed): either a
        Dockfin backup (host files + named volumes) or a plain archive of one volume&apos;s contents, e.g. an
        uploads volume exported from another host. Restoring stops the stack first, overwrites the volume
        contents, then restarts it.
      </p>
      <div className="flex flex-wrap items-end gap-3">
        <label className="block min-w-[220px] flex-1 text-sm">
          <span className="mb-1 block text-gray-500 dark:text-gray-400">Archive</span>
          <input
            type="file"
            accept=".tar.gz,.tgz,application/gzip"
            onChange={(e) => setFile(e.target.files?.[0] || null)}
            className="panel-field w-full rounded-lg px-3 py-2 text-sm"
          />
        </label>
        <label className="block min-w-[200px] text-sm">
          <span className="mb-1 block text-gray-500 dark:text-gray-400">
            Target volume (plain archives only)
          </span>
          <input
            type="text"
            value={volume}
            onChange={(e) => setVolume(e.target.value)}
            placeholder="dockfin-svc-…_uploads"
            className="panel-field w-full rounded-lg px-3 py-2 font-mono text-xs"
          />
        </label>
        <label className="flex items-center gap-2 pb-2 text-sm">
          <input type="checkbox" checked={restore} onChange={(e) => setRestore(e.target.checked)} />
          <span className="text-gray-700 dark:text-gray-300">Restore immediately</span>
        </label>
        <Btn
          primary
          disabled={!file || importBackup.isPending}
          onClick={() => {
            if (!restore) {
              importBackup.mutate()
              return
            }
            void (async () => {
              if (
                await confirm({
                  title: 'Import and restore backup',
                  message:
                    'This stops the stack and overwrites its volume contents with the uploaded archive. Continue?',
                  confirmLabel: 'Import and restore',
                  danger: true,
                })
              ) {
                importBackup.mutate()
              }
            })()
          }}
        >
          {importBackup.isPending ? 'Importing…' : 'Import'}
        </Btn>
      </div>
      <UploadProgress percent={progress} />
      {importBackup.error && <p className="text-sm text-error-500">{importBackup.error.message}</p>}
    </div>
  )
}

// "Restore from S3" action for one backup execution: shown when the
// execution has an uploaded S3 replica. Downloads the object back to
// the server, decrypts, and restores — the disaster-recovery path
// when the local copy is gone.
export function RestoreFromS3Button({
  execution,
  onRestore,
  pending,
}: {
  execution: BackupExecution
  onRestore: (s3StorageId: string) => void
  pending?: boolean
}) {
  const confirm = useConfirm()
  const replicas = (execution.s3_replicas || []).filter((r) => r.uploaded && r.s3_storage_id)
  if (!replicas.length) return null
  return (
    <>
      {replicas.map((r) => (
        <button
          key={r.id}
          type="button"
          className="text-xs text-brand-600 hover:underline disabled:opacity-50"
          disabled={pending}
          onClick={() => {
            void (async () => {
              if (
                await confirm({
                  title: 'Restore from S3',
                  message: `Download ${execution.filename} from ${r.storage_name || 'S3'} and restore it? This overwrites current data.`,
                  confirmLabel: 'Restore from S3',
                  danger: true,
                })
              ) {
                onRestore(r.s3_storage_id as string)
              }
            })()
          }}
        >
          Restore from S3{replicas.length > 1 ? ` (${r.storage_name})` : ''}
        </button>
      ))}
    </>
  )
}

export { UploadProgress, MAX_IMPORT_BYTES }
