import { createContext, useCallback, useContext, useEffect, useRef, useState, type ReactNode } from 'react'
import { api, ApiError, type Team, type User } from '../lib/api'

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
  const [user, setUser] = useState<User | null>(null)
  const [team, setTeam] = useState<Team | null>(null)
  const [teams, setTeams] = useState<Team[]>([])
  const [isInstanceAdmin, setIsInstanceAdmin] = useState(false)
  const [loading, setLoading] = useState(true)
  // Monotonic sequence so a slow earlier refresh cannot overwrite a newer
  // login/logout (e.g. refresh resolving after logout re-signing the UI in).
  const seqRef = useRef(0)

  const clear = useCallback(() => {
    seqRef.current++
    setUser(null)
    setTeam(null)
    setTeams([])
    setIsInstanceAdmin(false)
    setLoading(false)
  }, [])

  const refresh = useCallback(async () => {
    const seq = ++seqRef.current
    try {
      const me = await api.me()
      if (seq !== seqRef.current) return
      setUser(me.user)
      setTeam(me.team)
      setTeams(me.teams || [])
      setIsInstanceAdmin(me.is_instance_admin === true)
    } catch (e) {
      if (seq !== seqRef.current) return
      // Only a real 401 means "signed out". A 500/network blip must not
      // bounce a signed-in user to the login page and lose their place.
      if (e instanceof ApiError && e.status === 401) {
        setUser(null)
        setTeam(null)
        setTeams([])
        setIsInstanceAdmin(false)
      }
    } finally {
      if (seq === seqRef.current) setLoading(false)
    }
  }, [])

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
