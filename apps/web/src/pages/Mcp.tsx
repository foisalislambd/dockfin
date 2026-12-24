import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Copy, Search } from 'lucide-react'
import { useMemo, useState } from 'react'
import { useConfirm } from '../components/ConfirmDialog'
import { MaskedSecret } from '../components/SecretValue'
import { StepUpPrompt } from '../components/StepUpPrompt'
import { useToast } from '../components/Toast'
import { Btn } from '../components/ui/Button'
import { Header } from '../components/ui/Header'
import { Input } from '../components/ui/Input'
import { TableSkeleton } from '../components/ui/Skeleton'
import { api, type McpScope, type McpToken } from '../lib/api'
import { useAuth } from '../lib/auth'

const SCOPES: { id: McpScope; label: string; help: string }[] = [
  { id: 'read', label: 'Read', help: 'View projects, apps, servers and status. No changes.' },
  { id: 'write', label: 'Write', help: 'Create and edit resources and settings.' },
  { id: 'deploy', label: 'Deploy', help: 'Trigger deployments and restarts.' },
  { id: 'destructive', label: 'Destructive', help: 'Delete resources and their data.' },
  { id: 'admin', label: 'Admin', help: 'Full instance control, including users and settings.' },
]

const EXPIRY_OPTIONS: { days: number | null; label: string }[] = [
  { days: null, label: 'Never' },
  { days: 7, label: '7 days' },
  { days: 30, label: '30 days' },
  { days: 90, label: '90 days' },
  { days: 365, label: '365 days' },
]

function scopeLabel(scope: string) {
  return SCOPES.find((s) => s.id === scope)?.label ?? scope
}

function ScopeBadge({ scope }: { scope: string }) {
  const tone =
    scope === 'destructive' || scope === 'admin'
      ? 'border-error-500/30 bg-error-500/10 text-error-600 dark:text-error-400'
      : scope === 'write' || scope === 'deploy'
        ? 'border-amber-400/40 bg-amber-500/10 text-amber-700 dark:text-amber-300'
        : 'border-gray-200 bg-gray-50 text-gray-600 dark:border-gray-700 dark:bg-white/5 dark:text-gray-300'
  return (
    <span className={`inline-flex rounded-md border px-1.5 py-0.5 text-xs font-medium ${tone}`}>
      {scopeLabel(scope)}
    </span>
  )
}

function fmtDate(value?: string | null) {
  if (!value) return 'Never'
  const d = new Date(value)
  return Number.isNaN(d.getTime()) ? value : d.toLocaleDateString()
}

function fmtDateTime(value?: string | null) {
  if (!value) return '—'
  const d = new Date(value)
  return Number.isNaN(d.getTime()) ? value : d.toLocaleString()
}

function tokenStatus(t: McpToken): 'Active' | 'Revoked' | 'Expired' {
  if (t.revoked_at) return 'Revoked'
  if (t.expires_at && new Date(t.expires_at).getTime() <= Date.now()) return 'Expired'
  return 'Active'
}

function CopyButton({ text, label }: { text: string; label: string }) {
  const toast = useToast()
  return (
    <button
      type="button"
      aria-label={label}
      title={label}
      className="inline-flex h-8 shrink-0 items-center gap-1.5 rounded-lg border border-gray-200 bg-white px-2.5 text-xs font-medium text-gray-700 hover:bg-gray-50 dark:border-gray-700 dark:bg-transparent dark:text-gray-200 dark:hover:bg-white/5"
      onClick={() => {
        void navigator.clipboard.writeText(text).then(
          () => toast.success('Copied'),
          () => toast.error('Copy failed — select the text and copy it manually.'),
        )
      }}
    >
      <Copy className="h-3.5 w-3.5" aria-hidden />
      Copy
    </button>
  )
}

function Snippet({ title, code, displayCode }: { title: string; code: string; displayCode?: string }) {
  return (
    <div>
      <div className="mb-1.5 flex items-center justify-between gap-2">
        <p className="text-xs font-medium text-gray-700 dark:text-gray-300">{title}</p>
        <CopyButton text={code} label={`Copy ${title} config`} />
      </div>
      <pre className="overflow-x-auto rounded-lg border border-gray-200 bg-gray-50 p-3 font-mono text-xs break-all whitespace-pre-wrap text-gray-800 dark:border-gray-700 dark:bg-gray-950 dark:text-gray-100">
        {displayCode ?? code}
      </pre>
    </div>
  )
}

export function McpPage() {
  const qc = useQueryClient()
  const toast = useToast()
  const confirm = useConfirm()
  const { isInstanceAdmin, team } = useAuth()
  const isTeamAdmin = team?.role === 'owner' || team?.role === 'admin'
  const endpoint = `${window.location.origin}/mcp`

  const tokens = useQuery({ queryKey: ['mcp-tokens'], queryFn: api.mcpTokens })
  const tools = useQuery({ queryKey: ['mcp-tools'], queryFn: api.mcpTools })
  const activity = useQuery({ queryKey: ['mcp-activity'], queryFn: api.mcpActivity })

  const [name, setName] = useState('')
  const [scopes, setScopes] = useState<McpScope[]>(['read'])
  const [expiresDays, setExpiresDays] = useState<number | null>(30)
  const [created, setCreated] = useState<{ name: string; plaintext: string } | null>(null)
  const [createdRevealed, setCreatedRevealed] = useState(false)
  const [toolFilter, setToolFilter] = useState('')

  const create = useMutation({
    mutationFn: () =>
      api.createMcpToken({ name: name.trim(), scopes, expires_days: expiresDays }),
    onSuccess: (data) => {
      setCreatedRevealed(false)
      setCreated({ name: data.token.name, plaintext: data.plaintext })
      setName('')
      setScopes(['read'])
      setExpiresDays(30)
      toast.success('MCP token created. Copy it now — it will not be shown again.')
      void qc.invalidateQueries({ queryKey: ['mcp-tokens'] })
    },
    onError: (e) => toast.error(e instanceof Error ? e.message : 'Could not create token.'),
  })

  const revoke = useMutation({
    mutationFn: (id: string) => api.deleteMcpToken(id),
    onSuccess: () => {
      toast.success('MCP token revoked.')
      void qc.invalidateQueries({ queryKey: ['mcp-tokens'] })
    },
    onError: (e) => toast.error(e instanceof Error ? e.message : 'Could not revoke token.'),
  })

  const toggleScope = (id: McpScope) =>
    setScopes((prev) => (prev.includes(id) ? prev.filter((s) => s !== id) : [...prev, id]))

  const toolGroups = useMemo(() => {
    const q = toolFilter.trim().toLowerCase()
    const list = (tools.data?.tools || []).filter(
      (t) =>
        !q ||
        t.name.toLowerCase().includes(q) ||
        t.description.toLowerCase().includes(q) ||
        t.group.toLowerCase().includes(q),
    )
    const groups = new Map<string, typeof list>()
    for (const t of list) {
      const group = t.group || 'General'
      groups.set(group, [...(groups.get(group) || []), t])
    }
    return [...groups.entries()].sort(([a], [b]) => a.localeCompare(b))
  }, [tools.data, toolFilter])

  const toolCount = tools.data?.count ?? tools.data?.tools?.length ?? 0
  const tokenList = tokens.data?.tokens || []
  const activityList = activity.data?.activity || []

  return (
    <div className="space-y-6">
      {/* Create/revoke may need step-up re-auth; the prompt + api retry handle it. */}
      <StepUpPrompt />
      <Header
        title="MCP"
        subtitle="Connect an AI agent (Claude Code, Cursor) to control this panel. The agent can only do what its token scopes allow."
      />

      <section className="panel-card space-y-3 p-4 sm:p-5" aria-label="MCP endpoint">
        <h2 className="text-sm font-semibold text-gray-900 dark:text-white">Endpoint</h2>
        <div className="flex flex-wrap items-center gap-2">
          <code className="min-w-0 flex-1 truncate rounded-lg border border-gray-200 bg-gray-50 px-3 py-2 font-mono text-sm text-gray-800 dark:border-gray-700 dark:bg-gray-950 dark:text-gray-100">
            {endpoint}
          </code>
          <CopyButton text={endpoint} label="Copy MCP endpoint URL" />
        </div>
        <p className="text-xs text-gray-500 dark:text-gray-400">
          Agents send <code className="font-mono">Authorization: Bearer &lt;token&gt;</code> to this
          URL. Create a token below to get ready-made config.
        </p>
      </section>

      <section className="panel-card space-y-4 p-4 sm:p-5" aria-label="Create MCP token">
        <h2 className="text-sm font-semibold text-gray-900 dark:text-white">Create token</h2>
        <form
          className="space-y-4"
          onSubmit={(e) => {
            e.preventDefault()
            create.mutate()
          }}
        >
          <div className="flex flex-wrap items-end gap-3">
            <div className="min-w-[200px] flex-1">
              <Input label="Name" value={name} onChange={setName} />
            </div>
            <label className="block text-sm">
              <span className="mb-1.5 block text-sm font-medium text-gray-700 dark:text-gray-300">
                Expires
              </span>
              <select
                value={expiresDays === null ? '' : String(expiresDays)}
                onChange={(e) =>
                  setExpiresDays(e.target.value === '' ? null : Number(e.target.value))
                }
                className="panel-field h-[42px] rounded-lg px-3 py-2"
              >
                {EXPIRY_OPTIONS.map((o) => (
                  <option key={o.label} value={o.days === null ? '' : o.days}>
                    {o.label}
                  </option>
                ))}
              </select>
            </label>
          </div>

          <fieldset>
            <legend className="mb-2 text-sm font-medium text-gray-700 dark:text-gray-300">
              Scopes
            </legend>
            <div className="grid gap-2 sm:grid-cols-2">
              {SCOPES.map((s) => {
                const disabled =
                    (s.id === 'admin' && !isInstanceAdmin) ||
                    (s.id !== 'read' && s.id !== 'admin' && !isTeamAdmin)
                return (
                  <label
                    key={s.id}
                    className={`flex items-start gap-2.5 rounded-lg border border-gray-200 p-3 text-sm dark:border-gray-800 ${
                      disabled ? 'opacity-50' : 'cursor-pointer hover:bg-gray-50 dark:hover:bg-white/5'
                    }`}
                  >
                    <input
                      type="checkbox"
                      className="mt-0.5 h-4 w-4 shrink-0 accent-brand-500"
                      checked={scopes.includes(s.id)}
                      disabled={disabled}
                      onChange={() => toggleScope(s.id)}
                    />
                    <span className="min-w-0">
                      <span className="font-medium text-gray-900 dark:text-white">{s.label}</span>
                      <span className="block text-xs text-gray-500 dark:text-gray-400">
                        {s.help}
                        {disabled
                          ? s.id === 'admin'
                            ? ' Instance admins only.'
                            : ' Team admins/owners only.'
                          : ''}
                      </span>
                    </span>
                  </label>
                )
              })}
            </div>
            {scopes.length === 0 && (
              <p className="mt-2 text-xs text-error-600 dark:text-error-400">
                Pick at least one scope.
              </p>
            )}
            {(scopes.includes('destructive') || scopes.includes('admin')) && (
              <p className="mt-2 text-xs font-medium text-amber-600 dark:text-amber-400">
                This token will let an AI agent make irreversible changes. Keep it secret and set an
                expiry.
              </p>
            )}
          </fieldset>

          <Btn
            primary
            type="submit"
            disabled={create.isPending || !name.trim() || scopes.length === 0}
          >
            {create.isPending ? 'Creating…' : 'Create token'}
          </Btn>
        </form>
      </section>

      {created && (
        <section
          className="space-y-4 rounded-xl border border-amber-200 bg-amber-50 p-4 sm:p-5 dark:border-amber-500/30 dark:bg-amber-500/10"
          aria-label="New MCP token"
        >
          <div className="flex flex-wrap items-start justify-between gap-2">
            <p className="text-sm font-medium text-amber-800 dark:text-amber-200">
              Copy the token for “{created.name}” now. It will not be shown again.
            </p>
            <button
              type="button"
              className="text-xs font-medium text-brand-600 hover:underline dark:text-brand-400"
              onClick={() => setCreated(null)}
            >
              Dismiss
            </button>
          </div>
          <div className="rounded-lg border border-amber-200 bg-white px-3 py-2 text-gray-900 dark:border-amber-500/30 dark:bg-gray-950 dark:text-gray-100">
            <MaskedSecret value={created.plaintext} label="MCP token" className="w-full" />
          </div>
          <label className="flex items-center gap-2 text-xs text-amber-800 dark:text-amber-200">
            <input
              type="checkbox"
              className="h-4 w-4 accent-brand-500"
              checked={createdRevealed}
              onChange={(e) => setCreatedRevealed(e.target.checked)}
            />
            Show the token inside the config snippets below (copying works either way)
          </label>
          <Snippet
            title="Claude Code"
            code={`claude mcp add --transport http dockfin ${endpoint} --header "Authorization: Bearer ${created.plaintext}"`}
            displayCode={`claude mcp add --transport http dockfin ${endpoint} --header "Authorization: Bearer ${createdRevealed ? created.plaintext : '<redacted>'}"`}
          />
          <Snippet
            title="Cursor / generic MCP JSON"
            code={JSON.stringify(
              {
                mcpServers: {
                  dockfin: {
                    url: endpoint,
                    headers: { Authorization: `Bearer ${created.plaintext}` },
                  },
                },
              },
              null,
              2,
            )}
            displayCode={JSON.stringify(
              {
                mcpServers: {
                  dockfin: {
                    url: endpoint,
                    headers: {
                      Authorization: `Bearer ${createdRevealed ? created.plaintext : '<redacted>'}`,
                    },
                  },
                },
              },
              null,
              2,
            )}
          />
        </section>
      )}

      <section aria-label="MCP tokens">
        <h2 className="mb-3 text-sm font-semibold text-gray-900 dark:text-white">Tokens</h2>
        <div className="panel-card overflow-hidden">
          {tokens.isLoading ? (
            <TableSkeleton rows={3} cols={4} />
          ) : tokens.isError ? (
            <p className="p-4 text-sm text-error-600 dark:text-error-400" role="alert">
              Could not load MCP tokens.
            </p>
          ) : (
            <table className="w-full text-left text-sm">
              <thead className="bg-gray-50 text-xs text-gray-500 dark:bg-white/5 dark:text-gray-400">
                <tr>
                  <th className="px-3 py-2 font-medium">Name</th>
                  <th className="px-3 py-2 font-medium">Scopes</th>
                  <th className="hidden px-3 py-2 font-medium lg:table-cell">Created</th>
                  <th className="hidden px-3 py-2 font-medium lg:table-cell">Last used</th>
                  <th className="hidden px-3 py-2 font-medium lg:table-cell">Expires</th>
                  <th className="px-3 py-2 font-medium">Status</th>
                  <th className="px-3 py-2 font-medium">
                    <span className="sr-only">Actions</span>
                  </th>
                </tr>
              </thead>
              <tbody>
                {tokenList.map((t) => {
                  const status = tokenStatus(t)
                  return (
                    <tr key={t.id} className="border-t border-gray-200 dark:border-gray-800">
                      <td className="px-3 py-2.5 font-medium text-gray-900 dark:text-white">
                        {t.name}
                        <div className="text-xs font-normal text-gray-500 lg:hidden">
                          Expires {fmtDate(t.expires_at)}
                        </div>
                      </td>
                      <td className="px-3 py-2.5">
                        <span className="flex flex-wrap gap-1">
                          {(t.scopes || []).map((s) => (
                            <ScopeBadge key={s} scope={s} />
                          ))}
                        </span>
                      </td>
                      <td className="hidden px-3 py-2.5 whitespace-nowrap text-gray-500 lg:table-cell dark:text-gray-400">
                        {fmtDate(t.created_at)}
                      </td>
                      <td className="hidden px-3 py-2.5 whitespace-nowrap text-gray-500 lg:table-cell dark:text-gray-400">
                        {t.last_used_at ? fmtDate(t.last_used_at) : 'Never'}
                      </td>
                      <td className="hidden px-3 py-2.5 whitespace-nowrap text-gray-500 lg:table-cell dark:text-gray-400">
                        {fmtDate(t.expires_at)}
                      </td>
                      <td className="px-3 py-2.5">
                        <span
                          className={
                            status === 'Active'
                              ? 'text-success-600 dark:text-success-400'
                              : 'text-gray-500 dark:text-gray-400'
                          }
                        >
                          {status}
                        </span>
                      </td>
                      <td className="px-3 py-2.5 text-right">
                        {status === 'Active' && (
                          <button
                            type="button"
                            className="text-sm font-medium text-error-600 hover:underline disabled:opacity-50 dark:text-error-400"
                            disabled={revoke.isPending}
                            title={revoke.isPending ? 'Revoking…' : undefined}
                            onClick={() => {
                              void confirm({
                                title: 'Revoke MCP token',
                                message: `Revoke "${t.name}"? Any agent using it stops working immediately.`,
                                confirmLabel: 'Revoke',
                                danger: true,
                              }).then((ok) => {
                                if (ok) revoke.mutate(t.id)
                              })
                            }}
                          >
                            Revoke
                          </button>
                        )}
                      </td>
                    </tr>
                  )
                })}
                {tokenList.length === 0 && (
                  <tr>
                    <td
                      colSpan={7}
                      className="px-4 py-8 text-center text-gray-500 dark:text-gray-400"
                    >
                      No MCP tokens yet. Create one above to connect an agent.
                    </td>
                  </tr>
                )}
              </tbody>
            </table>
          )}
        </div>
      </section>

      <section aria-label="MCP tools">
        <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
          <h2 className="text-sm font-semibold text-gray-900 dark:text-white">
            Tools{tools.data ? ` (${toolCount})` : ''}
          </h2>
          <label className="relative block">
            <Search
              className="pointer-events-none absolute top-1/2 left-2.5 h-4 w-4 -translate-y-1/2 text-gray-400"
              aria-hidden
            />
            <input
              value={toolFilter}
              onChange={(e) => setToolFilter(e.target.value)}
              placeholder="Search tools…"
              aria-label="Search tools"
              className="panel-field w-56 rounded-lg py-1.5 pr-3 pl-8 text-sm"
            />
          </label>
        </div>
        <div className="panel-card">
          {tools.isLoading ? (
            <TableSkeleton rows={5} cols={3} />
          ) : tools.isError ? (
            <p className="p-4 text-sm text-error-600 dark:text-error-400" role="alert">
              Could not load MCP tools.
            </p>
          ) : toolGroups.length === 0 ? (
            <p className="px-4 py-8 text-center text-sm text-gray-500 dark:text-gray-400">
              {toolFilter ? 'No tools match your search.' : 'No MCP tools available.'}
            </p>
          ) : (
            toolGroups.map(([group, list]) => (
              <div key={group} className="border-b border-gray-200 last:border-b-0 dark:border-gray-800">
                <h3 className="bg-gray-50 px-4 py-2 text-xs font-semibold tracking-wide text-gray-500 uppercase dark:bg-white/5 dark:text-gray-400">
                  {group} ({list.length})
                </h3>
                <ul className="divide-y divide-gray-100 dark:divide-gray-800">
                  {list.map((t) => (
                    <li
                      key={t.name}
                      className="flex flex-wrap items-center gap-x-3 gap-y-1 px-4 py-2.5"
                    >
                      <code className="font-mono text-sm font-medium text-gray-900 dark:text-white">
                        {t.name}
                      </code>
                      <span className="flex gap-1">
                        <ScopeBadge scope={t.scope} />
                        {t.destructive && t.scope !== 'destructive' && (
                          <span className="inline-flex rounded-md border border-error-500/30 bg-error-500/10 px-1.5 py-0.5 text-xs font-medium text-error-600 dark:text-error-400">
                            Destructive
                          </span>
                        )}
                      </span>
                      <span className="w-full text-xs text-gray-500 sm:w-auto sm:flex-1 dark:text-gray-400">
                        {t.description}
                      </span>
                    </li>
                  ))}
                </ul>
              </div>
            ))
          )}
        </div>
      </section>

      <section aria-label="Recent MCP activity">
        <h2 className="mb-3 text-sm font-semibold text-gray-900 dark:text-white">
          Recent activity
        </h2>
        <div className="panel-card">
          {activity.isLoading ? (
            <TableSkeleton rows={3} cols={3} />
          ) : activity.isError ? (
            <p className="p-4 text-sm text-error-600 dark:text-error-400" role="alert">
              Could not load MCP activity.
            </p>
          ) : activityList.length === 0 ? (
            <p className="px-4 py-8 text-center text-sm text-gray-500 dark:text-gray-400">
              No agent activity yet.
            </p>
          ) : (
            <ul className="divide-y divide-gray-100 dark:divide-gray-800">
              {activityList.map((a) => (
                <li key={a.id} className="flex flex-wrap items-center gap-x-3 gap-y-1 px-4 py-2.5 text-sm">
                  <code className="font-mono font-medium text-gray-900 dark:text-white">
                    {a.tool}
                  </code>
                  <span
                    className={
                      a.success
                        ? 'text-xs font-medium text-success-600 dark:text-success-400'
                        : 'text-xs font-medium text-error-600 dark:text-error-400'
                    }
                  >
                    {a.success ? 'Success' : 'Failed'}
                  </span>
                  {a.user_name && (
                    <span className="text-xs text-gray-500 dark:text-gray-400">{a.user_name}</span>
                  )}
                  {a.resource_id && (
                    <span className="truncate font-mono text-xs text-gray-400">{a.resource_id}</span>
                  )}
                  <span className="ml-auto text-xs whitespace-nowrap text-gray-500 dark:text-gray-400">
                    {fmtDateTime(a.created_at)}
                  </span>
                </li>
              ))}
            </ul>
          )}
        </div>
      </section>
    </div>
  )
}
