import { HeartPulse } from 'lucide-react'
import { StatusBadge } from './StatusBadge'

/**
 * Healthcheck status for services and databases.
 *
 * There is no per-resource healthcheck config API for these kinds yet
 * (applications have one). What exists today: Docker reports container
 * health, Dockfin surfaces it in the status badge, database engines ship
 * their own image healthcheck, and compose services can declare a
 * `healthcheck:` block in their YAML. This panel says exactly that instead
 * of offering controls that would not save anywhere.
 */
export function HealthcheckNote({
  kind,
  status,
}: {
  kind: 'service' | 'database'
  status?: string
}) {
  return (
    <section className="panel-card space-y-2 p-4" aria-label="Healthcheck">
      <div className="flex flex-wrap items-center gap-2">
        <HeartPulse className="h-4 w-4 text-gray-500 dark:text-gray-400" aria-hidden />
        <h3 className="text-sm font-semibold text-gray-900 dark:text-white">Healthcheck</h3>
        {status ? <StatusBadge status={status} /> : null}
      </div>
      {kind === 'service' ? (
        <p className="text-sm leading-6 text-gray-500 dark:text-gray-400">
          Health comes from Docker: add a <code className="font-mono text-[13px]">healthcheck:</code>{' '}
          block to a unit in the Compose file (General) and redeploy. The badge above then shows
          healthy / unhealthy per container. There is no separate healthcheck form for services yet.
        </p>
      ) : (
        <p className="text-sm leading-6 text-gray-500 dark:text-gray-400">
          The engine image ships its own healthcheck; the badge above shows the result
          (healthy / unhealthy). Custom healthcheck settings are not available for databases yet.
        </p>
      )}
    </section>
  )
}
