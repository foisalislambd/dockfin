import { useRef, useState } from 'react'
import { Download, Eye, EyeOff, Upload } from 'lucide-react'
import type { EnvExportResult, EnvImportBody, EnvImportResult } from '../lib/api'
import { downloadText } from '../lib/download'
import { countPublicBuildKeys, maskEnvContent, summarizeImport } from '../lib/env-import'
import { useToast } from './Toast'
import { Btn } from './ui/Button'
import { Modal } from './ui/Modal'

const MAX_BYTES = 256 * 1024

/**
 * Bulk .env import/export buttons + modals, shared by the per-resource env
 * panel and the shared-variables page. Import previews the diff (counts +
 * key names) before applying; export shows values masked until revealed.
 */
export function EnvImportExport({
  onImport,
  onExport,
  showFlags = true,
  onImported,
}: {
  onImport: (body: EnvImportBody) => Promise<EnvImportResult>
  onExport: () => Promise<EnvExportResult>
  /** Runtime/buildtime toggles only apply to per-resource vars. */
  showFlags?: boolean
  onImported?: () => void
}) {
  const toast = useToast()
  const [importOpen, setImportOpen] = useState(false)
  const [exportData, setExportData] = useState<EnvExportResult | null>(null)
  const [exporting, setExporting] = useState(false)
  const [revealed, setRevealed] = useState(false)

  const doExport = async () => {
    setExporting(true)
    try {
      setExportData(await onExport())
      setRevealed(false)
    } catch (e) {
      toast.error(e instanceof Error ? e.message : 'Export failed')
    } finally {
      setExporting(false)
    }
  }

  return (
    <>
      <Btn type="button" onClick={() => setImportOpen(true)}>
        <Upload className="h-3.5 w-3.5" /> Import .env
      </Btn>
      <Btn type="button" disabled={exporting} onClick={() => void doExport()}>
        <Download className="h-3.5 w-3.5" /> {exporting ? 'Exporting…' : 'Export'}
      </Btn>

      {importOpen ? (
        <ImportModal
          showFlags={showFlags}
          onImport={onImport}
          onClose={() => setImportOpen(false)}
          onImported={() => {
            setImportOpen(false)
            onImported?.()
          }}
        />
      ) : null}

      {exportData ? (
        <Modal
          title="Export environment variables"
          onClose={() => {
            setExportData(null)
            setRevealed(false)
          }}
          wide
        >
          <div className="space-y-3">
            <p className="text-sm text-gray-500 dark:text-gray-400">
              {exportData.count} variable{exportData.count === 1 ? '' : 's'}
              {exportData.locked_skipped > 0
                ? ` · ${exportData.locked_skipped} locked excluded (write-only)`
                : ''}
              . Values are masked until you reveal them.
            </p>
            <textarea
              readOnly
              aria-label="Exported .env content"
              value={revealed ? exportData.content : maskEnvContent(exportData.content)}
              rows={12}
              className="panel-field w-full rounded-lg px-3 py-2 font-mono text-xs"
            />
            <div className="flex flex-wrap gap-2">
              <Btn type="button" onClick={() => setRevealed((v) => !v)}>
                {revealed ? <EyeOff className="h-3.5 w-3.5" /> : <Eye className="h-3.5 w-3.5" />}
                {revealed ? 'Hide values' : 'Reveal values'}
              </Btn>
              <Btn
                type="button"
                onClick={() => {
                  void (async () => {
                    try {
                      if (!navigator.clipboard) throw new Error('clipboard unavailable')
                      await navigator.clipboard.writeText(exportData.content)
                      toast.success('Copied .env content.')
                    } catch {
                      toast.error('Could not copy — use Download instead.')
                    }
                  })()
                }}
              >
                Copy all
              </Btn>
              <Btn
                primary
                type="button"
                onClick={() => downloadText('.env', exportData.content)}
              >
                Download .env
              </Btn>
            </div>
          </div>
        </Modal>
      ) : null}
    </>
  )
}

function ImportModal({
  showFlags,
  onImport,
  onClose,
  onImported,
}: {
  showFlags: boolean
  onImport: (body: EnvImportBody) => Promise<EnvImportResult>
  onClose: () => void
  onImported: () => void
}) {
  const toast = useToast()
  const fileRef = useRef<HTMLInputElement>(null)
  const [content, setContent] = useState('')
  const [mode, setMode] = useState<'overwrite' | 'skip'>('overwrite')
  const [runtime, setRuntime] = useState(true)
  const [buildtime, setBuildtime] = useState(false)
  const [preview, setPreview] = useState<EnvImportResult | null>(null)
  const [busy, setBusy] = useState<'preview' | 'apply' | ''>('')
  const [error, setError] = useState('')

  const publicKeys = countPublicBuildKeys(content)
  const tooLarge = new Blob([content]).size > MAX_BYTES

  const body = (dryRun: boolean): EnvImportBody => ({
    content,
    mode,
    dry_run: dryRun,
    ...(showFlags ? { is_runtime: runtime, is_buildtime: buildtime } : {}),
  })

  const run = async (dryRun: boolean) => {
    setBusy(dryRun ? 'preview' : 'apply')
    setError('')
    try {
      const result = await onImport(body(dryRun))
      if (dryRun) {
        setPreview(result)
      } else {
        toast.success(`Imported: ${summarizeImport(result)}`)
        onImported()
      }
    } catch (e) {
      setError(e instanceof Error ? e.message : 'Import failed')
      if (dryRun) setPreview(null)
    } finally {
      setBusy('')
    }
  }

  const onFile = async (file: File | undefined) => {
    if (!file) return
    if (file.size > MAX_BYTES) {
      setError('File is too large (max 256 KiB).')
      return
    }
    setContent(await file.text())
    setPreview(null)
    setError('')
  }

  return (
    <Modal title="Import .env" onClose={onClose} wide>
      <div className="space-y-3">
        <p className="text-sm text-gray-500 dark:text-gray-400">
          Paste dotenv content or upload a file. Locked variables are never overwritten.
        </p>
        <textarea
          aria-label="Dotenv content"
          value={content}
          onChange={(e) => {
            setContent(e.target.value)
            setPreview(null)
          }}
          rows={10}
          placeholder={'DATABASE_URL=postgres://…\nNEXT_PUBLIC_API_URL=https://…'}
          className="panel-field w-full rounded-lg px-3 py-2 font-mono text-xs"
        />
        <div className="flex flex-wrap items-center gap-2">
          <input
            ref={fileRef}
            type="file"
            accept=".env,text/plain"
            className="hidden"
            aria-label="Upload .env file"
            onChange={(e) => {
              const f = e.target.files?.[0]
              e.target.value = ''
              void onFile(f)
            }}
          />
          <Btn type="button" onClick={() => fileRef.current?.click()}>
            Upload file
          </Btn>
          {tooLarge ? (
            <span className="text-xs text-error-500" role="alert">
              Content is over the 256 KiB limit.
            </span>
          ) : null}
        </div>

        <fieldset className="space-y-1">
          <legend className="text-sm font-medium text-gray-700 dark:text-gray-300">
            Existing variables
          </legend>
          {(
            [
              ['overwrite', 'Overwrite with imported values'],
              ['skip', 'Skip (keep current values)'],
            ] as const
          ).map(([value, label]) => (
            <label key={value} className="flex items-center gap-2 text-sm">
              <input
                type="radio"
                name="env-import-mode"
                checked={mode === value}
                onChange={() => {
                  setMode(value)
                  setPreview(null)
                }}
              />
              {label}
            </label>
          ))}
        </fieldset>

        {showFlags ? (
          <fieldset className="space-y-1">
            <legend className="text-sm font-medium text-gray-700 dark:text-gray-300">
              Availability
            </legend>
            <label className="flex items-center gap-2 text-sm">
              <input
                type="checkbox"
                checked={runtime}
                onChange={(e) => {
                  setRuntime(e.target.checked)
                  setPreview(null)
                }}
              />
              Runtime
            </label>
            <label className="flex items-center gap-2 text-sm">
              <input
                type="checkbox"
                checked={buildtime}
                onChange={(e) => {
                  setBuildtime(e.target.checked)
                  setPreview(null)
                }}
              />
              Build time (required for NEXT_PUBLIC_* / VITE_* frontend variables)
            </label>
            {publicKeys > 0 && !buildtime ? (
              <p className="text-xs text-amber-600 dark:text-amber-400" role="alert">
                {publicKeys} public frontend variable{publicKeys === 1 ? '' : 's'} detected —
                without build time they will not reach the browser bundle.
              </p>
            ) : null}
          </fieldset>
        ) : null}

        {preview ? (
          <div className="rounded-lg border border-gray-200 p-3 text-sm dark:border-gray-800">
            <p className="font-medium text-gray-900 dark:text-white">
              Preview: {summarizeImport(preview)}
            </p>
            <KeyList label="New" keys={preview.new_keys} />
            <KeyList label="Changed" keys={preview.changed_keys} />
            <KeyList label="Locked (kept)" keys={preview.locked_keys} />
          </div>
        ) : null}

        {error ? (
          <p className="text-sm text-error-500" role="alert">
            {error}
          </p>
        ) : null}

        <div className="flex flex-wrap gap-2">
          <Btn
            type="button"
            disabled={!content.trim() || tooLarge || busy !== ''}
            onClick={() => void run(true)}
          >
            {busy === 'preview' ? 'Checking…' : 'Preview'}
          </Btn>
          <Btn
            primary
            type="button"
            disabled={!content.trim() || tooLarge || busy !== ''}
            onClick={() => void run(false)}
          >
            {busy === 'apply' ? 'Importing…' : 'Import'}
          </Btn>
        </div>
      </div>
    </Modal>
  )
}

function KeyList({ label, keys }: { label: string; keys: string[] }) {
  if (keys.length === 0) return null
  const shown = keys.slice(0, 20)
  return (
    <p className="mt-1 text-xs text-gray-500 dark:text-gray-400">
      {label}: <span className="font-mono">{shown.join(', ')}</span>
      {keys.length > shown.length ? ` …and ${keys.length - shown.length} more` : ''}
    </p>
  )
}
