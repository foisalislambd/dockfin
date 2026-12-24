import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { api, type AlertRule, type AlertRuleBody } from '../lib/api'
import { useToast } from './Toast'
import { useConfirm } from './ConfirmDialog'
import { Btn } from './ui/Button'
import { Input } from './ui/Input'
import { Modal } from './ui/Modal'

export const ALERT_CHANNELS = [
  'email', 'discord', 'telegram', 'slack', 'pushover', 'webhook', 'gotify', 'ntfy',
] as const

const KIND_LABEL: Record<AlertRule['kind'], string> = {
  cpu: 'CPU usage',
  memory: 'Memory usage',
  container_down: 'Container down',
  container_unhealthy: 'Container unhealthy',
}

const fieldClass =
  'panel-field w-full rounded-lg px-3 py-2 outline-none focus:border-brand-400 focus:ring-2 focus:ring-brand-500/20'

function ruleSummary(rule: AlertRule): string {
  const base =
    rule.kind === 'cpu' || rule.kind === 'memory'
      ? `${KIND_LABEL[rule.kind]} ≥ ${rule.threshold_percent ?? '?'}%`
      : KIND_LABEL[rule.kind]
  const scope = rule.server_id
    ? 'one server'
    : rule.resource_id
      ? `one ${rule.resource_type}`
      : rule.kind === 'cpu' || rule.kind === 'memory'
        ? 'all servers'
        : 'all resources'
  const channels = rule.channels.length ? rule.channels.join(', ') : 'all enabled channels'
  return `${base} · ${scope} · → ${channels} · cooldown ${rule.cooldown_minutes}m`
}

/** Alert rules + notification delivery history (Notifications page). */
export function AlertsPanel() {
  const qc = useQueryClient()
  const toast = useToast()
  const confirm = useConfirm()
  const rules = useQuery({ queryKey: ['alert-rules'], queryFn: api.alertRules })
  const deliveries = useQuery({
    queryKey: ['notification-deliveries'],
    queryFn: () => api.notificationDeliveries(50),
  })
  const [editing, setEditing] = useState<AlertRule | 'new' | null>(null)

  const remove = useMutation({
    mutationFn: (id: string) => api.deleteAlertRule(id),
    onSuccess: () => {
      toast.success('Alert rule deleted.')
      void qc.invalidateQueries({ queryKey: ['alert-rules'] })
    },
    onError: (e: Error) => toast.error(e.message),
  })

  return (
    <div className="space-y-4">
      <div className="panel-card p-5">
        <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
          <div>
            <h2 className="text-sm font-semibold text-gray-900 dark:text-white">Alert rules</h2>
            <p className="mt-0.5 text-xs text-gray-500 dark:text-gray-400">
              CPU/memory thresholds use sentinel metrics; container rules watch resource status.
              Rules route to the channels you pick (empty = every enabled channel).
            </p>
          </div>
          <Btn primary type="button" onClick={() => setEditing('new')}>
            New rule
          </Btn>
        </div>
        {rules.isError ? (
          <p className="text-sm text-error-500" role="alert">
            Could not load alert rules. {rules.error.message}
          </p>
        ) : (rules.data?.alert_rules.length ?? 0) === 0 ? (
          <p className="text-sm text-gray-500 dark:text-gray-400">
            No alert rules yet. Add one to get notified before a server runs hot or a container
            goes down.
          </p>
        ) : (
          <ul className="divide-y divide-gray-100 dark:divide-gray-800">
            {(rules.data?.alert_rules || []).map((rule) => (
              <li key={rule.id} className="flex flex-wrap items-center gap-3 py-3">
                <span
                  className={`h-2 w-2 shrink-0 rounded-full ${
                    !rule.enabled
                      ? 'bg-gray-300 dark:bg-gray-600'
                      : rule.firing
                        ? 'bg-error-500'
                        : 'bg-success-500'
                  }`}
                  title={!rule.enabled ? 'Disabled' : rule.firing ? 'Firing' : 'OK'}
                />
                <div className="min-w-0 flex-1">
                  <p className="truncate text-sm font-medium text-gray-900 dark:text-white">
                    {rule.name}
                    {rule.firing && rule.enabled ? (
                      <span className="ml-2 rounded bg-error-500/15 px-1.5 py-0.5 text-[10px] font-medium text-error-500">
                        FIRING
                      </span>
                    ) : null}
                  </p>
                  <p className="truncate text-xs text-gray-500 dark:text-gray-400">
                    {ruleSummary(rule)}
                  </p>
                </div>
                <Btn type="button" onClick={() => setEditing(rule)}>
                  Edit
                </Btn>
                <Btn
                  type="button"
                  disabled={remove.isPending}
                  onClick={() =>
                    void confirm({
                      title: 'Delete alert rule',
                      message: `Delete "${rule.name}"? This cannot be undone.`,
                      confirmLabel: 'Delete',
                      danger: true,
                    }).then((ok) => {
                      if (ok) remove.mutate(rule.id)
                    })
                  }
                >
                  Delete
                </Btn>
              </li>
            ))}
          </ul>
        )}
      </div>

      <div className="panel-card p-5">
        <h2 className="mb-3 text-sm font-semibold text-gray-900 dark:text-white">
          Delivery history
        </h2>
        {deliveries.isError ? (
          <p className="text-sm text-error-500" role="alert">
            Could not load delivery history. {deliveries.error.message}
          </p>
        ) : (deliveries.data?.deliveries.length ?? 0) === 0 ? (
          <p className="text-sm text-gray-500 dark:text-gray-400">
            No notifications sent yet. Attempts (sent and failed) will appear here.
          </p>
        ) : (
          <div className="overflow-x-auto" tabIndex={0} aria-label="Notification delivery history">
            <table className="w-full min-w-[36rem] text-left text-[13px]">
              <thead className="text-[11px] font-medium tracking-wide text-gray-500 uppercase">
                <tr className="border-b border-gray-200 dark:border-gray-800">
                  <th className="py-2 pr-3">When</th>
                  <th className="py-2 pr-3">Channel</th>
                  <th className="py-2 pr-3">Event</th>
                  <th className="py-2 pr-3">Title</th>
                  <th className="py-2">Status</th>
                </tr>
              </thead>
              <tbody>
                {(deliveries.data?.deliveries || []).map((d) => (
                  <tr key={d.id} className="border-t border-gray-100 dark:border-white/8">
                    <td className="py-2 pr-3 whitespace-nowrap text-gray-500 dark:text-gray-400">
                      {new Date(d.created_at).toLocaleString()}
                    </td>
                    <td className="py-2 pr-3 capitalize">{d.channel}</td>
                    <td className="py-2 pr-3 font-mono text-xs">{d.event_type}</td>
                    <td className="max-w-[16rem] truncate py-2 pr-3" title={d.title}>
                      {d.title}
                    </td>
                    <td className="py-2">
                      {d.status === 'sent' ? (
                        <span className="text-success-600 dark:text-success-400">Sent</span>
                      ) : (
                        <span className="text-error-500" title={d.error || ''}>
                          Failed{d.error ? `: ${d.error}` : ''}
                        </span>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </div>

      {editing ? (
        <AlertRuleModal
          rule={editing === 'new' ? null : editing}
          onClose={() => setEditing(null)}
          onSaved={() => {
            setEditing(null)
            void qc.invalidateQueries({ queryKey: ['alert-rules'] })
          }}
        />
      ) : null}
    </div>
  )
}

function AlertRuleModal({
  rule,
  onClose,
  onSaved,
}: {
  rule: AlertRule | null
  onClose: () => void
  onSaved: () => void
}) {
  const toast = useToast()
  const servers = useQuery({ queryKey: ['servers'], queryFn: api.servers })
  const apps = useQuery({ queryKey: ['applications'], queryFn: () => api.applications() })
  const dbs = useQuery({ queryKey: ['databases'], queryFn: () => api.databases() })
  const svcs = useQuery({ queryKey: ['services'], queryFn: () => api.services() })

  const [name, setName] = useState(rule?.name || '')
  const [kind, setKind] = useState<AlertRule['kind']>(rule?.kind || 'cpu')
  const [threshold, setThreshold] = useState(String(rule?.threshold_percent ?? 90))
  const [serverId, setServerId] = useState(rule?.server_id || '')
  const [resource, setResource] = useState(
    rule?.resource_id ? `${rule.resource_type}:${rule.resource_id}` : '',
  )
  const [channels, setChannels] = useState<string[]>(rule?.channels || [])
  const [enabled, setEnabled] = useState(rule?.enabled ?? true)
  const [cooldown, setCooldown] = useState(String(rule?.cooldown_minutes ?? 60))
  const [error, setError] = useState('')

  const isThreshold = kind === 'cpu' || kind === 'memory'

  const save = useMutation({
    mutationFn: () => {
      const cd = Number(cooldown)
      if (!Number.isInteger(cd) || cd < 1 || cd > 10080) {
        throw new Error('Cooldown must be a whole number of minutes from 1 to 10080.')
      }
      if (isThreshold) {
        const th = Number(threshold)
        if (!Number.isFinite(th) || th < 1 || th > 100) {
          throw new Error('Threshold must be a number from 1 to 100.')
        }
      }
      const [resourceType, resourceId] = resource ? resource.split(':') : ['', '']
      const body: AlertRuleBody = {
        name: name.trim(),
        kind,
        threshold_percent: isThreshold ? Number(threshold) : undefined,
        server_id: isThreshold && serverId ? serverId : undefined,
        resource_type: !isThreshold && resourceId ? resourceType : undefined,
        resource_id: !isThreshold && resourceId ? resourceId : undefined,
        channels,
        enabled,
        cooldown_minutes: cd,
      }
      return rule ? api.updateAlertRule(rule.id, body) : api.createAlertRule(body)
    },
    onSuccess: () => {
      toast.success('Alert rule saved.')
      onSaved()
    },
    onError: (e: Error) => setError(e.message),
  })

  const toggleChannel = (ch: string) =>
    setChannels((prev) => (prev.includes(ch) ? prev.filter((c) => c !== ch) : [...prev, ch]))

  return (
    <Modal title={rule ? 'Edit alert rule' : 'New alert rule'} onClose={onClose} wide>
      <form
        className="space-y-3"
        onSubmit={(e) => {
          e.preventDefault()
          save.mutate()
        }}
      >
        <Input label="Name" value={name} onChange={setName} />
        <label className="block text-sm">
          <span className="mb-1 block text-gray-500 dark:text-gray-400">Condition</span>
          <select
            value={kind}
            onChange={(e) => setKind(e.target.value as AlertRule['kind'])}
            className={fieldClass}
          >
            {(Object.keys(KIND_LABEL) as AlertRule['kind'][]).map((k) => (
              <option key={k} value={k}>
                {KIND_LABEL[k]}
              </option>
            ))}
          </select>
        </label>
        {isThreshold ? (
          <div className="grid gap-3 sm:grid-cols-2">
            <Input
              label="Threshold %"
              value={threshold}
              onChange={setThreshold}
            />
            <label className="block text-sm">
              <span className="mb-1 block text-gray-500 dark:text-gray-400">Server</span>
              <select
                value={serverId}
                onChange={(e) => setServerId(e.target.value)}
                className={fieldClass}
              >
                <option value="">All servers</option>
                {(servers.data?.servers || []).map((s) => (
                  <option key={s.id} value={s.id}>
                    {s.name}
                  </option>
                ))}
              </select>
            </label>
          </div>
        ) : (
          <label className="block text-sm">
            <span className="mb-1 block text-gray-500 dark:text-gray-400">Resource</span>
            <select
              value={resource}
              onChange={(e) => setResource(e.target.value)}
              className={fieldClass}
            >
              <option value="">All applications, databases and services</option>
              {(apps.data?.applications || []).map((a) => (
                <option key={a.id} value={`application:${a.id}`}>
                  Application · {a.name}
                </option>
              ))}
              {(dbs.data?.databases || []).map((d) => (
                <option key={d.id} value={`database:${d.id}`}>
                  Database · {d.name}
                </option>
              ))}
              {(svcs.data?.services || []).map((s) => (
                <option key={s.id} value={`service:${s.id}`}>
                  Service · {s.name}
                </option>
              ))}
            </select>
          </label>
        )}
        <fieldset>
          <legend className="mb-1 text-sm text-gray-500 dark:text-gray-400">
            Send to channels (none selected = all enabled)
          </legend>
          <div className="flex flex-wrap gap-x-4 gap-y-1">
            {ALERT_CHANNELS.map((ch) => (
              <label key={ch} className="flex items-center gap-1.5 text-sm capitalize">
                <input
                  type="checkbox"
                  checked={channels.includes(ch)}
                  onChange={() => toggleChannel(ch)}
                />
                {ch}
              </label>
            ))}
          </div>
        </fieldset>
        <div className="grid gap-3 sm:grid-cols-2">
          <Input label="Cooldown minutes" value={cooldown} onChange={setCooldown} />
          <label className="flex items-end gap-2 pb-2 text-sm">
            <input
              type="checkbox"
              checked={enabled}
              onChange={(e) => setEnabled(e.target.checked)}
            />
            Enabled
          </label>
        </div>
        {error ? (
          <p className="text-sm text-error-500" role="alert">
            {error}
          </p>
        ) : null}
        <Btn primary type="submit" disabled={save.isPending || !name.trim()}>
          {save.isPending ? 'Saving…' : 'Save rule'}
        </Btn>
      </form>
    </Modal>
  )
}
