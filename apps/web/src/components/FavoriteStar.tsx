import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Star } from 'lucide-react'
import type { MouseEvent } from 'react'
import { api } from '../lib/api'
import { useToast } from './Toast'

export const FAVORITES_KEY = ['favorites'] as const

export function useFavorites() {
  return useQuery({ queryKey: FAVORITES_KEY, queryFn: api.favorites })
}

export function isStarred(
  favorites: { resource_type: string; resource_id: string }[] | undefined,
  resourceType: string,
  resourceId: string,
): boolean {
  return !!favorites?.some((f) => f.resource_type === resourceType && f.resource_id === resourceId)
}

/** Star toggle for a resource card/row. Stops propagation so it can sit
 * inside a link card. */
export function FavoriteStar({
  resourceType,
  resourceId,
  name,
}: {
  resourceType: string
  resourceId: string
  name?: string
}) {
  const qc = useQueryClient()
  const toast = useToast()
  const favorites = useFavorites()
  const starred = isStarred(favorites.data?.favorites, resourceType, resourceId)
  const toggle = useMutation({
    mutationFn: () => api.toggleFavorite(resourceType, resourceId),
    onSuccess: () => void qc.invalidateQueries({ queryKey: FAVORITES_KEY }),
    onError: (e: Error) => toast.error(e.message || 'Could not update favorite'),
  })
  return (
    <button
      type="button"
      aria-label={starred ? `Unstar ${name || resourceType}` : `Star ${name || resourceType}`}
      aria-pressed={starred}
      title={starred ? 'Remove from favorites' : 'Add to favorites'}
      disabled={toggle.isPending}
      className={`shrink-0 rounded-md p-1 transition hover:bg-gray-100 dark:hover:bg-white/10 ${
        starred ? 'text-amber-500' : 'text-gray-300 hover:text-amber-500 dark:text-gray-600'
      }`}
      onClick={(e: MouseEvent) => {
        e.preventDefault()
        e.stopPropagation()
        toggle.mutate()
      }}
    >
      <Star className="h-4 w-4" fill={starred ? 'currentColor' : 'none'} />
    </button>
  )
}
