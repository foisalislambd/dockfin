import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Link, useNavigate, useParams, useSearch } from '@tanstack/react-router'
import {
  Activity,
  AlertTriangle,
  Archive,
  Box,
  Cloud,
  FileKey,
  Folder,
  HeartPulse,
  KeyRound,
  Layers,
  ChevronLeft,
  LayoutDashboard,
  Network,
  Route,
  ScrollText,
  Settings2,
  Shield,
  ShieldAlert,
  SlidersHorizontal,
  Tags,
  Terminal,
  Trash2,
  Variable,
  Workflow,
} from 'lucide-react'
import { useEffect, useRef, useState } from 'react'
import { DangerConfirmModal, DangerZoneCard } from '../components/DangerConfirmModal'
import { useToast } from '../components/Toast'
import { useAuth } from '../lib/auth'
import { useConfirm } from '../components/ConfirmDialog'
import { EnvVarsPanel } from '../components/EnvVarsPanel'
import { PersistentStoragesPanel } from '../components/PersistentStoragesPanel'
import { DatabaseInitScripts } from '../components/DatabaseInitScripts'
import { FileBrowser } from '../components/FileBrowser'
import { SqliteDatabaseCard } from '../components/SqliteDatabase'
import { TrafficSettings, TrafficSummary } from '../components/TrafficAnalytics'
import { GithubRunners } from '../components/GithubRunners'
import { S3DestinationPicker, S3ReplicaStatus, s3DestinationLabel } from '../components/S3Destinations'
import { MAX_IMPORT_BYTES, RestoreFromS3Button, UploadProgress } from '../components/BackupImport'
import { ResourceTagsPanel } from '../components/ResourceTagsPanel'
import { LiveLogViewer } from '../components/LiveLogViewer'
import { HealthcheckNote } from '../components/HealthcheckNote'
import { BackLink } from '../components/BackLink'
import { ServiceLogo, logoForDatabaseEngine } from '../components/ServiceLogo'
import { ServerTerminal } from '../components/Terminal'
import { DetailPageSkeleton, PanelSkeleton, TableSkeleton } from '../components/ui/Skeleton'
import { ConfigSideNav, type SideNavGroup, type SideNavItem } from '../components/ConfigSideNav'
import { Meta, ResourceTabs, TabPanel } from '../components/ui/tabs'
import { api, waitForJob } from '../lib/api'
import { useLogStream } from '../lib/useLogStream'
import { Btn } from '../components/ui/Button'
import { Input } from '../components/ui/Input'
import { SecretInput, SecretValue } from '../components/SecretValue'
import { downloadText } from '../lib/download'

const DB_TABS = [
  { id: 'configuration', label: 'Configuration', icon: Settings2 },
  { id: 'environment', label: 'Environment Variables', icon: Variable },
  { id: 'backups', label: 'Backups', icon: Archive },
  { id: 'logs', label: 'Logs', icon: ScrollText },
  { id: 'terminal', label: 'Terminal', icon: Terminal },
  { id: 'files', label: 'Files', icon: Folder },
  { id: 'metrics', label: 'Metrics', icon: Activity },
  { id: 'tags', label: 'Tags', icon: Tags },
  { id: 'danger', label: 'Danger Zone', icon: AlertTriangle },
] as const

type DbTabId = (typeof DB_TABS)[number]['id']

function isDbTabId(v: string | undefined): v is DbTabId {
  return !!v && DB_TABS.some((t) => t.id === v)
}

const SERVER_NAV = [
  { id: 'general', label: 'General', icon: Settings2 },
  { id: 'advanced', label: 'Advanced', icon: SlidersHorizontal },
  { id: 'private-key', label: 'Private Key', icon: KeyRound },
  { id: 'ca', label: 'CA Certificate', icon: FileKey },
  { id: 'tunnel', label: 'Cloudflare Tunnel', icon: Cloud },
  { id: 'destinations', label: 'Destinations', icon: Network },
  { id: 'swarm', label: 'Swarm', icon: Layers },
  { id: 'proxy', label: 'Proxy', icon: Route },
  { id: 'proxy-dynamic', label: 'Dynamic Configurations', icon: ScrollText },
  { id: 'proxy-logs', label: 'Proxy Logs', icon: ScrollText },
  { id: 'sentinel', label: 'Sentinel', icon: Shield },
  { id: 'sentinel-logs', label: 'Sentinel Logs', icon: ScrollText },
  { id: 'resources', label: 'Resources', icon: LayoutDashboard },
  { id: 'terminal', label: 'Terminal', icon: Terminal },
  { id: 'images', label: 'Images', icon: Box },
  { id: 'cleanup', label: 'Docker Cleanup', icon: Trash2 },
  { id: 'registries', label: 'Registries', icon: Box },
  { id: 'drains', label: 'Log Drains', icon: ScrollText },
  { id: 'metrics', label: 'Metrics', icon: Activity },
  { id: 'github-runners', label: 'GitHub Runners', icon: Workflow },
  { id: 'patches', label: 'Patching', icon: ShieldAlert },
  { id: 'health', label: 'Health', icon: HeartPulse },
  { id: 'terminal-access', label: 'Terminal Access', icon: Terminal },
  { id: 'danger', label: 'Danger Zone', icon: AlertTriangle },
] as const

type ServerSection = (typeof SERVER_NAV)[number]['id']

const SERVER_NAV_GROUPS: readonly SideNavGroup<ServerSection>[] = [
  { label: 'Settings', ids: ['general', 'advanced', 'private-key', 'ca'] },
  { label: 'Networking', ids: ['tunnel', 'destinations', 'swarm'] },
  { label: 'Platform', ids: ['proxy', 'proxy-dynamic', 'proxy-logs', 'sentinel', 'sentinel-logs', 'resources'] },
  { label: 'Operations', ids: ['terminal', 'images', 'cleanup', 'registries', 'drains', 'metrics', 'github-runners'] },
  { label: 'Security', ids: ['patches', 'health', 'terminal-access'] },
  { label: 'Danger Zone', ids: ['danger'] },
]

function serverSection(raw?: string): ServerSection {
  if (raw === 'overview' || raw === 'settings') return raw === 'overview' ? 'general' : 'advanced'
  if (raw === 'edge') return 'tunnel'
  if (raw && SERVER_NAV.some((item) => item.id === raw)) return raw as ServerSection
  return 'general'
}


function DatabaseBackupsPanel({ dbId }: { dbId: string }) {
  const qc = useQueryClient()
  const confirm = useConfirm()
  const backups = useQuery({ queryKey: ['scheduled-backups'], queryFn: api.scheduledBackups })
  const executions = useQuery({
    queryKey: ['db-backups', dbId],
    queryFn: () => api.databaseBackups(dbId),
    refetchInterval: (q) => {
      const list = q.state.data?.backup_executions || []
      return list.some((b) => b.status === 'running') ? 2000 : false
    },
  })
  const storages = useQuery({ queryKey: ['s3-storages'], queryFn: api.s3Storages })
  const [s3Ids, setS3Ids] = useState<string[]>([])
  const [frequency, setFrequency] = useState('0 0 * * *')
  const [retention, setRetention] = useState('7')
  const mine = (backups.data?.scheduled_backups || []).filter(
    (b) => b.resource_type === 'database' && b.resource_id === dbId,
  )
  const create = useMutation({
    mutationFn: () =>
      api.createScheduledBackup({
        resource_type: 'database',
        resource_id: dbId,
        s3_storage_ids: s3Ids,
        frequency,
        retention: (() => {
          const n = Number(retention)
          if (!Number.isInteger(n) || n < 0 || n > 3650) throw new Error('Retention must be a whole number of days (0 = keep forever).')
          return n
        })(),
      }),
    onSuccess: () => void qc.invalidateQueries({ queryKey: ['scheduled-backups'] }),
  })
  const removeSchedule = useMutation({
    mutationFn: (id: string) => api.deleteScheduledBackup(id),
    onSuccess: () => void qc.invalidateQueries({ queryKey: ['scheduled-backups'] }),
  })
  const toggleSchedule = useMutation({
    mutationFn: ({ id, enabled }: { id: string; enabled: boolean }) =>
      api.updateScheduledBackup(id, { enabled }),
    onSuccess: () => void qc.invalidateQueries({ queryKey: ['scheduled-backups'] }),
  })
  const runNow = useMutation({
    mutationFn: () => api.runDatabaseBackup(dbId, s3Ids),
    onSuccess: () => void qc.invalidateQueries({ queryKey: ['db-backups', dbId] }),
  })
  const restore = useMutation({
    mutationFn: (executionId: string) =>
      api.restoreDatabaseBackup(dbId, { execution_id: executionId }),
    onSuccess: () => void qc.invalidateQueries({ queryKey: ['db-backups', dbId] }),
  })
  const [importFile, setImportFile] = useState<File | null>(null)
  const [importRestore, setImportRestore] = useState(false)
  const [importProgress, setImportProgress] = useState<number | null>(null)
  const importBackup = useMutation({
    mutationFn: async () => {
      if (!importFile) throw new Error('Choose a file to import')
      if (importFile.size > MAX_IMPORT_BYTES) {
        throw new Error('This dump is larger than the 2 GiB import limit.')
      }
      setImportProgress(0)
      try {
        return await api.importDatabaseBackup(
          dbId,
          importFile,
          { restore: importRestore },
          setImportProgress,
        )
      } finally {
        setImportProgress(null)
      }
    },
    onSuccess: () => {
      setImportFile(null)
      void qc.invalidateQueries({ queryKey: ['db-backups', dbId] })
    },
  })
  const restoreFromS3 = useMutation({
    mutationFn: (v: { executionId: string; s3StorageId: string }) =>
      api.restoreDatabaseBackupFromS3(dbId, {
        execution_id: v.executionId,
        s3_storage_id: v.s3StorageId,
        confirm: true,
      }),
    onSuccess: () => void qc.invalidateQueries({ queryKey: ['db-backups', dbId] }),
  })
  useEffect(() => {
    restore.reset()
    runNow.reset()
    importBackup.reset()
    setImportFile(null)
  }, [dbId]) // eslint-disable-line react-hooks/exhaustive-deps

  const formatBytes = (n: number) => {
    if (!n) return '—'
    if (n < 1024) return `${n} B`
    if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`
    return `${(n / (1024 * 1024)).toFixed(1)} MB`
  }

  if (executions.isLoading || backups.isLoading) {
    return (
      <div className="panel-card p-5">
        <PanelSkeleton rows={4} showHeader={false} />
      </div>
    )
  }

  return (
    <div className="space-y-6">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <p className="text-sm text-gray-500 dark:text-gray-400">
          Manual dumps write to `/data/dockfin/backups` on the server (PostgreSQL, MySQL/MariaDB, Redis).
        </p>
        <Btn primary onClick={() => runNow.mutate()} disabled={runNow.isPending}>
          {runNow.isPending ? 'Dumping…' : 'Run backup now'}
        </Btn>
      </div>
      {runNow.error && <p className="text-sm text-error-500">{runNow.error.message}</p>}
      {restore.error && <p className="text-sm text-error-500">{restore.error.message}</p>}
      {restore.isSuccess && (
        <p className="text-sm text-emerald-600 dark:text-emerald-400">Restore completed.</p>
      )}

      <div className="panel-card overflow-hidden">
        <div className="border-b border-gray-200 px-3 py-2 text-sm font-medium dark:border-gray-800">
          Backup history
        </div>
        <table className="w-full text-left text-sm">
          <thead className="bg-gray-50 text-gray-500 dark:bg-white/5 dark:text-gray-400">
            <tr>
              <th className="px-3 py-2">Started</th>
              <th className="px-3 py-2">Status</th>
              <th className="px-3 py-2">Size</th>
              <th className="px-3 py-2">File</th>
              <th className="px-3 py-2">S3</th>
              <th className="px-3 py-2">Actions</th>
            </tr>
          </thead>
          <tbody>
            {(executions.data?.backup_executions || []).map((b) => (
              <tr key={b.id} className="border-t border-gray-200 dark:border-gray-800">
                <td className="px-3 py-2 font-mono text-xs">
                  {new Date(b.started_at).toLocaleString()}
                </td>
                <td className="px-3 py-2">
                  {b.status}
                  {b.error_message ? (
                    <span className="ml-2 text-xs text-error-500">{b.error_message}</span>
                  ) : null}
                </td>
                <td className="px-3 py-2">{formatBytes(b.size_bytes)}</td>
                <td className="px-3 py-2 font-mono text-xs">{b.filename || '—'}</td>
                <td className="px-3 py-2 text-xs">
                  <S3ReplicaStatus execution={b} />
                </td>
                <td className="px-3 py-2">
                  {b.status === 'finished' && (
                    <button
                      type="button"
                      className="text-brand-600 dark:text-brand-400"
                      disabled={restore.isPending}
                      onClick={() => {
                        void (async () => {
                          if (
                            await confirm({
                              title: 'Restore backup',
                              message: 'Restore this dump into the running database?',
                              confirmLabel: 'Restore',
                              danger: true,
                            })
                          ) {
                            restore.mutate(b.id)
                          }
                        })()
                      }}
                    >
                      Restore
                    </button>
                  )}{' '}
                  {b.status === 'finished' && (
                    <RestoreFromS3Button
                      execution={b}
                      pending={restoreFromS3.isPending}
                      onRestore={(s3StorageId) =>
                        restoreFromS3.mutate({ executionId: b.id, s3StorageId })
                      }
                    />
                  )}
                </td>
              </tr>
            ))}
            {!executions.data?.backup_executions?.length && (
              <tr>
                <td colSpan={6} className="px-4 py-8 text-center text-gray-500 dark:text-gray-400">
                  No backup runs yet.
                </td>
              </tr>
            )}
          </tbody>
        </table>
      </div>

      <div className="panel-card space-y-3 p-4">
        <h3 className="text-sm font-semibold text-gray-900 dark:text-white">Import backup</h3>
        <p className="text-sm text-gray-500 dark:text-gray-400">
          Upload a `.sql` dump (MySQL / MariaDB) or a PostgreSQL custom-format `.dump` / `.backup` (pg_restore) or `.sql` (psql), Redis `.rdb`/`.aof`, MongoDB `.archive`, or ClickHouse/SQLite `.tar.gz`. Uploads stream (max 2 GiB) and the format is validated before restore. Files are stored under `/data/dockfin/backups`
          and can be restored immediately.
        </p>
        <div className="flex flex-wrap items-end gap-3">
          <label className="block min-w-[220px] flex-1 text-sm">
            <span className="mb-1 block text-gray-500 dark:text-gray-400">File</span>
            <input
              type="file"
              accept=".sql,.dump,.backup,.pgdump,.rdb,.aof,.archive,.tar.gz,.tgz"
              onChange={(e) => setImportFile(e.target.files?.[0] || null)}
              className="panel-field w-full rounded-lg px-3 py-2 text-sm"
            />
          </label>
          <label className="flex items-center gap-2 pb-2 text-sm">
            <input
              type="checkbox"
              checked={importRestore}
              onChange={(e) => setImportRestore(e.target.checked)}
            />
            <span className="text-gray-700 dark:text-gray-300">Restore immediately</span>
          </label>
          <Btn
            primary
            disabled={!importFile || importBackup.isPending}
            title={!importFile ? 'Choose a dump file first' : importBackup.isPending ? 'Importing…' : undefined}
            onClick={() => {
              if (!importRestore) {
                importBackup.mutate()
                return
              }
              void (async () => {
                if (
                  await confirm({
                    title: 'Import and restore backup',
                    message: 'This overwrites the running database with the uploaded dump. Continue?',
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
        <UploadProgress percent={importProgress} />
        {importBackup.error && <p className="text-sm text-error-500">{importBackup.error.message}</p>}
        {restoreFromS3.error && <p className="text-sm text-error-500">{restoreFromS3.error.message}</p>}
        {importBackup.isSuccess && (
          <p className="text-sm text-emerald-600 dark:text-emerald-400">
            Imported {importBackup.data?.filename}
            {importRestore ? ' and restored.' : '.'}
          </p>
        )}
      </div>

      <div className="panel-card overflow-hidden">
        <div className="border-b border-gray-200 px-3 py-2 text-sm font-medium dark:border-gray-800">
          Schedules
        </div>
        <table className="w-full text-left text-sm">
          <thead className="bg-gray-50 text-gray-500 dark:bg-white/5 dark:text-gray-400">
            <tr>
              <th className="px-3 py-2">Frequency</th>
              <th className="px-3 py-2">Retention</th>
              <th className="px-3 py-2">S3</th>
              <th className="px-3 py-2">Enabled</th>
              <th className="px-3 py-2">Actions</th>
            </tr>
          </thead>
          <tbody>
            {mine.map((b) => (
              <tr key={b.id} className="border-t border-gray-200 dark:border-gray-800">
                <td className="px-3 py-2 font-mono text-xs">{b.frequency}</td>
                <td className="px-3 py-2">{b.retention}</td>
                <td className="px-3 py-2 text-xs">{s3DestinationLabel(b, storages.data?.s3_storages || [])}</td>
                <td className="px-3 py-2">{b.enabled ? 'yes' : 'no'}</td>
                <td className="px-3 py-2 space-x-3">
                  <button
                    type="button"
                    className="text-brand-600 dark:text-brand-400"
                    onClick={() => toggleSchedule.mutate({ id: b.id, enabled: !b.enabled })}
                  >
                    {b.enabled ? 'Disable' : 'Enable'}
                  </button>
                  <button
                    type="button"
                    className="text-error-500"
                    disabled={removeSchedule.isPending}
                    onClick={() => {
                      void (async () => {
                        if (await confirm({ title: 'Delete backup schedule', message: 'Scheduled backups for this database will stop. Existing backups are kept.', confirmLabel: 'Delete', danger: true })) {
                          removeSchedule.mutate(b.id)
                        }
                      })()
                    }}
                  >
                    Delete
                  </button>
                </td>
              </tr>
            ))}
            {!mine.length && (
              <tr>
                <td colSpan={5} className="px-4 py-8 text-center text-gray-500 dark:text-gray-400">
                  No scheduled backups for this database.
                </td>
              </tr>
            )}
          </tbody>
        </table>
      </div>
      <form
        className="panel-card grid gap-3 p-4 sm:grid-cols-2"
        onSubmit={(e) => {
          e.preventDefault()
          create.mutate()
        }}
      >
        <label className="block text-sm">
          <span className="mb-1 block text-gray-500 dark:text-gray-400">Cron frequency</span>
          <input
            value={frequency}
            onChange={(e) => setFrequency(e.target.value)}
            className="panel-field w-full rounded-lg px-3 py-2 font-mono text-sm"
          />
        </label>
        <label className="block text-sm">
          <span className="mb-1 block text-gray-500 dark:text-gray-400">Retention (days)</span>
          <input
            value={retention}
            onChange={(e) => setRetention(e.target.value)}
            className="panel-field w-full rounded-lg px-3 py-2 text-sm"
          />
        </label>
        <div className="block text-sm sm:col-span-2">
          <span className="mb-1 block text-gray-500 dark:text-gray-400">S3 storages (optional)</span>
          <S3DestinationPicker
            storages={storages.data?.s3_storages || []}
            selected={s3Ids}
            onChange={setS3Ids}
          />
        </div>
        {create.error && <p className="text-sm text-error-500 sm:col-span-2">{create.error.message}</p>}
        <div className="sm:col-span-2">
          <Btn primary type="submit">
            {create.isPending ? 'Saving…' : 'Add schedule'}
          </Btn>
        </div>
      </form>
    </div>
  )
}


function DatabaseContainerMetrics({ dbId, active }: { dbId: string; active: boolean }) {
  const stats = useQuery({
    queryKey: ['database-metrics', dbId],
    queryFn: () => api.databaseMetrics(dbId),
    enabled: active,
    refetchInterval: active ? 45_000 : false,
    refetchIntervalInBackground: false,
    staleTime: 30_000,
  })
  const containers = stats.data?.containers || []

  return (
    <div className="space-y-3">
      <h3 className="text-sm font-medium text-gray-900 dark:text-white">Container</h3>
      <div className="panel-card overflow-x-auto" tabIndex={0} aria-label="Container stats">
        <table className="w-full text-left text-sm">
          <thead className="bg-gray-50 text-gray-500 dark:bg-white/5 dark:text-gray-400">
            <tr>
              <th className="px-3 py-2">Name</th>
              <th className="px-3 py-2">CPU %</th>
              <th className="px-3 py-2">Memory</th>
              <th className="px-3 py-2">Mem %</th>
              <th className="px-3 py-2">Net I/O</th>
              <th className="px-3 py-2">Block I/O</th>
            </tr>
          </thead>
          <tbody>
            {containers.map((c) => (
              <tr key={c.name} className="border-t border-gray-200 dark:border-gray-800">
                <td className="px-3 py-2 font-mono text-xs">{c.name}</td>
                <td className="px-3 py-2 tabular-nums">{c.cpu_percent || '—'}</td>
                <td className="px-3 py-2 font-mono text-xs">{c.mem_usage || '—'}</td>
                <td className="px-3 py-2 tabular-nums">{c.mem_percent || '—'}</td>
                <td className="px-3 py-2 font-mono text-xs">{c.net_io || '—'}</td>
                <td className="px-3 py-2 font-mono text-xs">{c.block_io || '—'}</td>
              </tr>
            ))}
            {!containers.length && (
              <tr>
                <td colSpan={6} className="p-0">
                  {stats.isLoading ? (
                    <TableSkeleton rows={3} cols={3} />
                  ) : (
                    <p className="px-4 py-8 text-center text-gray-500 dark:text-gray-400">
                      No container stats yet — start the database.
                    </p>
                  )}
                </td>
              </tr>
            )}
          </tbody>
        </table>
        {stats.error && (
          <p className="border-t border-gray-200 px-3 py-2 text-sm text-error-500 dark:border-gray-800">
            {stats.error.message}
          </p>
        )}
      </div>
    </div>
  )
}

function DatabaseLiveLogs({ dbId }: { dbId: string }) {
  const streamUrl = `/api/v1/databases/${encodeURIComponent(dbId)}/logs/stream?${new URLSearchParams({ tail: '200' })}`
  const { lines, status, error, reconnect } = useLogStream(streamUrl)

  const downloadLogs = () => {
    downloadText(`${dbId}-logs.txt`, lines.join('\n'))
  }

  return (
    <LiveLogViewer
      status={status}
      error={error}
      lines={lines}
      onDownload={downloadLogs}
      onReconnect={reconnect}
    />
  )
}

export function DatabaseDetailPage() {
  const { projectId, envId, dbId } = useParams({ strict: false }) as {
    projectId?: string
    envId?: string
    dbId: string
  }
  const nav = useNavigate()
  const search = useSearch({ strict: false }) as { tab?: string }
  const qc = useQueryClient()
  const toast = useToast()
  const tab: DbTabId = isDbTabId(search.tab) ? search.tab : 'configuration'
  const setTab = (id: string) => {
    void nav({
      search: ((prev: Record<string, unknown>) => {
        const { tab: _t, ...rest } = prev
        if (id === 'configuration' || !isDbTabId(id)) return rest
        return { ...rest, tab: id }
      }) as never,
      replace: true,
    })
  }
  const [deleteOpen, setDeleteOpen] = useState(false)
  const db = useQuery({
    queryKey: ['database', dbId],
    queryFn: () => api.getDatabase(dbId),
    refetchInterval: (q) =>
      ['stopping', 'starting', 'restarting'].includes(q.state.data?.status || '') ? 2000 : false,
  })
  const flushCache = useMutation({
    mutationFn: () => api.flushDatabaseCache(dbId),
  })
  const destinations = useQuery({ queryKey: ['destinations'], queryFn: api.destinations })
  const serverId =
    (destinations.data?.destinations || []).find((dd) => dd.id === db.data?.destination_id)?.server_id || ''
  const metrics = useQuery({
    queryKey: ['server-metrics', serverId],
    queryFn: () => api.serverMetrics(serverId, 20),
    enabled: Boolean(serverId) && tab === 'metrics',
    staleTime: 25_000,
    refetchInterval: tab === 'metrics' ? 30_000 : false,
    refetchIntervalInBackground: false,
  })

  const [isPublic, setIsPublic] = useState(false)
  const [publicPort, setPublicPort] = useState('')
  const [enableSSL, setEnableSSL] = useState(false)
  const [caPem, setCaPem] = useState('')
  const [caError, setCaError] = useState('')
  useEffect(() => {
    // Previous database's CA must never be shown/downloaded as this one's.
    setCaPem('')
    setCaError('')
    setDeleteOpen(false)
    setIsPublic(false)
    setPublicPort('')
    setEnableSSL(false)
  }, [dbId])
  const syncedDbRef = useRef('')
  useEffect(() => {
    if (!db.data || syncedDbRef.current === dbId) return
    syncedDbRef.current = dbId
    setIsPublic(Boolean(db.data.is_public))
    setPublicPort(db.data.public_port != null ? String(db.data.public_port) : '')
    setEnableSSL(Boolean(db.data.enable_ssl))
  }, [db.data, dbId])
  const tls = useQuery({
    queryKey: ['database-tls', dbId],
    queryFn: () => api.databaseTLS(dbId),
    enabled: tab === 'configuration',
  })

  const start = useMutation({
    mutationFn: () => api.startDatabase(dbId),
    onSuccess: () => {
      toast.success('Start scheduled')
      void qc.invalidateQueries({ queryKey: ['database', dbId] })
    },
    onError: (e: Error) => toast.error(e.message || 'Start failed'),
  })
  const stop = useMutation({
    mutationFn: () => api.stopDatabase(dbId),
    onSuccess: () => {
      toast.success('Stop scheduled')
      void qc.invalidateQueries({ queryKey: ['database', dbId] })
    },
    onError: (e: Error) => toast.error(e.message || 'Stop failed'),
  })
  const patch = useMutation({
    mutationFn: (body: Parameters<typeof api.updateDatabase>[1]) => api.updateDatabase(dbId, body),
    onSuccess: () => void qc.invalidateQueries({ queryKey: ['database', dbId] }),
  })
  const patchSSL = useMutation({
    mutationFn: (enabled: boolean) => api.updateDatabase(dbId, { enable_ssl: enabled }),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['database', dbId] })
      void qc.invalidateQueries({ queryKey: ['database-tls', dbId] })
    },
  })
  const remove = useMutation({
    mutationFn: (body: Parameters<typeof api.deleteDatabase>[1]) => api.deleteDatabase(dbId, body),
    onSuccess: () => {
      setDeleteOpen(false)
      toast.success('Deletion scheduled')
      void qc.invalidateQueries({ queryKey: ['databases'] })
      void qc.invalidateQueries({ queryKey: ['deletions'] })
      if (projectId && envId) {
        void nav({ to: '/projects/$projectId/environments/$envId', params: { projectId, envId } })
      } else {
        void nav({ to: '/projects' })
      }
    },
    onError: (e: Error) => toast.error(e.message || 'Could not schedule deletion'),
  })

  const back =
    projectId && envId ? (
      <BackLink
        label="Resources"
        to="/projects/$projectId/environments/$envId"
        params={{ projectId, envId }}
      />
    ) : (
      <BackLink label="Projects" to="/projects" />
    )

  if (db.isLoading) return <DetailPageSkeleton withSideNav={false} />
  if (db.error || !db.data) {
    return (
      <div className="space-y-4">
        <p className="text-error-500">{db.error?.message || 'Database not found'}</p>
        {back}
      </div>
    )
  }

  const d = db.data

  return (
    <div className="space-y-6">
      <div className="flex flex-wrap items-end justify-between gap-4">
        <div>
          {back}
          <div className="mt-2 flex items-center gap-3">
            <ServiceLogo src={logoForDatabaseEngine(d.engine)} name={d.name} className="h-11 w-11" />
            <div>
              <h1 className="text-xl font-semibold tracking-tight text-gray-900 dark:text-white">{d.name}</h1>
              <p className="mt-1 text-sm text-gray-500 dark:text-gray-400">
                {d.engine} · {d.status}
              </p>
            </div>
          </div>
        </div>
        <div className="flex gap-2">
          <Btn onClick={() => start.mutate()}>Start</Btn>
          <Btn onClick={() => stop.mutate()}>Stop</Btn>
        </div>
      </div>

      <ResourceTabs tabs={DB_TABS} active={tab} onChange={setTab} />

      {tab === 'configuration' && (
        <TabPanel>
          <div className="grid gap-4 sm:grid-cols-3">
            <Meta label="Status" value={d.status} />
            <Meta label="Engine" value={d.engine} />
            <Meta label="Image" value={d.image || '—'} />
          </div>
          <div className="mt-6">
            <HealthcheckNote kind="database" status={d.status} />
          </div>
          {(start.error || stop.error) && (
            <p className="mt-4 text-sm text-error-500">{(start.error || stop.error)?.message}</p>
          )}
          {d.engine !== 'sqlite' && (() => {
            const info: Record<string, { port: number; user: string; db: string; scheme: string }> = {
              postgresql: { port: 5432, user: 'postgres', db: 'postgres', scheme: 'postgres' },
              mysql: { port: 3306, user: 'root', db: '', scheme: 'mysql' },
              mariadb: { port: 3306, user: 'root', db: '', scheme: 'mysql' },
              mongodb: { port: 27017, user: 'dockfin', db: 'admin', scheme: 'mongodb' },
              redis: { port: 6379, user: '', db: '', scheme: 'redis' },
              keydb: { port: 6379, user: '', db: '', scheme: 'redis' },
              dragonfly: { port: 6379, user: '', db: '', scheme: 'redis' },
              clickhouse: { port: 8123, user: 'default', db: 'default', scheme: 'http' },
            }
            const c = info[(d.engine || '').toLowerCase()]
            if (!c) return null
            const host = `dockfin-db-${d.id}`
            const auth = c.user ? `${c.user}:<password>@` : ':<password>@'
            const url = `${c.scheme}://${auth}${host}:${c.port}${c.db ? `/${c.db}` : ''}`
            return (
              <div className="mt-6 panel-card space-y-3 p-5">
                <h3 className="text-sm font-semibold text-gray-900 dark:text-white">Connection</h3>
                <p className="text-sm text-gray-500 dark:text-gray-400">
                  Apps in the same environment reach this database at the internal host below.
                  The password is the one set when the database was created; it is stored
                  encrypted and never shown here — put it in your app's environment variables.
                </p>
                <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
                  <Meta label="Internal host" value={host} />
                  <Meta label="Port" value={String(c.port)} />
                  <Meta label="User" value={c.user || '—'} />
                  <Meta label="Database" value={c.db || '—'} />
                </div>
                <code className="block overflow-x-auto rounded-lg bg-gray-50 px-3 py-2 font-mono text-xs break-all dark:bg-white/5">
                  {url}
                </code>
                {d.is_public && d.public_port ? (
                  <p className="text-xs text-gray-500 dark:text-gray-400">
                    Also published on host port {d.public_port} for external connections.
                  </p>
                ) : null}
              </div>
            )
          })()}

          {d.engine === 'sqlite' ? (
            <SqliteDatabaseCard key={dbId} db={d} />
          ) : (
          <>
          <div className="mt-6 panel-card space-y-4 p-5">
            <h3 className="text-sm font-semibold text-gray-900 dark:text-white">Public networking</h3>
            <label className="flex items-center gap-3 text-sm">
              <input
                type="checkbox"
                checked={isPublic}
                onChange={(e) => setIsPublic(e.target.checked)}
              />
              <span>
                <span className="font-medium text-gray-900 dark:text-white">Publish port</span>
                <span className="mt-0.5 block text-gray-500 dark:text-gray-400">
                  Expose the database on a host port so it is reachable from outside Docker.
                </span>
              </span>
            </label>
            {isPublic && (
              <Input label="Public port" value={publicPort} onChange={setPublicPort} />
            )}
            <div className="flex flex-wrap items-center gap-3">
              <Btn
                primary
                onClick={() =>
                  patch.mutate({
                    is_public: isPublic,
                    public_port: isPublic ? Number(publicPort) || null : null,
                  })
                }
                disabled={patch.isPending}
              >
                {patch.isPending ? 'Saving…' : 'Save'}
              </Btn>
              <p className="text-xs text-gray-500 dark:text-gray-400">
                Restart or redeploy the database for port publishing changes to take effect on the
                running container.
              </p>
            </div>
            {patch.error && <p className="text-sm text-error-500">{patch.error.message}</p>}
          </div>

          <div className="mt-6 panel-card space-y-4 p-5">
            <h3 className="text-sm font-semibold text-gray-900 dark:text-white">SSL certificate</h3>
            <label className="flex items-center gap-3 text-sm">
              <input
                type="checkbox"
                checked={enableSSL}
                disabled={tls.data?.supported === false}
                onChange={(e) => setEnableSSL(e.target.checked)}
              />
              <span>
                <span className="font-medium text-gray-900 dark:text-white">Enable SSL</span>
                <span className="mt-0.5 block text-gray-500 dark:text-gray-400">
                  Dockfin signs a certificate for this database with the server CA and mounts it on
                  the next start. MySQL and MariaDB then require TLS. Redis and KeyDB keep the
                  normal port and also listen for TLS on 6380. MongoDB allows both.
                </span>
              </span>
            </label>
            {tls.data?.supported === false && (
              <p className="text-sm text-gray-500 dark:text-gray-400">
                SSL is not available for this engine.
              </p>
            )}
            {tls.data?.common_name && (
              <p className="text-xs text-gray-500 dark:text-gray-400">
                Certificate {tls.data.common_name}
                {tls.data.valid_until ? ` · valid until ${new Date(tls.data.valid_until).toLocaleDateString()}` : ''}
                {tls.data.ca_common_name ? ` · CA ${tls.data.ca_common_name}` : ''}
              </p>
            )}
            {!tls.data?.common_name && enableSSL && (
              <p className="text-xs text-gray-500 dark:text-gray-400">
                The certificate is created the next time this database starts.
              </p>
            )}
            <div className="flex flex-wrap gap-2">
              <Btn
                primary
                disabled={patchSSL.isPending || tls.data?.supported === false}
                onClick={() => patchSSL.mutate(enableSSL)}
              >
                {patchSSL.isPending ? 'Saving…' : 'Save SSL'}
              </Btn>
              <Btn
                type="button"
                disabled={!enableSSL}
                onClick={() => {
                  setCaError('')
                  void api
                    .databaseCA(dbId)
                    .then((res) => setCaPem(res.certificate))
                    .catch((e: Error) => {
                      setCaPem('')
                      setCaError(e.message || 'CA certificate is not ready')
                    })
                }}
              >
                Show CA certificate
              </Btn>
              <Btn
                type="button"
                disabled={!tls.data?.common_name}
                onClick={() => {
                  void api.regenerateDatabaseTLS(dbId).then(() => {
                    setCaPem('')
                    setCaError('')
                    void qc.invalidateQueries({ queryKey: ['database-tls', dbId] })
                  }).catch((e: Error) => setCaError(e.message || 'Could not regenerate the certificate'))
                }}
              >
                Regenerate on next start
              </Btn>
            </div>
            {patchSSL.error && <p className="text-sm text-error-500">{patchSSL.error.message}</p>}
            {caError && <p className="text-sm text-error-500">{caError}</p>}
            {caPem && (
              <textarea
                readOnly
                value={caPem}
                className="panel-field h-36 w-full rounded-lg px-3 py-2 font-mono text-xs"
              />
            )}
          </div>
          </>
          )}

          <div className="mt-6">
            <PersistentStoragesPanel key={dbId} databaseId={dbId} editable />
          </div>
          <DatabaseInitScripts key={dbId} databaseId={dbId} />

          {['redis', 'keydb', 'dragonfly'].includes((d.engine || '').toLowerCase()) && (
            <div className="mt-6 panel-card space-y-3 p-5">
              <h3 className="text-sm font-semibold text-gray-900 dark:text-white">Flush cache</h3>
              <p className="text-sm text-gray-500 dark:text-gray-400">
                Runs FLUSHALL inside the database container. Every key is removed.
              </p>
              <Btn
                onClick={() => {
                  if (confirm('Type is not required here. Flush all keys?')) flushCache.mutate()
                }}
                disabled={flushCache.isPending}
              >
                {flushCache.isPending ? 'Flushing…' : 'Flush all keys'}
              </Btn>
              {flushCache.error && <p className="text-sm text-error-500">{flushCache.error.message}</p>}
              {flushCache.data && <p className="text-sm text-success-600">Cache flushed.</p>}
            </div>
          )}
        </TabPanel>
      )}

      {tab === 'files' && (
        <TabPanel>
          <FileBrowser key={dbId} kind="databases" id={dbId} />
        </TabPanel>
      )}

      {tab === 'environment' && (
        <TabPanel>
          <EnvVarsPanel key={dbId} resourceType="database" resourceId={dbId} title="" />
        </TabPanel>
      )}

      {tab === 'backups' && (
        <TabPanel>
          <DatabaseBackupsPanel dbId={dbId} />
        </TabPanel>
      )}

      {tab === 'logs' && (
        <TabPanel>
          <DatabaseLiveLogs dbId={dbId} />
        </TabPanel>
      )}

      {tab === 'terminal' && (
        <TabPanel>
          {serverId ? (
            <ServerTerminal
              serverId={serverId}
              defaultContainer={`dockfin-db-${dbId}`}
              containerOptions={[`dockfin-db-${dbId}`]}
              hideHostShell
            />
          ) : (
            <p className="text-sm text-gray-500 dark:text-gray-400">
              Assign a destination so the database container terminal can connect.
            </p>
          )}
        </TabPanel>
      )}

      {tab === 'metrics' && (
        <TabPanel>
          <div className="space-y-6">
            <DatabaseContainerMetrics dbId={dbId} active={tab === 'metrics'} />
            {serverId ? (
              <div className="space-y-3">
                <p className="text-sm text-gray-500 dark:text-gray-400">
                  Host-level metrics for the server running this database.{' '}
                  <Link
                    to="/servers/$serverId"
                    params={{ serverId }}
                    className="text-brand-600 dark:text-brand-400"
                  >
                    Open server →
                  </Link>
                </p>
                <ServerMetricsView
                  metrics={metrics.data?.metrics || []}
                  loading={metrics.isLoading}
                />
                {metrics.error && <p className="text-sm text-error-500">{metrics.error.message}</p>}
              </div>
            ) : (
              <p className="text-sm text-gray-500 dark:text-gray-400">
                Assign a destination to view server metrics for this database.
              </p>
            )}
          </div>
        </TabPanel>
      )}

      {tab === 'tags' && (
        <TabPanel>
          <ResourceTagsPanel key={dbId} resourceType="database" resourceId={dbId} />
        </TabPanel>
      )}

      {tab === 'danger' && (
        <TabPanel>
          <div className="space-y-4">
            <div className="panel-card space-y-3 border-error-200 p-5 dark:border-error-500/30">
              <h2 className="text-sm font-semibold text-error-500">Stop database</h2>
              <p className="text-sm text-gray-500 dark:text-gray-400">
                Stops the container on the remote server without removing Dockfin configuration.
              </p>
              <p className="text-sm text-gray-600 dark:text-gray-300">
                Current status: <span className="font-medium capitalize">{d.status || 'unknown'}</span>
              </p>
              <Btn onClick={() => stop.mutate()} disabled={stop.isPending}>
                {stop.isPending ? 'Stopping…' : 'Stop now'}
              </Btn>
            </div>
            <DangerZoneCard>
              <div>
                <h3 className="text-sm font-semibold text-error-500">Delete Resource</h3>
                <p className="mt-1 text-sm text-gray-500 dark:text-gray-400">
                  This will stop your containers, delete related data, and remove the database from
                  Dockfin. Beware — there is no coming back.
                </p>
                <p className="mt-2 text-sm text-gray-600 dark:text-gray-300">
                  Container status:{' '}
                  <span className="font-medium capitalize">{d.status || 'unknown'}</span>
                  {d.status === 'running'
                    ? ' — will be stopped and removed.'
                    : ' — will be removed if present on the server.'}
                </p>
              </div>
              <Btn type="button" onClick={() => setDeleteOpen(true)}>
                Delete
              </Btn>
            </DangerZoneCard>
            <DangerConfirmModal
              open={deleteOpen}
              onClose={() => setDeleteOpen(false)}
              title="Confirm Resource Deletion?"
              resourceLabel="Resource Name"
              expectedName={d.name}
              statusLine={
                d.status === 'running'
                  ? 'Database container is RUNNING. Deleting will stop it and remove data options you select.'
                  : `Current status: ${d.status || 'unknown'}.`
              }
              actions={[
                'Permanently delete all containers of this resource.',
                'Remove schedules, backup history, and the database record from Dockfin.',
              ]}
              requirePassword
              showResourceCheckboxes
              busy={remove.isPending}
              error={remove.error?.message}
              onConfirm={(payload) => remove.mutate(payload)}
            />
          </div>
        </TabPanel>
      )}
    </div>
  )
}

function Sparkline({
  values,
  maxHint,
  color = '#0d9488',
}: {
  values: number[]
  maxHint?: number
  color?: string
}) {
  if (!values.length) {
    return <div className="flex h-16 items-center text-sm text-gray-500 dark:text-gray-400">No data</div>
  }
  const w = 280
  const h = 64
  const max = Math.max(maxHint || 0, ...values, 1)
  const pts = values
    .map((v, i) => {
      const x = values.length === 1 ? 0 : (i / (values.length - 1)) * w
      const y = h - (v / max) * (h - 4) - 2
      return `${x},${y}`
    })
    .join(' ')
  return (
    <svg viewBox={`0 0 ${w} ${h}`} className="h-16 w-full" preserveAspectRatio="none">
      <polyline fill="none" stroke={color} strokeWidth="2" points={pts} />
    </svg>
  )
}

function ServerMetricsView({
  metrics,
  loading,
}: {
  metrics: import('../lib/api').ServerMetric[]
  loading: boolean
}) {
  if (loading) {
    return (
      <div className="panel-card p-5">
        <PanelSkeleton rows={3} showHeader={false} />
      </div>
    )
  }
  const latest = metrics[metrics.length - 1]
  const cpu = metrics.map((m) => m.cpu_percent)
  const memPct = metrics.map((m) =>
    m.memory_total_bytes > 0 ? (m.memory_used_bytes / m.memory_total_bytes) * 100 : 0,
  )
  const diskPct = metrics.map((m) =>
    m.disk_total_bytes > 0 ? (m.disk_used_bytes / m.disk_total_bytes) * 100 : 0,
  )
  const fmtGiB = (n: number) => `${(n / (1024 ** 3)).toFixed(1)} GiB`

  return (
    <div className="space-y-4">
      <p className="text-sm text-gray-500 dark:text-gray-400">
        {latest
          ? `Recent samples from Sentinel ingest. Latest ${new Date(latest.recorded_at).toLocaleString()}.`
          : 'No Sentinel samples yet. Deploy the Sentinel agent on this server to populate charts — container stats on resource pages come from Docker directly and may already show values.'}
      </p>
      <div className="grid gap-4 sm:grid-cols-3">
        <div className="panel-card p-4">
          <div className="text-xs text-gray-500 dark:text-gray-400">CPU</div>
          <div className="mt-1 text-2xl font-semibold tabular-nums text-gray-900 dark:text-white">
            {latest ? `${latest.cpu_percent.toFixed(1)}%` : '—'}
          </div>
          <Sparkline values={cpu} maxHint={100} color="#0d9488" />
        </div>
        <div className="panel-card p-4">
          <div className="text-xs text-gray-500 dark:text-gray-400">Memory</div>
          <div className="mt-1 text-2xl font-semibold tabular-nums text-gray-900 dark:text-white">
            {latest && latest.memory_total_bytes
              ? `${((latest.memory_used_bytes / latest.memory_total_bytes) * 100).toFixed(0)}%`
              : '—'}
          </div>
          <div className="text-xs text-gray-500 dark:text-gray-400">
            {latest ? `${fmtGiB(latest.memory_used_bytes)} / ${fmtGiB(latest.memory_total_bytes)}` : ''}
          </div>
          <Sparkline values={memPct} maxHint={100} color="#2563eb" />
        </div>
        <div className="panel-card p-4">
          <div className="text-xs text-gray-500 dark:text-gray-400">Disk</div>
          <div className="mt-1 text-2xl font-semibold tabular-nums text-gray-900 dark:text-white">
            {latest && latest.disk_total_bytes
              ? `${((latest.disk_used_bytes / latest.disk_total_bytes) * 100).toFixed(0)}%`
              : '—'}
          </div>
          <div className="text-xs text-gray-500 dark:text-gray-400">
            {latest ? `${fmtGiB(latest.disk_used_bytes)} / ${fmtGiB(latest.disk_total_bytes)}` : ''}
          </div>
          <Sparkline values={diskPct} maxHint={100} color="#d97706" />
        </div>
      </div>
      {!metrics.length && (
        <div className="panel-card p-6 text-center text-sm text-gray-500 dark:text-gray-400">
          No metrics yet. Ensure Sentinel is configured and posting to the ingest endpoint.
        </div>
      )}
    </div>
  )
}

function ServerEdgePanel({
  serverId,
  section,
}: {
  serverId: string
  section: 'tunnel' | 'drains' | 'ca' | 'terminal-access' | 'patches'
}) {
  const qc = useQueryClient()
  const ops = useQuery({
    queryKey: ['server-ops', serverId],
    queryFn: () => api.getServerOps(serverId),
  })
  const members = useQuery({ queryKey: ['team-members'], queryFn: api.teamMembers })
  const [tunnelToken, setTunnelToken] = useState('')
  const [drainEnabled, setDrainEnabled] = useState(false)
  const [drainType, setDrainType] = useState('newrelic')
  const [drainConfig, setDrainConfig] = useState('')
  const [caCert, setCaCert] = useState('')
  const [aclIds, setAclIds] = useState<string[]>([])
  const [aclText, setAclText] = useState('')

  const syncedOpsRef = useRef('')
  const [drainShow, setDrainShow] = useState(false)
  useEffect(() => {
    if (!ops.data || syncedOpsRef.current === serverId) return
    syncedOpsRef.current = serverId
    setDrainEnabled(Boolean(ops.data.log_drain_enabled))
    setDrainType(ops.data.log_drain_type || 'newrelic')
    setDrainConfig(ops.data.log_drain_config || '')
    setCaCert(ops.data.ca_certificate || '')
    setAclIds(ops.data.terminal_acl_user_ids || [])
    setAclText((ops.data.terminal_acl_user_ids || []).join(', '))
  }, [ops.data, serverId])

  const patchOps = useMutation({
    mutationFn: (body: Parameters<typeof api.patchServerOps>[1]) =>
      api.patchServerOps(serverId, body),
    onSuccess: () => void qc.invalidateQueries({ queryKey: ['server-ops', serverId] }),
  })
  const tunnel = useMutation({
    mutationFn: (action: 'install' | 'stop' | 'status') =>
      api.cloudflareTunnelAction(serverId, action, tunnelToken || undefined),
    onSuccess: () => {
      setTunnelToken('')
      void qc.invalidateQueries({ queryKey: ['server-ops', serverId] })
    },
  })
  const patches = useMutation({ mutationFn: () => api.checkServerPatches(serverId) })

  const memberList = members.data?.members || []
  const warnings = patchOps.data?.warnings || []

  return (
    <div className="space-y-4">
      {section === 'tunnel' && (
      <div className="panel-card space-y-4 p-5">
        <div>
          <h2 className="text-lg font-semibold tracking-tight text-gray-900 dark:text-white">Cloudflare Tunnel</h2>
        </div>
        <div className="grid gap-3 sm:grid-cols-2">
          <Meta label="Enabled" value={ops.data?.cloudflare_tunnel_enabled ? 'Yes' : 'No'} />
          <Meta label="Saved token" value={ops.data?.cloudflare_tunnel_token ? 'Saved (hidden)' : '—'} />
        </div>
        <SecretInput label="Tunnel token" value={tunnelToken} onChange={setTunnelToken} secret />
        <div className="flex flex-wrap gap-2">
          <Btn primary onClick={() => tunnel.mutate('install')}>
            {tunnel.isPending ? 'Working…' : 'Install / Start'}
          </Btn>
          <Btn onClick={() => tunnel.mutate('stop')}>Stop</Btn>
          <Btn onClick={() => tunnel.mutate('status')}>Status</Btn>
        </div>
        {tunnel.data?.status && (
          <p className="text-sm text-gray-600 dark:text-gray-300">
            Container status: <span className="font-mono">{tunnel.data.status}</span>
          </p>
        )}
        {tunnel.error && <p className="text-sm text-error-500">{tunnel.error.message}</p>}
      </div>
      )}

      {section === 'drains' && (
      <div className="panel-card space-y-4 p-5">
        <div>
          <h2 className="text-lg font-semibold tracking-tight text-gray-900 dark:text-white">Log Drains</h2>
        </div>
        <label className="flex items-center gap-3 text-sm">
          <input
            type="checkbox"
            checked={drainEnabled}
            onChange={(e) => setDrainEnabled(e.target.checked)}
          />
          <span className="font-medium text-gray-900 dark:text-white">Enable log drain</span>
        </label>
        <label className="block text-sm">
          <span className="mb-1 block text-gray-500 dark:text-gray-400">Type</span>
          <select
            value={drainType}
            onChange={(e) => setDrainType(e.target.value)}
            className="w-full panel-field rounded-lg px-3 py-2"
          >
            <option value="newrelic">New Relic</option>
            <option value="axiom">Axiom</option>
            <option value="custom">Custom</option>
            <option value="cloudwatch">CloudWatch</option>
          </select>
        </label>
        <label className="block text-sm">
          <span className="mb-1 block text-gray-500 dark:text-gray-400">
            Config (JSON, e.g. endpoint + API key)
          </span>
          {drainShow ? (
          <textarea
            value={drainConfig}
            onChange={(e) => setDrainConfig(e.target.value)}
            rows={4}
            placeholder={
              drainType === 'cloudwatch'
                ? '{"region":"us-east-1","group":"dockfin","stream_prefix":"app","access_key_id":"…","secret_access_key":"…"}'
                : '{"endpoint":"https://log-api.newrelic.com/log/v1","api_key":"…"}'
            }
            className="w-full panel-field rounded-lg px-3 py-2 font-mono text-xs"
          />
          ) : (
            <div className="flex items-center gap-3 rounded-lg border border-gray-200 px-3 py-2 dark:border-gray-800">
              <span className="flex-1 font-mono text-xs text-gray-500">
                {drainConfig ? '•••••••• (config saved, hidden)' : 'No config yet'}
              </span>
              <Btn type="button" onClick={() => setDrainShow(true)}>
                {drainConfig ? 'Reveal / edit' : 'Add config'}
              </Btn>
            </div>
          )}
        </label>
        <Btn
          primary
          disabled={patchOps.isPending}
          onClick={() =>
            patchOps.mutate({
              log_drain_enabled: drainEnabled,
              log_drain_type: drainType,
              log_drain_config: drainConfig,
            })
          }
        >
          {patchOps.isPending ? 'Saving…' : 'Save log drain'}
        </Btn>
      </div>
      )}

      {section === 'ca' && (
      <div className="panel-card space-y-4 p-5">
        <div>
          <h2 className="text-lg font-semibold tracking-tight text-gray-900 dark:text-white">CA Certificate</h2>
        </div>
        <textarea
          value={caCert}
          onChange={(e) => setCaCert(e.target.value)}
          rows={6}
          placeholder="-----BEGIN CERTIFICATE-----"
          className="w-full panel-field rounded-lg px-3 py-2 font-mono text-xs"
        />
        <Btn primary onClick={() => patchOps.mutate({ ca_certificate: caCert })}>
          {patchOps.isPending ? 'Saving…' : 'Save certificate'}
        </Btn>
      </div>
      )}

      {section === 'terminal-access' && (
      <div className="panel-card space-y-4 p-5">
        <div>
          <h2 className="text-lg font-semibold tracking-tight text-gray-900 dark:text-white">Terminal Access</h2>
        </div>
        {memberList.length ? (
          <div className="space-y-2">
            {memberList.map((m) => (
              <label key={m.user_id} className="flex items-center gap-3 text-sm">
                <input
                  type="checkbox"
                  checked={aclIds.includes(m.user_id)}
                  onChange={(e) =>
                    setAclIds((prev) =>
                      e.target.checked
                        ? [...prev, m.user_id]
                        : prev.filter((id) => id !== m.user_id),
                    )
                  }
                />
                <span className="text-gray-900 dark:text-white">
                  {m.name || m.email}{' '}
                  <span className="text-xs text-gray-500 dark:text-gray-400">({m.role})</span>
                </span>
              </label>
            ))}
          </div>
        ) : (
          <label className="block text-sm">
            <span className="mb-1 block text-gray-500 dark:text-gray-400">
              Allowed user IDs (comma separated)
            </span>
            <textarea
              value={aclText}
              onChange={(e) => {
                setAclText(e.target.value)
                setAclIds(
                  e.target.value
                    .split(',')
                    .map((v) => v.trim())
                    .filter(Boolean),
                )
              }}
              rows={3}
              className="w-full panel-field rounded-lg px-3 py-2 font-mono text-xs"
            />
          </label>
        )}
        <Btn primary onClick={() => patchOps.mutate({ terminal_acl_user_ids: aclIds })}>
          {patchOps.isPending ? 'Saving…' : 'Save terminal access'}
        </Btn>
      </div>
      )}

      {section === 'patches' && (
      <div className="panel-card space-y-4 p-5">
        <div>
          <h2 className="text-lg font-semibold tracking-tight text-gray-900 dark:text-white">Patching</h2>
        </div>
        <Btn primary onClick={() => patches.mutate()}>
          {patches.isPending ? 'Checking…' : 'Check for updates'}
        </Btn>
        {patches.data && (
          <>
            <p className="text-sm text-gray-600 dark:text-gray-300">
              {patches.data.count} update(s) pending.
            </p>
            <pre className="max-h-64 overflow-auto rounded-lg bg-gray-950 p-3 font-mono text-xs text-gray-200">
              {patches.data.output}
            </pre>
          </>
        )}
        {patches.error && <p className="text-sm text-error-500">{patches.error.message}</p>}
      </div>
      )}

      {warnings.length > 0 && (
        <p className="text-sm text-warning-500">{warnings.join(' · ')}</p>
      )}
      {patchOps.error && <p className="text-sm text-error-500">{patchOps.error.message}</p>}
    </div>
  )
}

function ServerHealthPanel({
  serverId,
  diskNotify,
  setDiskNotify,
}: {
  serverId: string
  diskNotify: string
  setDiskNotify: (v: string) => void
}) {
  const qc = useQueryClient()
  const health = useQuery({
    queryKey: ['server-health', serverId],
    queryFn: () => api.serverHealth(serverId),
  })
  const check = useMutation({
    mutationFn: () => api.checkServerHealth(serverId),
    onSuccess: () => void qc.invalidateQueries({ queryKey: ['server-health', serverId] }),
  })
  const save = useMutation({
    mutationFn: () =>
      api.patchServerOps(serverId, {
        disk_usage_notification_threshold:
          diskNotify.trim() === '' || !Number.isFinite(Number(diskNotify)) ? 80 : Number(diskNotify),
      }),
    onSuccess: () => void qc.invalidateQueries({ queryKey: ['server-ops', serverId] }),
  })
  const h = check.data?.health || health.data
  return (
    <TabPanel>
      <div className="panel-card space-y-4 p-5">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div>
            <h2 className="text-lg font-semibold text-gray-900 dark:text-white">Server health</h2>
            <p className="mt-1 text-sm text-gray-500 dark:text-gray-400">
              Dockfin checks reachability, disk use, the Traefik image, and pending OS patches. Alerts use the notification channels already configured for this team.
            </p>
          </div>
          <Btn primary disabled={check.isPending} onClick={() => check.mutate()}>
            {check.isPending ? 'Checking…' : 'Check now'}
          </Btn>
        </div>
        {health.isLoading && <p className="text-sm text-gray-500">Loading…</p>}
        {(health.error || check.error) && (
          <p className="text-sm text-error-500">{((health.error || check.error) as Error).message}</p>
        )}
        {h && (
          <div className="grid gap-3 sm:grid-cols-2">
            <Meta label="Reachable" value={h.reachable ? 'Yes' : 'No'} />
            <Meta label="Failed checks" value={String(h.consecutive_failures || 0)} />
            <Meta label="Disk used" value={h.disk_used_percent == null ? '—' : `${h.disk_used_percent}%`} />
            <Meta label="Traefik" value={h.traefik_image || '—'} />
            <Meta label="Traefik outdated" value={h.traefik_outdated ? 'Yes' : 'No'} />
            <Meta label="Pending patches" value={String(h.patch_count || 0)} />
          </div>
        )}
        {h?.last_error && <p className="text-sm text-error-500">{h.last_error}</p>}
        {(check.data?.warnings || []).map((w) => (
          <p key={w} className="text-sm text-amber-600 dark:text-amber-400">{w}</p>
        ))}
        <div className="max-w-xs">
          <Input label="Disk alert threshold %" value={diskNotify} onChange={setDiskNotify} />
        </div>
        <Btn disabled={save.isPending} onClick={() => save.mutate()}>
          {save.isPending ? 'Saving…' : 'Save threshold'}
        </Btn>
        {save.error && <p className="text-sm text-error-500">{save.error.message}</p>}
      </div>
    </TabPanel>
  )
}

export function ServerDetailPage() {
  const { serverId } = useParams({ strict: false }) as { serverId: string }
  const search = useSearch({ strict: false }) as { tab?: string }
  const nav = useNavigate()
  const qc = useQueryClient()
  const tab = serverSection(search.tab)
  const setTab = (id: ServerSection) => {
    void nav({ to: '/servers/$serverId', params: { serverId }, search: { tab: id } })
  }
  const [destName, setDestName] = useState('')
  const [destKind, setDestKind] = useState('standalone')
  const [destNetwork, setDestNetwork] = useState('dockfin')
  const [wildcardDomain, setWildcardDomain] = useState('')
  const [magicDomain, setMagicDomain] = useState('sslip.io')
  const [publicIP, setPublicIP] = useState('')
  const [jumpHostId, setJumpHostId] = useState('')
  const [cleanupFreq, setCleanupFreq] = useState('0 0 * * *')
  const [cleanupThreshold, setCleanupThreshold] = useState('80')
  const [forceCleanup, setForceCleanup] = useState(false)
  const [diskNotify, setDiskNotify] = useState('80')
  const [catchallOn, setCatchallOn] = useState(false)
  const [catchallURL, setCatchallURL] = useState('')
  const [catchallPermanent, setCatchallPermanent] = useState(false)
  const [transferTeam, setTransferTeam] = useState('')
  const [transferConfirm, setTransferConfirm] = useState('')
  const [transferError, setTransferError] = useState('')
  const [transferMsg, setTransferMsg] = useState('')
  const [bundlePass, setBundlePass] = useState('')
  const [bundleError, setBundleError] = useState('')
  const { teams } = useAuth()
  const [proxyCfgName, setProxyCfgName] = useState('custom.yml')
  const [proxyCfgValue, setProxyCfgValue] = useState('')
  const [freshToken, setFreshToken] = useState('')
  useEffect(() => {
    // Nothing typed for one server (bundle password, proxy config that may
    // hold secrets, transfer target/confirmation, catchall) may carry over
    // and be submitted against the next server.
    setDestName('')
    setDestKind('standalone')
    setDestNetwork('dockfin')
    setFreshToken('')
    setWildcardDomain('')
    setMagicDomain('sslip.io')
    setPublicIP('')
    setJumpHostId('')
    setCleanupFreq('0 0 * * *')
    setCleanupThreshold('80')
    setForceCleanup(false)
    setDiskNotify('80')
    setCatchallOn(false)
    setCatchallURL('')
    setCatchallPermanent(false)
    setTransferTeam('')
    setTransferConfirm('')
    setTransferError('')
    setTransferMsg('')
    setBundlePass('')
    setBundleError('')
    setProxyCfgName('custom.yml')
    setProxyCfgValue('')
  }, [serverId])

  const server = useQuery({ queryKey: ['server', serverId], queryFn: () => api.getServer(serverId) })
  const allServers = useQuery({ queryKey: ['servers'], queryFn: api.servers })
  useEffect(() => {
    if (!server.data) return
    setWildcardDomain(server.data.wildcard_domain || '')
    setMagicDomain(server.data.magic_domain || 'sslip.io')
    setPublicIP(server.data.public_ip || '')
    setJumpHostId(server.data.jump_host_id || '')
  }, [server.data])
  const destinations = useQuery({ queryKey: ['destinations'], queryFn: api.destinations })
  const metrics = useQuery({
    queryKey: ['server-metrics', serverId],
    queryFn: () => api.serverMetrics(serverId, 20),
    refetchInterval: tab === 'metrics' ? 30_000 : false,
    refetchIntervalInBackground: false,
    staleTime: 25_000,
  })
  const ops = useQuery({
    queryKey: ['server-ops', serverId],
    queryFn: () => api.getServerOps(serverId),
    enabled: tab === 'sentinel' || tab === 'cleanup' || tab === 'advanced' || tab === 'proxy' || tab === 'health',
  })
  useEffect(() => {
    if (!ops.data) return
    setCleanupFreq(ops.data.docker_cleanup_frequency || '0 0 * * *')
    setCleanupThreshold(String(ops.data.docker_cleanup_threshold ?? 80))
    setForceCleanup(Boolean(ops.data.force_docker_cleanup))
    setDiskNotify(String(ops.data.disk_usage_notification_threshold ?? 80))
    setCatchallOn(Boolean(ops.data.proxy_catchall_enabled))
    setCatchallURL(ops.data.proxy_catchall_url || '')
    setCatchallPermanent(Boolean(ops.data.proxy_catchall_permanent))
  }, [ops.data])
  const cleanupExecs = useQuery({
    queryKey: ['docker-cleanup', serverId],
    queryFn: () => api.dockerCleanupExecutions(serverId),
    enabled: tab === 'cleanup',
    refetchInterval: tab === 'cleanup' ? 5000 : false,
  })
  const proxyDynamic = useQuery({
    queryKey: ['proxy-dynamic', serverId],
    queryFn: () => api.listProxyDynamic(serverId),
    enabled: tab === 'proxy-dynamic',
  })
  const proxyLogs = useQuery({
    queryKey: ['proxy-logs', serverId],
    queryFn: () => api.proxyLogs(serverId),
    enabled: tab === 'proxy-logs',
  })
  const sentinelLogs = useQuery({
    queryKey: ['sentinel-logs', serverId],
    queryFn: () => api.sentinelLogs(serverId),
    enabled: tab === 'sentinel-logs',
    refetchInterval: tab === 'sentinel-logs' ? 10000 : false,
  })
  const apps = useQuery({
    queryKey: ['applications'],
    queryFn: () => api.applications(),
    enabled: tab === 'resources',
  })
  const databases = useQuery({
    queryKey: ['databases'],
    queryFn: () => api.databases(),
    enabled: tab === 'resources',
  })
  const services = useQuery({
    queryKey: ['services'],
    queryFn: () => api.services(),
    enabled: tab === 'resources',
  })
  const keys = useQuery({
    queryKey: ['keys'],
    queryFn: api.keys,
    enabled: tab === 'private-key',
  })
  const hostImages = useQuery({
    queryKey: ['server-images', serverId],
    queryFn: () => api.serverImages(serverId),
    enabled: tab === 'images',
  })
  const registries = useQuery({
    queryKey: ['docker-registries'],
    queryFn: api.dockerRegistries,
    enabled: tab === 'registries',
  })

  const validate = useMutation({
    mutationFn: () => api.validateServer(serverId),
    onSuccess: () => void qc.invalidateQueries({ queryKey: ['server', serverId] }),
  })
  const startProxy = useMutation({
    mutationFn: () => api.startProxy(serverId),
    onSuccess: () => void qc.invalidateQueries({ queryKey: ['server', serverId] }),
  })
  const stopProxy = useMutation({
    mutationFn: () => api.stopProxy(serverId),
    onSuccess: () => void qc.invalidateQueries({ queryKey: ['server', serverId] }),
  })
  const remove = useMutation({
    mutationFn: () => api.deleteServer(serverId),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['servers'] })
      void nav({ to: '/servers' })
    },
  })
  const patchSettings = useMutation({
    mutationFn: (body: {
      is_build_server?: boolean
      is_swarm_manager?: boolean
      wildcard_domain?: string
      magic_domain?: string
      public_ip?: string
      jump_host_id?: string | null
    }) => api.patchServerSettings(serverId, body),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['server', serverId] })
      void qc.invalidateQueries({ queryKey: ['servers'] })
    },
  })
  const createDest = useMutation({
    mutationFn: () =>
      api.createDestination(serverId, {
        name: destName,
        kind: destKind,
        network: destNetwork || undefined,
      }),
    onSuccess: () => {
      setDestName('')
      void qc.invalidateQueries({ queryKey: ['destinations'] })
    },
  })
  const patchOps = useMutation({
    mutationFn: (body: Parameters<typeof api.patchServerOps>[1]) => api.patchServerOps(serverId, body),
    onSuccess: () => void qc.invalidateQueries({ queryKey: ['server-ops', serverId] }),
  })
  const sentinelMut = useMutation({
    mutationFn: (action: 'install' | 'restart' | 'stop') => api.sentinelAction(serverId, action),
    onSuccess: (data) => {
      if (data.sentinel_token) setFreshToken(data.sentinel_token)
      void qc.invalidateQueries({ queryKey: ['server-ops', serverId] })
      void qc.invalidateQueries({ queryKey: ['sentinel-logs', serverId] })
    },
  })
  const rotateToken = useMutation({
    mutationFn: () => api.rotateSentinelToken(serverId),
    onSuccess: (data) => {
      setFreshToken(data.sentinel_token)
      void qc.invalidateQueries({ queryKey: ['server-ops', serverId] })
    },
  })
  const runCleanup = useMutation({
    mutationFn: async () => {
      const queued = await api.runDockerCleanup(serverId)
      return waitForJob(queued.job.id)
    },
    onSuccess: () => void qc.invalidateQueries({ queryKey: ['docker-cleanup', serverId] }),
  })
  const saveProxyCfg = useMutation({
    mutationFn: () => api.upsertProxyDynamic(serverId, { name: proxyCfgName, value: proxyCfgValue }),
    onSuccess: () => {
      setProxyCfgValue('')
      void qc.invalidateQueries({ queryKey: ['proxy-dynamic', serverId] })
    },
  })
  const deleteProxyCfg = useMutation({
    mutationFn: (configId: string) => api.deleteProxyDynamic(serverId, configId),
    onSuccess: () => void qc.invalidateQueries({ queryKey: ['proxy-dynamic', serverId] }),
    onError: (e: Error) => setTransferError(e.message),
  })

  if (server.isLoading) return <DetailPageSkeleton withSideNav />
  if (server.error || !server.data) {
    return (
      <div className="space-y-4">
        <p className="text-error-500">{server.error?.message || 'Server not found'}</p>
        <BackLink label="Servers" to="/servers" />
      </div>
    )
  }

  const s = server.data
  const serverDests = (destinations.data?.destinations || []).filter((d) => d.server_id === serverId)

  const destIds = new Set(serverDests.map((d) => d.id))
  const onServer = (destinationId?: string | null, resourceServerId?: string | null) => {
    if (destinationId) return destIds.has(destinationId)
    return resourceServerId === serverId
  }
  const resourcesLoading =
    apps.isLoading || databases.isLoading || services.isLoading || destinations.isLoading
  const attachedKey = (keys.data?.private_keys || []).find((k) => k.id === s.private_key_id)
  const sideItems: SideNavItem<ServerSection>[] = SERVER_NAV.map((item) => item)

  return (
    <div className="flex flex-col gap-2 md:flex-row md:items-start">
      <ConfigSideNav
        items={sideItems}
        groups={SERVER_NAV_GROUPS}
        active={tab}
        onSelect={setTab}
        header={
          <Link
            to="/servers"
            className="mb-2 inline-flex h-7 items-center gap-1 rounded-md px-1.5 text-[13px] font-medium text-gray-600 hover:bg-gray-100 hover:text-gray-900 dark:text-gray-300 dark:hover:bg-white/10 dark:hover:text-white"
          >
            <ChevronLeft className="h-3.5 w-3.5 shrink-0" strokeWidth={2.25} />
            Servers
          </Link>
        }
      />
      <div className="min-w-0 flex-1 space-y-4">
      {tab === 'general' && (
        <TabPanel>
          <div className="mb-4 flex flex-wrap items-center justify-between gap-3">
            <div className="min-w-0">
              <h1 className="truncate text-lg font-semibold tracking-tight text-gray-900 dark:text-white">{s.name}</h1>
              <p className="font-mono text-xs text-gray-500 dark:text-gray-400">
                {s.user_name}@{s.ip}:{s.port}
              </p>
            </div>
            <Btn onClick={() => validate.mutate()}>{validate.isPending ? 'Validating…' : 'Validate'}</Btn>
          </div>
          <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-4">
            <Meta label="Reachable" value={s.is_reachable ? 'Yes' : 'No'} />
            <Meta label="Docker" value={s.is_usable ? s.docker_version || 'ok' : 'Unavailable'} />
            <Meta label="Proxy type" value={s.proxy_type || '—'} />
            <Meta label="Proxy status" value={s.proxy_status || '—'} />
            <Meta label="Build server" value={s.is_build_server ? 'Yes' : 'No'} />
            <Meta label="Swarm manager" value={s.is_swarm_manager ? 'Yes' : 'No'} />
          </div>
          {validate.error && <p className="mt-4 text-sm text-error-500">{validate.error.message}</p>}
        </TabPanel>
      )}

      {tab === 'metrics' && (
        <TabPanel>
          <ServerMetricsView metrics={metrics.data?.metrics || []} loading={metrics.isLoading} />
          {metrics.error && <p className="mt-3 text-sm text-error-500">{metrics.error.message}</p>}
        </TabPanel>
      )}

      {tab === 'github-runners' && (
        <TabPanel>
          <GithubRunners key={serverId} serverId={serverId} />
        </TabPanel>
      )}

      {tab === 'sentinel' && (
        <TabPanel>
          <div className="panel-card space-y-4 p-5">
            <div className="grid gap-3 sm:grid-cols-2">
              <Meta label="Enabled" value={ops.data?.sentinel_enabled ? 'Yes' : 'No'} />
              <div className="panel-card p-4">
                <div className="text-xs text-gray-500 dark:text-gray-400">Token</div>
                <div className="mt-1">
                  <SecretValue identityKey={serverId} value={freshToken || ops.data?.sentinel_token || ''} secret />
                </div>
              </div>
            </div>
            <label className="flex items-center gap-3 text-sm">
              <input
                type="checkbox"
                checked={Boolean(ops.data?.sentinel_enabled)}
                onChange={(e) => patchOps.mutate({ sentinel_enabled: e.target.checked })}
              />
              <span className="font-medium text-gray-900 dark:text-white">Sentinel metrics agent</span>
            </label>
            <div className="flex flex-wrap gap-2">
              <Btn primary onClick={() => sentinelMut.mutate('install')}>
                {sentinelMut.isPending ? 'Working…' : 'Install / Start'}
              </Btn>
              <Btn onClick={() => sentinelMut.mutate('restart')}>Restart</Btn>
              <Btn onClick={() => sentinelMut.mutate('stop')}>Stop</Btn>
              <Btn onClick={() => rotateToken.mutate()}>Rotate token</Btn>
            </div>
            <TrafficSettings key={serverId} serverId={serverId} />
            <TrafficSummary key={serverId} kind="server" id={serverId} />
            {(sentinelMut.error || rotateToken.error || patchOps.error) && (
              <p className="text-sm text-error-500">
                {(sentinelMut.error || rotateToken.error || patchOps.error)?.message}
              </p>
            )}
            <button
              type="button"
              className="text-xs font-medium text-brand-600 dark:text-brand-400"
              onClick={() => setTab('sentinel-logs')}
            >
              View logs
            </button>
          </div>
        </TabPanel>
      )}

      {tab === 'sentinel-logs' && (
        <TabPanel>
          <div className="panel-card space-y-3 p-5">
            <h2 className="text-lg font-semibold tracking-tight text-gray-900 dark:text-white">Sentinel Logs</h2>
            <pre className="max-h-96 overflow-auto rounded-lg bg-gray-950 p-3 font-mono text-xs break-words whitespace-pre-wrap text-gray-200">
              {sentinelLogs.data?.logs || sentinelLogs.data?.error || 'No logs yet.'}
            </pre>
          </div>
        </TabPanel>
      )}

      {tab === 'cleanup' && (
        <TabPanel>
          <div className="panel-card space-y-4 p-5">
            <div className="grid gap-3 sm:grid-cols-2">
              <Input label="Cron frequency" value={cleanupFreq} onChange={setCleanupFreq} />
              <Input label="Disk threshold %" value={cleanupThreshold} onChange={setCleanupThreshold} />
            </div>
            <label className="flex items-center gap-3 text-sm">
              <input
                type="checkbox"
                checked={forceCleanup}
                onChange={(e) => setForceCleanup(e.target.checked)}
              />
              <span>
                <span className="font-medium text-gray-900 dark:text-white">Force cleanup</span>
                <span className="mt-0.5 block text-gray-500 dark:text-gray-400">
                  Ignore disk threshold and prune every run.
                </span>
              </span>
            </label>
            <div className="flex flex-wrap gap-2">
              <Btn
                primary
                onClick={() =>
                  patchOps.mutate({
                    docker_cleanup_frequency: cleanupFreq,
                    docker_cleanup_threshold: cleanupThreshold.trim() === '' || !Number.isFinite(Number(cleanupThreshold))
                      ? 80
                      : Number(cleanupThreshold),
                    force_docker_cleanup: forceCleanup,
                  })
                }
              >
                {patchOps.isPending ? 'Saving…' : 'Save schedule'}
              </Btn>
              <Btn onClick={() => runCleanup.mutate()}>
                {runCleanup.isPending ? 'Running…' : 'Run now'}
              </Btn>
            </div>
            {(patchOps.error || runCleanup.error) && (
              <p className="text-sm text-error-500">
                {(patchOps.error || runCleanup.error)?.message}
              </p>
            )}
            <div className="space-y-2">
              <h3 className="text-sm font-semibold text-gray-900 dark:text-white">History</h3>
              {(cleanupExecs.data?.executions || []).map((e) => (
                <div key={e.id} className="rounded-lg border border-gray-200 p-3 text-sm dark:border-gray-800">
                  <div className="flex justify-between gap-2">
                    <span className="font-medium capitalize text-gray-900 dark:text-white">{e.status}</span>
                    <span className="text-xs text-gray-500">{new Date(e.started_at).toLocaleString()}</span>
                  </div>
                  {e.message && (
                    <p className="mt-1 font-mono text-xs text-gray-500 dark:text-gray-400">{e.message}</p>
                  )}
                </div>
              ))}
              {!cleanupExecs.data?.executions?.length && (
                <p className="text-sm text-gray-500 dark:text-gray-400">No cleanup runs yet.</p>
              )}
            </div>
          </div>
        </TabPanel>
      )}

      {tab === 'proxy' && (
        <TabPanel>
          <div className="panel-card space-y-4 p-5">
            <div className="grid gap-3 sm:grid-cols-2">
              <Meta label="Type" value={s.proxy_type || 'traefik'} />
              <Meta label="Status" value={s.proxy_status || '—'} />
            </div>
            <div className="flex flex-wrap gap-2">
              {!(s.proxy_status || '').toLowerCase().includes('running') && (
                <Btn
                  primary
                  onClick={() => {
                    if (s.proxy_type === 'none' || startProxy.isPending) return
                    startProxy.mutate()
                  }}
                >
                  Start proxy
                </Btn>
              )}
              {(s.proxy_status || '').toLowerCase().includes('running') && (
                <Btn onClick={() => stopProxy.mutate()}>Stop proxy</Btn>
              )}
              <Btn onClick={() => setTab('proxy-logs')}>Proxy logs</Btn>
              <Btn onClick={() => setTab('proxy-dynamic')}>Dynamic configs</Btn>
            </div>
            {s.proxy_type === 'none' && (
              <p className="text-sm text-gray-500 dark:text-gray-400">
                Proxy is disabled for this server. Recreate with Traefik or Caddy to enable routing.
              </p>
            )}
            {(startProxy.error || stopProxy.error) && (
              <p className="text-sm text-error-500">
                {(startProxy.error || stopProxy.error)?.message}
              </p>
            )}
            <div className="border-t border-gray-200 pt-4 dark:border-gray-800">
              <h3 className="text-sm font-semibold text-gray-900 dark:text-white">Unknown host</h3>
              <p className="mt-1 text-sm text-gray-500 dark:text-gray-400">
                Traefik and Caddy can answer hostnames that do not match a resource. Leave the redirect empty to serve the maintenance page. Leave this off to keep the current proxy behavior.
              </p>
              <label className="mt-3 flex items-center gap-2 text-sm">
                <input type="checkbox" checked={catchallOn} onChange={(e) => setCatchallOn(e.target.checked)} />
                Enable catch-all
              </label>
              <div className="mt-3 grid gap-3 sm:grid-cols-2">
                <Input label="Redirect URL" value={catchallURL} onChange={setCatchallURL} />
                <label className="flex items-center gap-2 self-end text-sm">
                  <input
                    type="checkbox"
                    checked={catchallPermanent}
                    onChange={(e) => setCatchallPermanent(e.target.checked)}
                    disabled={!catchallURL.trim()}
                  />
                  Permanent redirect (301)
                </label>
              </div>
              <div className="mt-3">
              <Btn
                primary
                disabled={patchOps.isPending}
                onClick={() =>
                  patchOps.mutate({
                    proxy_catchall_enabled: catchallOn,
                    proxy_catchall_url: catchallURL.trim(),
                    proxy_catchall_permanent: catchallPermanent && Boolean(catchallURL.trim()),
                  })
                }
              >
                {patchOps.isPending ? 'Saving…' : 'Save catch-all'}
              </Btn>
              {patchOps.error && <p className="text-sm text-error-500">{patchOps.error.message}</p>}
              </div>
            </div>
            <div className="border-t border-gray-200 pt-4 dark:border-gray-800">
              <h3 className="text-sm font-semibold text-gray-900 dark:text-white">Transfer server</h3>
              <p className="mt-1 text-sm text-gray-500 dark:text-gray-400">
                Moves this server, its destinations, and the applications, services, and databases that run only on it. A project that also has resources on another server stays here; those resources are copied into a new project on the target team. Git sources, Docker registries, S3 backup targets, and GitHub runner configurations stay on this team. The SSH key is copied. Type MOVE to confirm. Metadata export still leaves the private key here. A secret bundle encrypts the key, environment variables, and database credentials with a passphrase for another Dockfin instance.
              </p>
              <div className="mt-3 flex flex-wrap items-center gap-2">
                <select
                  className="panel-field rounded-lg px-3 py-2 text-sm"
                  value={transferTeam}
                  onChange={(e) => setTransferTeam(e.target.value)}
                >
                  <option value="">Target team</option>
                  {(teams || []).map((t) => (
                    <option key={t.id} value={t.id}>
                      {t.name}
                    </option>
                  ))}
                </select>
                <label className="block text-sm">
                  <span className="sr-only">Type MOVE to confirm</span>
                  <input
                    className="panel-field w-28 rounded-lg px-3 py-2"
                    value={transferConfirm}
                    placeholder="MOVE"
                    onChange={(e) => setTransferConfirm(e.target.value)}
                  />
                </label>
                <Btn
                  disabled={transferConfirm !== 'MOVE' || !transferTeam}
                  onClick={() => {
                    setTransferError('')
                    setTransferMsg('')
                    void api.transferServer(serverId, transferTeam, 'MOVE').then((res) => {
                      const warnings = res.warnings || []
                      if (warnings.length) {
                        setTransferMsg(
                          `Moved ${res.applications} applications, ${res.services} services, and ${res.databases} databases. ${warnings.join(' ')}`,
                        )
                        return
                      }
                      void nav({ to: '/servers' })
                    }).catch((e: Error) => setTransferError(e.message))
                  }}
                >
                  Transfer
                </Btn>
                <Btn
                  onClick={() => {
                    setTransferError('')
                    void api.exportServer(serverId).then((bundle) => {
                      downloadText(`server-${serverId}.json`, JSON.stringify(bundle, null, 2), 'application/json')
                    }).catch((e: Error) => setTransferError(e.message))
                  }}
                >
                  Export metadata
                </Btn>
              </div>
              {transferError ? <p className="mt-2 text-sm text-error-500">{transferError}</p> : null}
              {transferMsg ? <p className="mt-2 text-sm text-gray-600 dark:text-gray-300">{transferMsg}</p> : null}
              <div className="mt-4 flex flex-wrap items-end gap-2">
                <label className="block text-sm">
                  <span className="mb-1 block text-gray-500 dark:text-gray-400">Bundle passphrase</span>
                  <input
                    type="password"
                    autoComplete="new-password"
                    value={bundlePass}
                    onChange={(e) => setBundlePass(e.target.value)}
                    className="panel-field w-64 rounded-lg px-3 py-2"
                  />
                </label>
                <Btn
                  onClick={() => {
                    setBundleError('')
                    void api.exportBundle(serverId, bundlePass).then((res) => {
                      downloadText(`dockfin-bundle-${serverId}.json`, res.bundle, 'application/json')
                    }).catch((e: Error) => setBundleError(e.message))
                  }}
                >
                  Export secret bundle
                </Btn>
                {bundleError ? <p className="text-sm text-error-500">{bundleError}</p> : null}
              </div>
            </div>
          </div>
        </TabPanel>
      )}

      {tab === 'health' && <ServerHealthPanel serverId={serverId} diskNotify={diskNotify} setDiskNotify={setDiskNotify} />}

      {tab === 'proxy-dynamic' && (
        <TabPanel>
          <div className="panel-card space-y-4 p-5">
            <h2 className="text-lg font-semibold tracking-tight text-gray-900 dark:text-white">
              Dynamic Configurations
            </h2>
              <div className="space-y-2">
                {(proxyDynamic.data?.configurations || []).map((c) => (
                  <div
                    key={c.id}
                    className="flex items-start justify-between gap-2 rounded-lg border border-gray-200 p-3 dark:border-gray-800"
                  >
                    <div className="min-w-0 flex-1">
                      <div className="font-mono text-xs text-gray-900 dark:text-white">{c.name}</div>
                      <pre className="mt-1 max-h-24 overflow-auto text-xs text-gray-500">{c.value || '(empty)'}</pre>
                    </div>
                    <button
                      type="button"
                      className="text-xs text-error-500"
                      onClick={() => deleteProxyCfg.mutate(c.id)}
                    >
                      Delete
                    </button>
                  </div>
                ))}
              </div>
              <div className="mt-3 space-y-2">
                <Input label="Filename" value={proxyCfgName} onChange={setProxyCfgName} />
                <label className="block text-sm">
                  <span className="mb-1 block text-gray-500 dark:text-gray-400">YAML value</span>
                  <textarea
                    value={proxyCfgValue}
                    onChange={(e) => setProxyCfgValue(e.target.value)}
                    rows={5}
                    className="w-full panel-field rounded-lg px-3 py-2 font-mono text-xs"
                  />
                </label>
                <Btn primary onClick={() => saveProxyCfg.mutate()}>
                  {saveProxyCfg.isPending ? 'Saving…' : 'Save config'}
                </Btn>
                {saveProxyCfg.error && (
                  <p className="text-sm text-error-500">{saveProxyCfg.error.message}</p>
                )}
              </div>
          </div>
        </TabPanel>
      )}

      {tab === 'proxy-logs' && (
        <TabPanel>
          <div className="panel-card space-y-3 p-5">
            <div className="flex items-center justify-between gap-3">
              <h2 className="text-lg font-semibold tracking-tight text-gray-900 dark:text-white">Proxy Logs</h2>
              <Btn onClick={() => void proxyLogs.refetch()}>Refresh</Btn>
            </div>
            <pre className="max-h-96 overflow-auto rounded-lg bg-gray-950 p-3 font-mono text-xs break-words whitespace-pre-wrap text-gray-200">
              {proxyLogs.data?.logs || proxyLogs.data?.error || 'No logs.'}
            </pre>
          </div>
        </TabPanel>
      )}

      {tab === 'destinations' && (
        <TabPanel>
          <div className="grid gap-3 sm:grid-cols-2">
            {serverDests.map((d) => (
              <div key={d.id} className="panel-card p-4">
                <div className="font-medium text-gray-900 dark:text-white">{d.name}</div>
                <div className="mt-1 font-mono text-xs text-gray-500 dark:text-gray-400">
                  {d.kind || 'standalone'} · {d.network}
                </div>
              </div>
            ))}
            {!serverDests.length && (
              <div className="panel-card col-span-full p-8 text-center text-sm text-gray-500 dark:text-gray-400">
                No destinations on this server yet.
              </div>
            )}
          </div>
          <form
            className="panel-card mt-4 space-y-3 p-5"
            onSubmit={(e) => {
              e.preventDefault()
              createDest.mutate()
            }}
          >
            <h2 className="text-sm font-semibold text-gray-900 dark:text-white">Add destination</h2>
            <div className="grid gap-3 sm:grid-cols-3">
              <Input label="Name" value={destName} onChange={setDestName} />
              <label className="block text-sm">
                <span className="mb-1 block text-gray-500 dark:text-gray-400">Kind</span>
                <select
                  value={destKind}
                  onChange={(e) => setDestKind(e.target.value)}
                  className="w-full panel-field rounded-lg px-3 py-2"
                >
                  <option value="standalone">Standalone</option>
                  <option value="swarm">Swarm</option>
                </select>
              </label>
              <Input label="Network" value={destNetwork} onChange={setDestNetwork} required={false} />
            </div>
            {createDest.error && <p className="text-sm text-error-500">{createDest.error.message}</p>}
            <Btn primary type="submit">
              {createDest.isPending ? 'Creating…' : 'Create destination'}
            </Btn>
          </form>
        </TabPanel>
      )}

      {(tab === 'tunnel' || tab === 'drains' || tab === 'ca' || tab === 'terminal-access' || tab === 'patches') && (
        <TabPanel>
          <ServerEdgePanel key={tab} serverId={serverId} section={tab} />
        </TabPanel>
      )}

      {tab === 'private-key' && (
        <TabPanel>
          <div className="panel-card space-y-3 p-5">
            <h2 className="text-lg font-semibold tracking-tight text-gray-900 dark:text-white">Private Key</h2>
            <div className="grid gap-3 sm:grid-cols-2">
              <Meta label="Key" value={attachedKey?.name || (s.private_key_id ? 'Attached' : 'None')} />
              <Meta label="Host key" value={s.host_key_type || '—'} />
            </div>
            {s.host_key_fingerprint && (
              <p className="break-all font-mono text-xs text-gray-500 dark:text-gray-400">{s.host_key_fingerprint}</p>
            )}
            <Link
              to="/security"
              search={{ tab: 'private-keys' }}
              className="inline-flex h-8 items-center rounded-md border border-gray-200 px-2.5 text-xs font-medium hover:bg-gray-50 dark:border-gray-700 dark:hover:bg-white/5"
            >
              Manage keys
            </Link>
          </div>
        </TabPanel>
      )}

      {tab === 'swarm' && (
        <TabPanel>
          <div className="panel-card space-y-4 p-5">
            <h2 className="text-lg font-semibold tracking-tight text-gray-900 dark:text-white">Swarm</h2>
            <label className="flex items-center gap-3 text-sm">
              <input
                type="checkbox"
                checked={Boolean(s.is_swarm_manager)}
                onChange={(e) => patchSettings.mutate({ is_swarm_manager: e.target.checked })}
              />
              <span className="font-medium text-gray-900 dark:text-white">Swarm manager</span>
            </label>
            <div className="space-y-2">
              {serverDests
                .filter((d) => d.kind === 'swarm')
                .map((d) => (
                  <div key={d.id} className="rounded-lg border border-gray-200 p-3 text-sm dark:border-gray-800">
                    <div className="font-medium text-gray-900 dark:text-white">{d.name}</div>
                    <div className="font-mono text-xs text-gray-500">{d.network}</div>
                  </div>
                ))}
              {!serverDests.some((d) => d.kind === 'swarm') && (
                <p className="text-sm text-gray-500 dark:text-gray-400">No swarm destinations on this server.</p>
              )}
            </div>
            {patchSettings.error && <p className="text-sm text-error-500">{patchSettings.error.message}</p>}
          </div>
        </TabPanel>
      )}

      {tab === 'resources' && (
        <TabPanel>
          <div className="space-y-2">
            <h2 className="text-lg font-semibold tracking-tight text-gray-900 dark:text-white">Resources</h2>
            {[
              ...(apps.data?.applications || [])
                .filter((a) => onServer(a.destination_id))
                .map((a) => ({ id: a.id, name: a.name, kind: 'Application', status: a.status, to: '/applications/$appId' as const, param: 'appId' })),
              ...(databases.data?.databases || [])
                .filter((d) => onServer(d.destination_id))
                .map((d) => ({ id: d.id, name: d.name, kind: 'Database', status: d.status, to: '/databases/$dbId' as const, param: 'dbId' })),
              ...(services.data?.services || [])
                .filter((svc) => onServer(svc.destination_id, svc.server_id))
                .map((svc) => ({ id: svc.id, name: svc.name, kind: 'Service', status: svc.status, to: '/services/$svcId' as const, param: 'svcId' })),
            ].map((row) => (
              <Link
                key={row.id}
                to={row.to}
                params={{ [row.param]: row.id } as never}
                className="panel-card flex items-center justify-between gap-3 p-4"
              >
                <span className="min-w-0">
                  <span className="block truncate font-medium text-gray-900 dark:text-white">{row.name}</span>
                  <span className="text-xs text-gray-500">{row.kind}</span>
                </span>
                <span className="text-xs capitalize text-gray-500">{row.status}</span>
              </Link>
            ))}
            {resourcesLoading && (
              <p className="text-sm text-gray-500">Loading resources…</p>
            )}
            {destinations.error && (
              <p className="text-sm text-error-500">{destinations.error.message}</p>
            )}
            {!resourcesLoading &&
              !destinations.error &&
              !(apps.data?.applications || []).some((a) => onServer(a.destination_id)) &&
              !(databases.data?.databases || []).some((d) => onServer(d.destination_id)) &&
              !(services.data?.services || []).some((svc) => onServer(svc.destination_id, svc.server_id)) && (
                <div className="panel-card p-8 text-center text-sm text-gray-500">No resources on this server.</div>
              )}
          </div>
        </TabPanel>
      )}

      {tab === 'images' && (
        <TabPanel>
          <div className="panel-card overflow-hidden">
            <div className="border-b border-gray-200 px-4 py-3 dark:border-gray-800">
              <h2 className="text-lg font-semibold tracking-tight text-gray-900 dark:text-white">Images</h2>
            </div>
            <div className="overflow-x-auto" tabIndex={0} aria-label="Images">
              <table className="w-full min-w-[36rem] text-left text-sm">
                <thead className="text-xs text-gray-500">
                  <tr>
                    <th className="px-4 py-2 font-medium">Repository</th>
                    <th className="px-4 py-2 font-medium">Tag</th>
                    <th className="px-4 py-2 font-medium">Size</th>
                    <th className="px-4 py-2 font-medium">Created</th>
                  </tr>
                </thead>
                <tbody>
                  {(hostImages.data?.images || []).map((img) => (
                    <tr key={`${img.id}-${img.repository}-${img.tag}`} className="border-t border-gray-100 dark:border-gray-800">
                      <td className="max-w-0 px-4 py-2">
                        <span className="block truncate font-mono text-xs" title={img.repository}>{img.repository}</span>
                      </td>
                      <td className="px-4 py-2 font-mono text-xs">{img.tag}</td>
                      <td className="px-4 py-2 text-xs text-gray-500">{img.size}</td>
                      <td className="px-4 py-2 text-xs text-gray-500">{img.created}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
            {hostImages.isLoading && <p className="px-4 py-6 text-sm text-gray-500">Loading images…</p>}
            {hostImages.error && <p className="px-4 py-4 text-sm text-error-500">{hostImages.error.message}</p>}
            {!hostImages.isLoading && !hostImages.error && !hostImages.data?.images?.length && (
              <p className="px-4 py-6 text-sm text-gray-500">No images on this server.</p>
            )}
            {hostImages.data?.truncated && (
              <p className="px-4 py-3 text-xs text-gray-500">Showing the first 500 images.</p>
            )}
          </div>
        </TabPanel>
      )}

      {tab === 'registries' && (
        <TabPanel>
          <div className="space-y-3">
            <div className="flex items-center justify-between gap-3">
              <h2 className="text-lg font-semibold tracking-tight text-gray-900 dark:text-white">Registries</h2>
              <Link to="/settings" className="text-xs font-medium text-brand-600 dark:text-brand-400">
                Manage
              </Link>
            </div>
            {(registries.data?.docker_registries || []).map((r) => (
              <div key={r.id} className="panel-card p-4">
                <div className="font-medium text-gray-900 dark:text-white">{r.name}</div>
                <div className="mt-1 truncate font-mono text-xs text-gray-500">{r.url}</div>
              </div>
            ))}
            {!registries.data?.docker_registries?.length && !registries.isLoading && (
              <div className="panel-card p-8 text-center text-sm text-gray-500">No registries yet.</div>
            )}
          </div>
        </TabPanel>
      )}

      {tab === 'advanced' && (
        <TabPanel>
          <div className="panel-card space-y-4 p-5">
            <div className="flex items-center justify-between gap-3 border-b border-gray-200 pb-4 dark:border-gray-800">
              <div>
                <h3 className="text-sm font-medium text-gray-900 dark:text-white">Shared variables</h3>
                <p className="mt-0.5 text-sm text-gray-500 dark:text-gray-400">
                  Variables shared across resources deployed on this server.
                </p>
              </div>
              <Link
                to="/shared-variables"
                search={{ scope: 'server', server_id: serverId }}
                className="inline-flex h-8 items-center rounded-md border border-gray-200 px-2.5 text-xs font-medium hover:bg-gray-50 dark:border-gray-700 dark:hover:bg-white/5"
              >
                Manage →
              </Link>
            </div>
            <label className="flex items-center gap-3 text-sm">
              <input
                type="checkbox"
                checked={Boolean(s.is_build_server)}
                onChange={(e) => patchSettings.mutate({ is_build_server: e.target.checked })}
              />
              <span>
                <span className="font-medium text-gray-900 dark:text-white">Build server</span>
                <span className="mt-0.5 block text-gray-500 dark:text-gray-400">
                  Use this host to build images, then transfer to deploy servers.
                </span>
              </span>
            </label>
            <label className="flex items-center gap-3 text-sm">
              <input
                type="checkbox"
                checked={Boolean(s.is_swarm_manager)}
                onChange={(e) => patchSettings.mutate({ is_swarm_manager: e.target.checked })}
              />
              <span>
                <span className="font-medium text-gray-900 dark:text-white">Swarm manager</span>
                <span className="mt-0.5 block text-gray-500 dark:text-gray-400">
                  Mark this node as a Docker Swarm manager for swarm destinations.
                </span>
              </span>
            </label>
            <label className="block text-sm">
              <span className="mb-1 block text-gray-500 dark:text-gray-400">SSH jump host (bastion)</span>
              <select
                className="panel-field h-9 w-full max-w-md rounded-md px-2 text-sm"
                value={jumpHostId}
                onChange={(e) => {
                  const v = e.target.value
                  setJumpHostId(v)
                  patchSettings.mutate({ jump_host_id: v || null })
                }}
              >
                <option value="">None (direct SSH)</option>
                {(allServers.data?.servers || [])
                  .filter((x) => x.id !== serverId)
                  .map((x) => (
                    <option key={x.id} value={x.id}>
                      {x.name} ({x.ip})
                    </option>
                  ))}
              </select>
              <span className="mt-1 block text-xs text-gray-500">
                Dockfin SSHs to the jump host first, then to this server. Skip if this host is reachable directly.
              </span>
            </label>
            <div className="border-t border-gray-200 pt-4 dark:border-gray-800">
              <h3 className="text-sm font-semibold text-gray-900 dark:text-white">Free domains</h3>
              <p className="mt-1 text-sm text-gray-500 dark:text-gray-400">
                Auto-generated hostnames use your wildcard domain, or free{' '}
                <code className="text-xs">
                  {'*.' +
                    (publicIP || (s.ip !== '127.0.0.1' && s.ip !== 'localhost' ? s.ip : 'PUBLIC_IP')) +
                    '.' +
                    (magicDomain || 'sslip.io')}
                </code>
                . Never use 127.0.0.1 — browsers would open localhost on the visitor&apos;s PC.
              </p>
              <div className="mt-3 grid gap-3 sm:grid-cols-2">
                <label className="block text-sm sm:col-span-2">
                  <span className="mb-1 block text-gray-500 dark:text-gray-400">
                    Public IP (for sslip.io / nip.io)
                  </span>
                  <input
                    value={publicIP}
                    onChange={(e) => setPublicIP(e.target.value)}
                    placeholder={s.ip === '127.0.0.1' ? 'e.g. 178.18.243.148' : s.ip}
                    className="w-full panel-field rounded-lg px-3 py-2"
                  />
                  <span className="mt-1 block text-xs text-gray-500 dark:text-gray-400">
                    SSH can stay on 127.0.0.1 for local servers. Run Validate to auto-detect, or set
                    the VPS public IP here.
                  </span>
                </label>
                <label className="block text-sm">
                  <span className="mb-1 block text-gray-500 dark:text-gray-400">Wildcard domain</span>
                  <input
                    value={wildcardDomain}
                    onChange={(e) => setWildcardDomain(e.target.value)}
                    placeholder="apps.example.com"
                    className="w-full panel-field rounded-lg px-3 py-2"
                  />
                </label>
                <label className="block text-sm">
                  <span className="mb-1 block text-gray-500 dark:text-gray-400">Magic DNS provider</span>
                  <select
                    value={magicDomain}
                    onChange={(e) => setMagicDomain(e.target.value)}
                    className="w-full panel-field rounded-lg px-3 py-2"
                  >
                    <option value="sslip.io">sslip.io</option>
                    <option value="nip.io">nip.io</option>
                  </select>
                </label>
              </div>
              <button
                type="button"
                className="mt-3 inline-flex h-8 items-center rounded-md bg-brand-600 px-2.5 text-xs font-medium text-white hover:bg-brand-500"
                onClick={() =>
                  patchSettings.mutate({
                    wildcard_domain: wildcardDomain,
                    magic_domain: magicDomain,
                    public_ip: publicIP,
                  })
                }
              >
                {patchSettings.isPending ? 'Saving…' : 'Save domain settings'}
              </button>
            </div>
            {patchSettings.error && (
              <p className="text-sm text-error-500">{patchSettings.error.message}</p>
            )}
          </div>
        </TabPanel>
      )}

      {tab === 'terminal' && (
        <TabPanel>
          <ServerTerminal serverId={serverId} />
        </TabPanel>
      )}

      {tab === 'danger' && (
        <TabPanel>
          <div className="panel-card space-y-4 border-error-200 p-5 dark:border-error-500/30">
            <h2 className="text-sm font-semibold text-error-500">Danger zone</h2>
            <p className="text-sm text-gray-500 dark:text-gray-400">
              Remove this server from Dockfin. Containers on the host are not deleted.
            </p>
            <button
              type="button"
              className="inline-flex h-8 items-center rounded-md border border-error-500 px-2.5 text-xs font-medium text-error-500 hover:bg-error-500/10"
              onClick={() => {
                if (confirm('Delete this server from Dockfin?')) remove.mutate()
              }}
            >
              Delete server
            </button>
            {remove.error && <p className="text-sm text-error-500">{remove.error.message}</p>}
          </div>
        </TabPanel>
      )}
      </div>
    </div>
  )
}
