import { createContext, useCallback, useContext, useEffect, useRef, useState, type ReactNode } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { api, ApiError, LAST_ENV_KEY, LAST_TERM_SERVER_KEY, type Team, type User } from '../lib/api'
import { storageRemove } from './storage'

type AuthState = {
  user: User | null
  team: Team | null
  teams: Team[]
  // Instance-wide admin (first user / backfilled owner), from the top-level
  // is_instance_admin field of /auth/me. Strict === true: an absent field
  // (older backend) means false. The same binary serves UI and API, so
  // there is no version skew to accommodate by falling back to team role.
  isInstanceAdmin: boolean
  loading: boolean
  refresh: () => Promise<void>
  logout: () => Promise<void>
}

const AuthContext = createContext<AuthState | null>(null)

export function AuthProvider({ children }: { children: ReactNode }) {
  const qc = useQueryClient()
  const [user, setUser] = useState<User | null>(null)
  const [team, setTeam] = useState<Team | null>(null)
  const [teams, setTeams] = useState<Team[]>([])
  const [isInstanceAdmin, setIsInstanceAdmin] = useState(false)
  const [loading, setLoading] = useState(true)
  // Monotonic sequence so a slow earlier refresh cannot overwrite a newer
  // login/logout (e.g. refresh resolving after logout re-signing the UI in).
  const seqRef = useRef(0)
  // Identity (user+team) the query cache currently belongs to. Query keys
  // are not team/user scoped, so cached data (projects, env vars, secrets
  // already revealed into a query) must never survive an identity change:
  // logout -> login as someone else, or switching teams, used to render the
  // previous identity's cached data until refetch (forever if it errored).
  const identityRef = useRef<string | null>(null)
  const dropIdentityState = useCallback(() => {
    identityRef.current = null
    qc.clear()
    storageRemove(LAST_ENV_KEY)
    storageRemove(LAST_TERM_SERVER_KEY)
  }, [qc])

  const clear = useCallback(() => {
    seqRef.current++
    dropIdentityState()
    setUser(null)
    setTeam(null)
    setTeams([])
    setIsInstanceAdmin(false)
    setLoading(false)
  }, [dropIdentityState])

  const refresh = useCallback(async () => {
    const seq = ++seqRef.current
    try {
      const me = await api.me()
      if (seq !== seqRef.current) return
      const identity = `${me.user.id}:${me.team.id}`
      if (identityRef.current !== null && identityRef.current !== identity) {
        qc.clear()
        storageRemove(LAST_ENV_KEY)
        storageRemove(LAST_TERM_SERVER_KEY)
      }
      identityRef.current = identity
      setUser(me.user)
      setTeam(me.team)
      setTeams(me.teams || [])
      setIsInstanceAdmin(me.is_instance_admin === true)
    } catch (e) {
      if (seq !== seqRef.current) return
      // Only a real 401 means "signed out". A 500/network blip must not
      // bounce a signed-in user to the login page and lose their place.
      if (e instanceof ApiError && e.status === 401) {
        dropIdentityState()
        setUser(null)
        setTeam(null)
        setTeams([])
        setIsInstanceAdmin(false)
      }
    } finally {
      if (seq === seqRef.current) setLoading(false)
    }
  }, [qc, dropIdentityState])

  useEffect(() => {
    void refresh()
    window.addEventListener('dockfin:unauthorized', clear)
    return () => window.removeEventListener('dockfin:unauthorized', clear)
  }, [refresh, clear])

  const logout = useCallback(async () => {
    // Invalidate any in-flight refresh first so it cannot resurrect the session UI.
    seqRef.current++
    try {
      await api.logout()
    } catch {
      /* clear local session even if API fails */
    }
    clear()
  }, [clear])

  return (
    <AuthContext.Provider value={{ user, team, teams, isInstanceAdmin, loading, refresh, logout }}>
      {children}
    </AuthContext.Provider>
  )
}

export function useAuth() {
  const ctx = useContext(AuthContext)
  if (!ctx) throw new Error('useAuth outside provider')
  return ctx
}
