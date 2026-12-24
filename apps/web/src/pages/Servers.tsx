import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Link, useNavigate } from '@tanstack/react-router'
import { Search } from 'lucide-react'
import { useEffect, useMemo, useState } from 'react'
import type { FormEvent } from 'react'
import { CatalogLoadMore } from '../components/CatalogLoadMore'
import { CreatePageShell, FormActions, FormInput, FormSelect } from '../components/ui/forms'
import { PageSkeleton } from '../components/ui/Skeleton'
import { useCatalogWindow } from '../hooks/use-catalog-window'
import { useToast } from '../components/Toast'
import { useConfirm } from '../components/ConfirmDialog'
import { api, type Key, type Server } from '../lib/api'
import { catalogMatchesQuery } from '../lib/new-resource-catalog'

export { Btn } from '../components/ui/Button'
export { Header } from '../components/ui/Header'
export { Input } from '../components/ui/Input'
export { Modal } from '../components/ui/Modal'

import { Btn } from '../components/ui/Button'
import { Header } from '../components/ui/Header'
import { Input } from '../components/ui/Input'
import { Modal } from '../components/ui/Modal'

export function ServersPage() {
  const qc = useQueryClient()
  const servers = useQuery({ queryKey: ['servers'], queryFn: api.servers })
  const [showKey, setShowKey] = useState(false)
  const [bundlePass, setBundlePass] = useState('')
  const [bundleText, setBundleText] = useState('')
  const [bundleMsg, setBundleMsg] = useState('')
  const [bundleBusy, setBundleBusy] = useState(false)

  const createKey = useMutation({
    mutationFn: ({ name, key }: { name: string; key: string }) => api.createKey(name, key),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['keys'] })
      setShowKey(false)
    },
  })

  if (servers.isLoading) return <PageSkeleton cards={2} />
  if (servers.error) {
    return (
      <div className="space-y-4">
        <Header title="Servers" />
        <div className="panel-card border-error-200 p-4 text-sm text-error-500" role="alert">
          Could not load servers. {servers.error.message}
        </div>
      </div>
    )
  }

  return (
    <div className="space-y-6">
      <Header
        title="Servers"
        actions={
          <>
            <Btn onClick={() => setShowKey(true)}>Add SSH key</Btn>
            <Link
              to="/servers/new"
              className="inline-flex h-8 items-center rounded-md bg-brand-500 px-2.5 text-xs font-medium text-white hover:bg-brand-600"
            >
              Add server
            </Link>
          </>
        }
      />

      <ServerList servers={servers.data?.servers || []} qc={qc} />

      <details className="panel-card p-4">
        <summary className="cursor-pointer text-sm font-semibold text-gray-900 dark:text-white">Import a secret bundle</summary>
        <div className="mt-3 space-y-3">
                <p className="text-sm text-gray-500 dark:text-gray-400">
          Paste a bundle exported from another Dockfin. The passphrase decrypts the private key, environment variables, and database credentials, then this instance stores them with its own master key.
        </p>
        <input
          type="password"
          autoComplete="off"
          aria-label="Bundle passphrase"
          placeholder="Passphrase"
          value={bundlePass}
          onChange={(e) => setBundlePass(e.target.value)}
          className="panel-field w-full max-w-md rounded-lg px-3 py-2 text-sm"
        />
        <textarea
          aria-label="Secret bundle JSON"
          value={bundleText}
          onChange={(e) => setBundleText(e.target.value)}
          placeholder="Paste the bundle JSON"
          className="panel-field min-h-24 w-full rounded-lg px-3 py-2 font-mono text-xs"
        />
        <Btn
          primary
          disabled={bundleBusy || !bundlePass || !bundleText.trim()}
          onClick={() => {
            if (bundleBusy) return
            setBundleBusy(true)
            setBundleMsg('')
            void api
              .importBundle(bundlePass, bundleText.trim())
              .then((res) => {
                setBundleMsg(`Imported server ${res.server_id}: ${res.applications} applications, ${res.databases} databases, ${res.services} services.`)
                setBundleText('')
                void qc.invalidateQueries({ queryKey: ['servers'] })
              })
              .catch((e: Error) => setBundleMsg(e.message))
              .finally(() => {
                setBundlePass('')
                setBundleBusy(false)
              })
          }}
        >
          {bundleBusy ? 'Importing…' : 'Import bundle'}
        </Btn>
        {bundleMsg ? <p className="text-sm text-gray-600 dark:text-gray-300">{bundleMsg}</p> : null}
              </div>
      </details>


      {showKey && (
        <Modal title="Add SSH key" onClose={() => setShowKey(false)}>
          <KeyForm onSubmit={(name, key) => createKey.mutate({ name, key })} error={createKey.error?.message} />
        </Modal>
      )}
    </div>
  )
}

function ServerList({
  servers,
  qc,
}: {
  servers: Server[]
  qc: ReturnType<typeof useQueryClient>
}) {
  const toast = useToast()
  const [search, setSearch] = useState('')
  const q = search.trim().toLowerCase()
  const filtered = servers.filter((s) =>
    catalogMatchesQuery(q, s.name, s.ip, s.user_name, s.proxy_type, s.proxy_status),
  )
  const { visible, hasMore, total, loadMoreRef, loadMore } = useCatalogWindow(filtered, q)

  return (
    <div className="space-y-3">
      {servers.length > 0 && (
        <div className="relative max-w-xl">
          <Search className="pointer-events-none absolute top-1/2 left-3 h-4 w-4 -translate-y-1/2 text-gray-400" />
          <input
            type="search"
            value={search}
            onChange={(e) => setSearch(e.target.value)}
            placeholder="Search servers…"
            className="panel-field h-9 w-full rounded-md py-1.5 pr-3 pl-9 text-sm"
          />
        </div>
      )}
      <div className="panel-card overflow-hidden">
        <table className="panel-table">
          <thead>
            <tr>
              <th>Name</th>
              <th>Host</th>
              <th>Status</th>
              <th>Proxy</th>
              <th>Actions</th>
            </tr>
          </thead>
          <tbody>
            {visible.map((s) => (
              <tr key={s.id}>
                <td>
                  <Link
                    to="/servers/$serverId"
                    params={{ serverId: s.id }}
                    className="font-medium text-brand-600 hover:underline dark:text-brand-400"
                  >
                    {s.name}
                  </Link>
                </td>
                <td className="font-mono text-xs text-gray-600 dark:text-gray-400">
                  {s.user_name}@{s.ip}:{s.port}
                </td>
                <td>
                  <Status
                    ok={s.is_usable}
                    label={
                      s.is_usable
                        ? `Docker ${s.docker_version || 'ok'}`
                        : s.is_reachable
                          ? 'No Docker'
                          : 'Unreachable'
                    }
                  />
                </td>
                <td className="text-xs text-gray-500 dark:text-gray-400">
                  {s.proxy_type || 'traefik'}
                  {s.proxy_status ? ` · ${s.proxy_status}` : ''}
                </td>
                <td className="space-x-2">
                  <Link
                    to="/servers/$serverId"
                    params={{ serverId: s.id }}
                    className="text-gray-500 hover:text-brand-600 dark:text-gray-400 dark:hover:text-brand-400"
                  >
                    Open
                  </Link>
                  <button
                    className="text-brand-600 hover:underline dark:text-brand-400"
                    type="button"
                    onClick={() =>
                      void api.validateServer(s.id).then((res) => {
                        if (res.error || res.reachable === false) {
                          toast.error(res.error || 'Server is not reachable')
                        } else if (res.usable === false) {
                          toast.warning('Server is reachable, but Docker is not usable')
                        } else {
                          toast.success('Server checked')
                        }
                        void qc.invalidateQueries({ queryKey: ['servers'] })
                      }).catch((e: Error) => toast.error(e.message))
                    }
                  >
                    Validate
                  </button>
                  {!(s.proxy_status || '').toLowerCase().includes('running') && (
                  <button
                    className="text-brand-600 hover:underline dark:text-brand-400 disabled:opacity-40"
                    type="button"
                    disabled={s.proxy_type === 'none'}
                    onClick={() =>
                      void api.startProxy(s.id).then(() => {
                        toast.success('Proxy start requested')
                        void qc.invalidateQueries({ queryKey: ['servers'] })
                      }).catch((e: Error) => toast.error(e.message))
                    }
                  >
                    Start proxy
                  </button>
                  )}
                </td>
              </tr>
            ))}
            {!servers.length && (
              <tr>
                <td colSpan={5} className="panel-table-empty">
                  No servers yet.
                </td>
              </tr>
            )}
            {!!servers.length && !filtered.length && (
              <tr>
                <td colSpan={5} className="panel-table-empty">
                  No servers match your search.
                </td>
              </tr>
            )}
          </tbody>
        </table>
      </div>
      <CatalogLoadMore
        hasMore={hasMore}
        shown={visible.length}
        total={total}
        noun="servers"
        loadMoreRef={loadMoreRef}
        onLoadMore={loadMore}
      />
    </div>
  )
}

export function CreateServerPage() {
  const [mode, setMode] = useState<'ssh' | 'cloud'>('ssh')
  return (
    <CreatePageShell title="Add server" backTo="/servers" backLabel="Back to Servers">
      <div className="mb-5 flex gap-2">
        {(
          [
            ['ssh', 'Existing server (SSH)'],
            ['cloud', 'From cloud provider'],
          ] as const
        ).map(([id, label]) => (
          <button
            key={id}
            type="button"
            onClick={() => setMode(id)}
            className={`inline-flex h-8 items-center rounded-md px-2.5 text-xs font-medium ${
              mode === id
                ? 'bg-brand-500 text-white'
                : 'border border-gray-200 text-gray-600 hover:bg-gray-50 dark:border-gray-700 dark:text-gray-300 dark:hover:bg-white/5'
            }`}
          >
            {label}
          </button>
        ))}
      </div>
      {mode === 'ssh' ? <SshServerForm /> : <CloudServerForm />}
    </CreatePageShell>
  )
}

function SshServerForm() {
  const qc = useQueryClient()
  const nav = useNavigate()
  const keys = useQuery({ queryKey: ['keys'], queryFn: api.keys })
  const [name, setName] = useState('')
  const [ip, setIp] = useState('')
  const [port, setPort] = useState('22')
  const [user, setUser] = useState('root')
  const [keyId, setKeyId] = useState('')
  const [proxyType, setProxyType] = useState('traefik')

  useEffect(() => {
    if (!keyId && keys.data?.private_keys?.[0]?.id) {
      setKeyId(keys.data.private_keys[0].id)
    }
  }, [keys.data, keyId])

  const create = useMutation({
    mutationFn: api.createServer,
    onSuccess: (server) => {
      void qc.invalidateQueries({ queryKey: ['servers'] })
      void nav({ to: '/servers/$serverId', params: { serverId: server.id } })
    },
  })

  return (
    <form
      className="space-y-4"
      onSubmit={(e: FormEvent) => {
        e.preventDefault()
        create.mutate({
          name,
          ip,
          port: Number(port) || 22,
          user_name: user,
          private_key_id: keyId || undefined,
          proxy_type: proxyType,
        })
      }}
    >
      <div className="grid gap-4 sm:grid-cols-2">
        <FormInput label="Name" value={name} onChange={setName} />
        <FormInput label="IP / hostname" value={ip} onChange={setIp} />
        <FormInput label="SSH user" value={user} onChange={setUser} />
        <FormInput label="Port" value={port} onChange={setPort} type="number" />
        <FormSelect label="Proxy" value={proxyType} onChange={setProxyType}>
          <option value="traefik">Traefik</option>
          <option value="caddy">Caddy</option>
          <option value="none">None</option>
        </FormSelect>
        <FormSelect label="SSH key" value={keyId} onChange={setKeyId} required={false}>
          <option value="">None</option>
          {(keys.data?.private_keys || []).map((k) => (
            <option key={k.id} value={k.id}>
              {k.name}
            </option>
          ))}
        </FormSelect>
      </div>
      {create.error && <p className="text-sm text-error-500">{create.error.message}</p>}
      <FormActions busy={create.isPending} submitLabel="Create" cancelTo="/servers" />
    </form>
  )
}

function HostingerServerForm({
  tokenId,
  tokens,
  onToken,
  keyId,
  onKey,
  keys,
  proxyType,
  onProxy,
}: {
  tokenId: string
  tokens: Array<{ id: string; name: string; provider: string }>
  onToken: (id: string) => void
  keyId: string
  onKey: (id: string) => void
  keys: Key[]
  proxyType: string
  onProxy: (v: string) => void
}) {
  const qc = useQueryClient()
  const nav = useNavigate()
  const options = useQuery({
    queryKey: ['hostinger', tokenId],
    queryFn: () => api.hostingerOptions(tokenId),
    enabled: Boolean(tokenId),
  })
  const [name, setName] = useState('')
  const [vmId, setVmId] = useState('')
  const [itemId, setItemId] = useState('')
  const [dataCenter, setDataCenter] = useState('')
  const [template, setTemplate] = useState('')
  const [hostname, setHostname] = useState('')
  const [confirm, setConfirm] = useState('')
  const [message, setMessage] = useState('')

  const link = useMutation({
    mutationFn: () =>
      api.hostingerLink(tokenId, {
        virtual_machine_id: Number(vmId),
        name,
        private_key_id: keyId || undefined,
        proxy_type: proxyType,
      }),
    onSuccess: (res) => {
      void qc.invalidateQueries({ queryKey: ['servers'] })
      void nav({ to: '/servers/$serverId', params: { serverId: res.server.id } })
    },
  })
  const purchase = useMutation({
    mutationFn: () =>
      api.hostingerPurchase(tokenId, {
        confirm,
        item_id: itemId,
        data_center_id: Number(dataCenter),
        template_id: Number(template),
        hostname,
        name,
        private_key_id: keyId,
        proxy_type: proxyType,
      }),
    onSuccess: (res) => {
      if (res.server?.id) {
        void qc.invalidateQueries({ queryKey: ['servers'] })
        void nav({ to: '/servers/$serverId', params: { serverId: res.server.id } })
        return
      }
      setMessage(res.message || 'Hostinger created the order. Link the VM once it has a public IP.')
    },
  })

  return (
    <div className="space-y-4">
      <FormSelect label="Cloud token" value={tokenId} onChange={onToken}>
        {tokens.map((t) => (
          <option key={t.id} value={t.id}>
            {t.name} ({t.provider})
          </option>
        ))}
      </FormSelect>
      <p className="text-xs text-gray-500 dark:text-gray-400">
        Linking an existing VPS does not charge the account. Purchasing does. A hostname is sent only when it
        contains a dot. Game panel plans are not listed. HTTP 429 is a Hostinger rate limit. An order without a
        virtual machine is waiting for payment in hPanel.
      </p>
      {(options.data?.limits || []).map((line) => (
        <p key={line} className="text-xs text-gray-500 dark:text-gray-400">
          {line}
        </p>
      ))}
      {options.error ? <p className="text-sm text-error-500">{options.error.message}</p> : null}
      <div className="grid gap-4 sm:grid-cols-2">
        <FormInput label="Name" value={name} onChange={setName} required={false} />
        <FormSelect label="SSH key" value={keyId} onChange={onKey} required={false}>
          <option value="">None</option>
          {keys.map((k) => (
            <option key={k.id} value={k.id}>
              {k.name}
            </option>
          ))}
        </FormSelect>
        <FormSelect label="Proxy" value={proxyType} onChange={onProxy}>
          <option value="traefik">Traefik</option>
          <option value="caddy">Caddy</option>
          <option value="none">None</option>
        </FormSelect>
        <FormSelect label="Existing virtual machine" value={vmId} onChange={setVmId} required={false}>
          <option value="">Select a VM to link</option>
          {(options.data?.virtual_machines || []).map((vm) => (
            <option key={vm.id} value={String(vm.id)}>
              {vm.id} · {vm.state} · {vm.ipv4?.[0]?.address || 'no IP yet'}
            </option>
          ))}
        </FormSelect>
      </div>
      <Btn onClick={() => link.mutate()} disabled={!vmId || link.isPending}>
        {link.isPending ? 'Linking…' : 'Link virtual machine'}
      </Btn>
      {link.error ? <p className="text-sm text-error-500">{link.error.message}</p> : null}
      <div className="grid gap-4 border-t border-gray-200 pt-4 sm:grid-cols-2 dark:border-gray-800">
        <FormSelect label="KVM plan" value={itemId} onChange={setItemId} required={false}>
          <option value="">Select a plan</option>
          {(options.data?.catalog || []).map((item) => (
            <option key={String(item.id)} value={String(item.id)}>
              {item.name || item.id}
            </option>
          ))}
        </FormSelect>
        <FormInput label="Data center id" value={dataCenter} onChange={setDataCenter} required={false} />
        <FormInput label="Template id" value={template} onChange={setTemplate} required={false} />
        <FormInput label="Hostname" value={hostname} onChange={setHostname} required={false} />
        <FormInput label="Type PURCHASE to buy" value={confirm} onChange={setConfirm} required={false} />
      </div>
      <Btn primary onClick={() => purchase.mutate()} disabled={confirm !== 'PURCHASE' || purchase.isPending || !itemId || !keyId || !(Number(dataCenter) > 0) || !(Number(template) > 0)}>
        {purchase.isPending ? 'Purchasing…' : 'Purchase VPS'}
      </Btn>
      {purchase.error ? <p className="text-sm text-error-500">{purchase.error.message}</p> : null}
      {message ? <p className="text-sm text-gray-600 dark:text-gray-300">{message}</p> : null}
    </div>
  )
}

function CloudServerForm() {
  const confirmDialog = useConfirm()
  const qc = useQueryClient()
  const nav = useNavigate()
  const keys = useQuery({ queryKey: ['keys'], queryFn: api.keys })
  const tokens = useQuery({ queryKey: ['cloud-tokens'], queryFn: api.cloudTokens })
  const scripts = useQuery({ queryKey: ['cloud-init-scripts'], queryFn: api.cloudInitScripts })
  const [tokenId, setTokenId] = useState('')
  const [name, setName] = useState('')
  const [region, setRegion] = useState('')
  const [size, setSize] = useState('')
  const [image, setImage] = useState('')
  const [keyId, setKeyId] = useState('')
  const [scriptId, setScriptId] = useState('')
  const [proxyType, setProxyType] = useState('traefik')

  const vpsTokens = useMemo(
    () => (tokens.data?.cloud_tokens || []).filter((t) => t.provider !== 'cloudflare'),
    [tokens.data],
  )

  useEffect(() => {
    if (!tokenId && vpsTokens[0]?.id) setTokenId(vpsTokens[0].id)
  }, [tokenId, vpsTokens])
  useEffect(() => {
    if (!keyId && keys.data?.private_keys?.[0]?.id) setKeyId(keys.data.private_keys[0].id)
  }, [keys.data, keyId])

  const selectedToken = vpsTokens.find((t) => t.id === tokenId)
  const hostinger = selectedToken?.provider === 'hostinger'
  const defaults = useQuery({
    queryKey: ['cloud-defaults', tokenId],
    queryFn: () => api.cloudProviderDefaults(tokenId),
    enabled: Boolean(tokenId) && !hostinger,
  })

  const provision = useMutation({
    mutationFn: () =>
      api.provisionServer({
        cloud_token_id: tokenId,
        name,
        region: region || undefined,
        size: size || undefined,
        image: image || undefined,
        private_key_id: keyId,
        cloud_init_script_id: scriptId || undefined,
        proxy_type: proxyType,
      }),
    onSuccess: (res) => {
      void qc.invalidateQueries({ queryKey: ['servers'] })
      void nav({ to: '/servers/$serverId', params: { serverId: res.server.id } })
    },
  })

  if (!tokens.isLoading && !vpsTokens.length) {
    return (
      <p className="text-sm text-gray-500 dark:text-gray-400">
        No cloud provider tokens yet. Add a Hetzner, DigitalOcean, Vultr, or Hostinger API token under{' '}
        <Link to="/security" className="text-brand-600 dark:text-brand-400">
          Security → Cloud tokens
        </Link>
        .
      </p>
    )
  }

  if (hostinger) {
    return (
      <HostingerServerForm
        key={tokenId}
        tokenId={tokenId}
        tokens={vpsTokens}
        onToken={setTokenId}
        keyId={keyId}
        onKey={setKeyId}
        keys={keys.data?.private_keys || []}
        proxyType={proxyType}
        onProxy={setProxyType}
      />
    )
  }

  return (
    <form
      className="space-y-4"
      onSubmit={async (e: FormEvent) => {
        e.preventDefault()
        if (provision.isPending) return
        const ok = await confirmDialog({
          title: 'Provision server',
          message: `This creates a new paid server${name ? ` named ${name}` : ''} on ${selectedToken?.provider || 'the provider'} and charges that account until you delete it. Continue?`,
          confirmLabel: 'Provision',
        })
        if (ok) provision.mutate()
      }}
    >
      <div className="grid gap-4 sm:grid-cols-2">
        <FormSelect label="Cloud token" value={tokenId} onChange={setTokenId}>
          {vpsTokens.map((t) => (
            <option key={t.id} value={t.id}>
              {t.name} ({t.provider})
            </option>
          ))}
        </FormSelect>
        <FormInput label="Name" value={name} onChange={setName} />
        <FormInput
          label="Region / location"
          value={region}
          onChange={setRegion}
          required={false}
          placeholder={defaults.data?.region}
        />
        <FormInput
          label="Size / plan"
          value={size}
          onChange={setSize}
          required={false}
          placeholder={defaults.data?.size}
        />
        <FormInput
          label="Image"
          value={image}
          onChange={setImage}
          required={false}
          placeholder={defaults.data?.image}
        />
        <FormSelect label="SSH key" value={keyId} onChange={setKeyId}>
          {(keys.data?.private_keys || []).map((k) => (
            <option key={k.id} value={k.id}>
              {k.name}
            </option>
          ))}
        </FormSelect>
        <FormSelect label="Cloud-init script" value={scriptId} onChange={setScriptId} required={false}>
          <option value="">Default (install Docker)</option>
          {(scripts.data?.cloud_init_scripts || []).map((s) => (
            <option key={s.id} value={s.id}>
              {s.name}
            </option>
          ))}
        </FormSelect>
        <FormSelect label="Proxy" value={proxyType} onChange={setProxyType}>
          <option value="traefik">Traefik</option>
          <option value="caddy">Caddy</option>
          <option value="none">None</option>
        </FormSelect>
      </div>
      <p className="text-xs text-gray-500 dark:text-gray-400">
        The selected SSH key is uploaded to the provider if missing, the instance boots with
        cloud-init, and Dockfin registers it as <code>root@IP:22</code> once a public IP is
        assigned. Leave region/size/image empty to use the provider defaults shown as placeholders.
      </p>
      {provision.error && <p className="text-sm text-error-500">{provision.error.message}</p>}
      <FormActions busy={provision.isPending} submitLabel="Provision server" cancelTo="/servers" />
    </form>
  )
}

function KeyForm({ onSubmit, error }: { onSubmit: (name: string, key: string) => void; error?: string }) {
  const [name, setName] = useState('')
  const [key, setKey] = useState('')
  return (
    <form
      className="space-y-3"
      onSubmit={(e) => {
        e.preventDefault()
        onSubmit(name, key)
      }}
    >
      <Input label="Name" value={name} onChange={setName} />
      <label className="block text-sm">
        <span className="mb-1 block text-gray-500 dark:text-gray-400">Private key (PEM)</span>
        <textarea
          required
          rows={6}
          value={key}
          onChange={(e) => setKey(e.target.value)}
          className="panel-field w-full rounded-lg px-3 py-2 font-mono text-xs"
        />
      </label>
      {error && <p className="text-sm text-error-500">{error}</p>}
      <Btn primary type="submit">
        Save key
      </Btn>
    </form>
  )
}

export function Status({ ok, label }: { ok: boolean; label: string }) {
  return (
    <span
      className={`inline-flex items-center gap-1.5 ${
        ok ? 'text-success-600 dark:text-success-500' : 'text-warning-500'
      }`}
    >
      <span className={`h-1.5 w-1.5 rounded-full ${ok ? 'bg-success-500' : 'bg-warning-500'}`} />
      {label}
    </span>
  )
}
