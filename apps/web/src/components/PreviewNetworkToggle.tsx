export function PreviewNetworkToggle({
  checked,
  onChange,
}: {
  checked: boolean
  onChange: (checked: boolean) => void
}) {
  return (
    <div className="sm:col-span-2">
      <label className="flex items-center gap-3 text-sm">
        <input
          type="checkbox"
          checked={checked}
          onChange={(e) => onChange(e.target.checked)}
        />
        <span>Preview can access production network</span>
      </label>
      <p className="mt-1 text-xs text-gray-500 dark:text-gray-400">
        Off by default: each preview runs on its own isolated network and cannot reach production
        databases or services. Turn this on only if previews must talk to production services —
        preview code will then be able to reach them by container name. Public (fork) previews
        never get production network access, even when this is on. Point previews at a test
        database with preview environment variables instead where possible. Applies on the next
        preview deploy.
      </p>
    </div>
  )
}
