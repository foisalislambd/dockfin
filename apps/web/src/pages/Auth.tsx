import { useEffect, useState, type FormEvent, type ReactNode } from 'react'
import { Link, Navigate, useNavigate } from '@tanstack/react-router'
import { Eye, EyeOff, Lock, Mail, User } from 'lucide-react'
import { api, ApiError } from '../lib/api'
import { safeInternalRedirect } from '../lib/url'
import { getPasskey } from '../lib/webauthn'
import { useAuth } from '../lib/auth'
import { appConfig } from '../config/app.config'
import { BrandLogo } from '../components/BrandLogo'
import { ThemeToggle } from '../components/theme/ThemeToggle'
import { AuthFormSkeleton } from '../components/ui/Skeleton'

const inputClass =
  'panel-field h-11 w-full rounded-lg pl-10 pr-4 text-sm shadow-sm transition placeholder:text-gray-400 focus:border-brand-400 focus:ring-2 focus:ring-brand-500/20 focus:outline-none'

function BrandPanel({ className = '' }: { className?: string }) {
  const { brand } = appConfig
  return (
    <div
      className={`relative flex flex-col items-center justify-center overflow-hidden bg-brand-950 px-8 py-12 text-center sm:px-10 ${className}`}
    >
      <div className="pointer-events-none absolute inset-0">
        <div className="absolute -top-24 -left-24 h-72 w-72 rounded-full bg-brand-500/35 blur-3xl" />
        <div className="absolute -right-16 bottom-0 h-80 w-80 rounded-full bg-brand-600/25 blur-3xl" />
        <div className="absolute top-1/2 left-1/2 h-48 w-48 -translate-x-1/2 -translate-y-1/2 rounded-full bg-brand-400/10 blur-2xl" />
      </div>
      <div className="relative z-10 w-full max-w-md">
        <BrandLogo
          variant="wordmark"
          forceTheme="dark"
          className="mx-auto h-40 w-auto max-w-[280px] rounded-2xl drop-shadow-sm sm:h-48 sm:max-w-[320px]"
        />
        <h2 className="sr-only">{brand.name}</h2>
        <p className="mt-6 text-sm leading-relaxed text-brand-100/90 sm:text-base">{brand.loginDescription}</p>
        <ul className="mx-auto mt-8 w-fit space-y-3 text-left text-sm text-brand-100/85">
          {brand.loginFeatures.map((item) => (
            <li key={item} className="flex items-center gap-3">
              <span className="flex h-5 w-5 shrink-0 items-center justify-center rounded-full bg-brand-500/30 text-xs text-brand-200">
                ✓
              </span>
              {item}
            </li>
          ))}
        </ul>
        <p className="mt-10 text-xs text-brand-200/70">
          {brand.copyright} · {brand.license} License
        </p>
      </div>
    </div>
  )
}

function AuthShell({ children }: { children: ReactNode }) {
  return (
    <div className="relative grid min-h-dvh w-full bg-white dark:bg-gray-900 lg:grid-cols-2">
      <div className="absolute top-4 right-4 z-10 sm:top-6 sm:right-6">
        <ThemeToggle />
      </div>
      <div className="flex min-h-dvh flex-col justify-center px-5 py-10 sm:px-10 lg:px-14 xl:px-16">
        <div className="mx-auto w-full max-w-[400px]">{children}</div>
      </div>
      <BrandPanel className="hidden min-h-dvh lg:flex" />
    </div>
  )
}

function useRegistrationEnabled() {
  const [state, setState] = useState<{ enabled: boolean | null; setupRequired: boolean }>({
    enabled: null,
    setupRequired: false,
  })

  useEffect(() => {
    let cancelled = false
    void api
      .registrationStatus()
      .then((res) => {
        if (!cancelled)
          setState({ enabled: res.registration_enabled, setupRequired: !!res.setup_token_required })
      })
      .catch(() => {
        // Fail open so a status blip never hides first-time signup; POST /register is the real gate.
        if (!cancelled) setState({ enabled: true, setupRequired: false })
      })
    return () => {
      cancelled = true
    }
  }, [])

  return state
}

function AlreadySignedInRedirect({ to }: { to: string }) {
  useEffect(() => {
    window.location.assign(to)
  }, [to])
  return null
}

export function LoginPage() {
  const nav = useNavigate()
  const { refresh, user, loading } = useAuth()
  const { enabled: registrationEnabled } = useRegistrationEnabled()
  const [email, setEmail] = useState('')
  const [password, setPassword] = useState('')
  const [showPassword, setShowPassword] = useState(false)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const [challengeId, setChallengeId] = useState(() => {
    try {
      return new URLSearchParams(window.location.search).get('challenge_id') || ''
    } catch {
      return ''
    }
  })
  const [otp, setOtp] = useState('')
  const [recovery, setRecovery] = useState('')
  const [providers, setProviders] = useState<Array<{ provider: string; name?: string }>>([])
  const [passkeysOn, setPasskeysOn] = useState(false)

  useEffect(() => {
    let cancelled = false
    void api
      .passkeysEnabled()
      .then((res) => {
        if (!cancelled) setPasskeysOn(Boolean(res.enabled))
      })
      .catch(() => {
        if (!cancelled) setPasskeysOn(false)
      })
    void api
      .oauthProviders()
      .then((res) => {
        if (!cancelled) setProviders(res.providers || [])
      })
      .catch(() => {
        if (!cancelled) setProviders([])
      })
    return () => {
      cancelled = true
    }
  }, [])

  const completeLogin = async () => {
    await refresh()
    let next = '/dashboard'
    try {
      next = safeInternalRedirect(new URLSearchParams(window.location.search).get('redirect')) || '/dashboard'
    } catch {
      /* ignore */
    }
    if (next !== '/dashboard') {
      window.location.assign(next)
      return
    }
    void nav({ to: '/dashboard' })
  }

  const onSubmit = async (e: FormEvent) => {
    e.preventDefault()
    if (busy) return
    setBusy(true)
    setError('')
    try {
      if (challengeId) {
        await api.login2FA({
          challenge_id: challengeId,
          code: otp || undefined,
          recovery_code: recovery || undefined,
        })
        await completeLogin()
        return
      }
      const res = await api.login(email.trim(), password)
      if (res.status === '2fa_required' && res.challenge_id) {
        setChallengeId(res.challenge_id)
        return
      }
      await completeLogin()
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Login failed')
    } finally {
      setBusy(false)
    }
  }

  if (loading) {
    return (
      <AuthShell>
        <AuthFormSkeleton />
      </AuthShell>
    )
  }
  if (user) {
    let next = '/dashboard'
    try {
      next = safeInternalRedirect(new URLSearchParams(window.location.search).get('redirect')) || '/dashboard'
    } catch {
      /* ignore */
    }
    if (next !== '/dashboard') {
      return <AlreadySignedInRedirect to={next} />
    }
    return <Navigate to="/dashboard" />
  }

  return (
    <AuthShell>
      <BrandLogo className="mb-5 h-10 w-10 rounded-lg lg:hidden" />
      <h1 className="text-xl font-semibold tracking-tight text-gray-900 dark:text-white sm:text-2xl">
        {challengeId ? 'Two-factor authentication' : 'Sign in'}
      </h1>
      {challengeId && (
        <p className="mt-2 text-sm text-gray-500 dark:text-gray-400">
          Enter a code from your authenticator app, or a recovery code.
        </p>
      )}
      <form onSubmit={onSubmit} className="mt-6 space-y-4">
        {!challengeId ? (
          <>
            <div>
              <label htmlFor="login-email" className="mb-1.5 block text-sm font-medium text-gray-700 dark:text-gray-300">Email</label>
              <div className="relative">
                <Mail className="pointer-events-none absolute top-1/2 left-3 h-4 w-4 -translate-y-1/2 text-gray-400" aria-hidden />
                <input
                  id="login-email"
                  type="email"
                  required
                  autoComplete="email"
                  value={email}
                  onChange={(e) => setEmail(e.target.value)}
                  onBlur={() => {
                    if (email && !/^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(email.trim())) {
                      setError('Enter a valid email address.')
                    }
                  }}
                  aria-invalid={error.toLowerCase().includes('email') || undefined}
                  placeholder="you@example.com"
                  className={inputClass}
                />
              </div>
            </div>
            <div>
              <label htmlFor="login-password" className="mb-1.5 block text-sm font-medium text-gray-700 dark:text-gray-300">Password</label>
              <div className="relative">
                <Lock className="pointer-events-none absolute top-1/2 left-3 h-4 w-4 -translate-y-1/2 text-gray-400" aria-hidden />
                <input
                  id="login-password"
                  type={showPassword ? 'text' : 'password'}
                  required
                  autoComplete="current-password"
                  value={password}
                  onChange={(e) => setPassword(e.target.value)}
                  placeholder="Enter your password"
                  className={`${inputClass} pr-11`}
                />
                <button
                  type="button"
                  onClick={() => setShowPassword((v) => !v)}
                  className="absolute top-1/2 right-3 -translate-y-1/2 rounded-md p-0.5 text-gray-500 dark:text-gray-400 hover:bg-gray-100 dark:hover:bg-white/10"
                  aria-label={showPassword ? 'Hide password' : 'Show password'}
                >
                  {showPassword ? <EyeOff className="h-4 w-4" /> : <Eye className="h-4 w-4" />}
                </button>
              </div>
            </div>
          </>
        ) : (
          <>
            <div>
              <label htmlFor="login-otp" className="mb-1.5 block text-sm font-medium text-gray-700 dark:text-gray-300">
                Authenticator code
              </label>
              <input
                id="login-otp"
                inputMode="numeric"
                autoComplete="one-time-code"
                value={otp}
                onChange={(e) => setOtp(e.target.value)}
                className={inputClass.replace('pl-9', 'pl-3')}
                placeholder="123456"
              />
            </div>
            <div>
              <label htmlFor="login-recovery" className="mb-1.5 block text-sm font-medium text-gray-700 dark:text-gray-300">
                Or recovery code
              </label>
              <input
                id="login-recovery"
                autoComplete="one-time-code"
                value={recovery}
                onChange={(e) => setRecovery(e.target.value)}
                className={inputClass.replace('pl-9', 'pl-3')}
              />
            </div>
          </>
        )}
        {error && (
          <p className="text-sm text-error-500" role="alert">
            {error}
          </p>
        )}
        <button
          type="submit"
          disabled={busy}
          className="flex h-11 w-full items-center justify-center rounded-lg bg-brand-500 text-sm font-semibold text-white shadow-[0_1px_2px_rgba(70,95,255,0.2)] transition hover:bg-brand-600 focus:ring-2 focus:ring-brand-500/30 focus:outline-none disabled:cursor-not-allowed disabled:opacity-60"
        >
          {busy ? 'Signing in…' : challengeId ? 'Verify' : 'Sign in'}
        </button>
      </form>
      {!challengeId && passkeysOn ? (
        <button
          type="button"
          disabled={busy}
          className="mt-3 flex h-11 w-full items-center justify-center rounded-lg border border-gray-200 bg-white text-sm font-semibold text-gray-700 hover:bg-gray-50 disabled:opacity-60 dark:border-gray-700 dark:bg-transparent dark:text-[#dce1e8] dark:hover:bg-white/5"
          onClick={() => {
            setBusy(true)
            setError('')
            void api
              .passkeyLoginBegin()
              .then(async (begin) => {
                const credential = await getPasskey(begin.options)
                return api.passkeyLoginFinish(begin.session_id, credential)
              })
              .then(async (res) => {
                if (res.status === '2fa_required' && res.challenge_id) {
                  setChallengeId(res.challenge_id)
                  return
                }
                await completeLogin()
              })
              .catch((err) => setError(err instanceof Error ? err.message : 'Passkey sign-in failed'))
              .finally(() => setBusy(false))
          }}
        >
          Sign in with a passkey
        </button>
      ) : null}
      {!challengeId && (
        <>
          <p className="mt-3 text-center text-sm">
            <Link
              to="/forgot-password"
              className="font-medium text-brand-600 hover:text-brand-500 dark:text-brand-400"
            >
              Forgot password?
            </Link>
          </p>
          {providers.length > 0 && (
            <div className="mt-6 space-y-2">
              <p className="text-center text-xs uppercase tracking-wide text-gray-400">Or continue with</p>
              <div className="flex flex-col gap-2">
                {providers.map((p) => (
                  <a
                    key={p.provider}
                    href={`/api/v1/auth/oauth/${encodeURIComponent(p.provider)}/start`}
                    className="flex h-9 items-center justify-center rounded-md border border-gray-200 text-sm font-medium text-gray-800 hover:bg-gray-50 dark:border-gray-700 dark:text-gray-100 dark:hover:bg-gray-800"
                  >
                    {p.name || p.provider}
                  </a>
                ))}
              </div>
            </div>
          )}
          {registrationEnabled ? (
            <p className="mt-6 text-center text-sm text-gray-500 dark:text-gray-400">
              No account?{' '}
              <Link
                to="/register"
                className="font-medium text-brand-600 hover:text-brand-500 dark:text-brand-400 dark:hover:text-brand-300"
              >
                Create one
              </Link>
            </p>
          ) : registrationEnabled === false ? (
            <p className="mt-6 text-center text-sm text-gray-500 dark:text-gray-400">
              Registration is closed. Ask an admin to invite you.
            </p>
          ) : null}
        </>
      )}
    </AuthShell>
  )
}

export function RegisterPage() {
  const nav = useNavigate()
  const { refresh, user, loading } = useAuth()
  const { enabled: registrationEnabled, setupRequired } = useRegistrationEnabled()
  const [name, setName] = useState('')
  const [email, setEmail] = useState('')
  const [password, setPassword] = useState('')
  const [setupToken, setSetupToken] = useState(() => {
    try {
      return new URLSearchParams(window.location.search).get('setup') || ''
    } catch {
      return ''
    }
  })
  const [setupNeeded, setSetupNeeded] = useState(false)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)

  useEffect(() => {
    // Keep the setup token out of browser history / referrers after reading it.
    try {
      const url = new URL(window.location.href)
      if (url.searchParams.has('setup')) {
        url.searchParams.delete('setup')
        window.history.replaceState(null, '', url)
      }
    } catch {
      /* ignore */
    }
  }, [])

  const onSubmit = async (e: FormEvent) => {
    e.preventDefault()
    if (busy) return
    setBusy(true)
    setError('')
    try {
      await api.register(name.trim(), email.trim(), password, setupToken.trim() || undefined)
      await refresh()
      void nav({ to: '/dashboard' })
    } catch (err) {
      if (err instanceof ApiError && err.code === 'setup_token_required') {
        setSetupNeeded(true)
        setError('A setup token is required to create the first account. Check the installer output or the server .env file.')
      } else {
        setError(err instanceof Error ? err.message : 'Registration failed')
      }
    } finally {
      setBusy(false)
    }
  }

  // Wait for session check so logged-in users never flash the register form
  if (loading || registrationEnabled === null) {
    return (
      <AuthShell>
        <AuthFormSkeleton />
      </AuthShell>
    )
  }
  if (user) return <Navigate to="/dashboard" />
  if (!registrationEnabled) return <Navigate to="/login" />

  return (
    <AuthShell>
      <BrandLogo className="mb-5 h-10 w-10 rounded-lg lg:hidden" />
      <h1 className="text-xl font-semibold tracking-tight text-gray-900 dark:text-white sm:text-2xl">
        Create account
      </h1>
      <form onSubmit={onSubmit} className="mt-6 space-y-4">
        <div>
          <label htmlFor="register-name" className="mb-1.5 block text-sm font-medium text-gray-700 dark:text-gray-300">Name</label>
          <div className="relative">
            <User className="pointer-events-none absolute top-1/2 left-3 h-4 w-4 -translate-y-1/2 text-gray-400" aria-hidden />
            <input
              id="register-name"
              required
              autoComplete="name"
              value={name}
              onChange={(e) => setName(e.target.value)}
              placeholder="Your name"
              className={inputClass}
            />
          </div>
        </div>
        <div>
          <label htmlFor="register-email" className="mb-1.5 block text-sm font-medium text-gray-700 dark:text-gray-300">Email</label>
          <div className="relative">
            <Mail className="pointer-events-none absolute top-1/2 left-3 h-4 w-4 -translate-y-1/2 text-gray-400" aria-hidden />
            <input
              id="register-email"
              type="email"
              required
              autoComplete="email"
              value={email}
              onChange={(e) => setEmail(e.target.value)}
              placeholder="you@example.com"
              className={inputClass}
            />
          </div>
        </div>
        <div>
          <label htmlFor="register-password" className="mb-1.5 block text-sm font-medium text-gray-700 dark:text-gray-300">Password</label>
          <div className="relative">
            <Lock className="pointer-events-none absolute top-1/2 left-3 h-4 w-4 -translate-y-1/2 text-gray-400" aria-hidden />
            <input
              id="register-password"
              type="password"
              required
              autoComplete="new-password"
              minLength={8}
              value={password}
              onChange={(e) => setPassword(e.target.value)}
              placeholder="At least 8 characters"
              className={inputClass}
            />
          </div>
        </div>
        {(setupRequired || setupNeeded || setupToken) && (
          <div>
            <label htmlFor="register-setup-token" className="mb-1.5 block text-sm font-medium text-gray-700 dark:text-gray-300">Setup token</label>
            <div className="relative">
              <Lock className="pointer-events-none absolute top-1/2 left-3 h-4 w-4 -translate-y-1/2 text-gray-400" aria-hidden />
              <input
                id="register-setup-token"
                type="password"
                required
                autoComplete="off"
                spellCheck={false}
                value={setupToken}
                onChange={(e) => setSetupToken(e.target.value)}
                placeholder="From the installer output"
                className={inputClass}
              />
            </div>
            <p className="mt-1.5 text-xs text-gray-500 dark:text-gray-400">
              Required for the first account so nobody else can claim this instance.
            </p>
          </div>
        )}
        {error && (
          <p className="text-sm text-error-500" role="alert">
            {error}
          </p>
        )}
        <button
          type="submit"
          disabled={busy}
          className="flex h-11 w-full items-center justify-center rounded-lg bg-brand-500 text-sm font-semibold text-white shadow-[0_1px_2px_rgba(70,95,255,0.2)] shadow-sm transition hover:bg-brand-600 disabled:opacity-60"
        >
          {busy ? 'Creating…' : 'Create account'}
        </button>
      </form>
      <p className="mt-6 text-center text-sm text-gray-500 dark:text-gray-400">
        Already have an account?{' '}
        <Link to="/login" className="font-medium text-brand-600 hover:text-brand-500 dark:text-brand-400 dark:hover:text-brand-300">
          Sign in
        </Link>
      </p>
    </AuthShell>
  )
}

export function ForgotPasswordPage() {
  const [email, setEmail] = useState('')
  const [error, setError] = useState('')
  const [done, setDone] = useState(false)
  const [busy, setBusy] = useState(false)

  const onSubmit = async (e: FormEvent) => {
    e.preventDefault()
    if (busy) return
    setBusy(true)
    setError('')
    try {
      await api.forgotPassword(email.trim())
      setDone(true)
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Request failed')
    } finally {
      setBusy(false)
    }
  }

  return (
    <AuthShell>
      <h1 className="text-xl font-semibold tracking-tight text-gray-900 dark:text-white sm:text-2xl">
        Reset password
      </h1>
      <p className="mt-2 text-sm text-gray-500 dark:text-gray-400">
        We will email a reset link if that address has an account and mail is configured.
      </p>
      {done ? (
        <p className="mt-6 text-sm text-gray-700 dark:text-gray-200">
          If an account exists, a reset email is on the way.{' '}
          <Link to="/login" className="font-medium text-brand-600 dark:text-brand-400">
            Back to sign in
          </Link>
        </p>
      ) : (
        <form onSubmit={onSubmit} className="mt-6 space-y-4">
          <div>
            <label htmlFor="forgot-email" className="mb-1.5 block text-sm font-medium text-gray-700 dark:text-gray-300">Email</label>
            <div className="relative">
              <Mail className="pointer-events-none absolute top-1/2 left-3 h-4 w-4 -translate-y-1/2 text-gray-400" aria-hidden />
              <input
                id="forgot-email"
                type="email"
                required
                autoComplete="email"
                value={email}
                onChange={(e) => setEmail(e.target.value)}
                className={inputClass}
              />
            </div>
          </div>
          {error && (
            <p className="text-sm text-error-500" role="alert">
              {error}
            </p>
          )}
          <button
            type="submit"
            disabled={busy}
            className="flex h-11 w-full items-center justify-center rounded-lg bg-brand-500 text-sm font-semibold text-white shadow-[0_1px_2px_rgba(70,95,255,0.2)] disabled:opacity-60"
          >
            {busy ? 'Sending…' : 'Send reset link'}
          </button>
        </form>
      )}
    </AuthShell>
  )
}

export function ResetPasswordPage() {
  const nav = useNavigate()
  const [token] = useState(() => {
    try {
      return new URLSearchParams(window.location.search).get('token') || ''
    } catch {
      return ''
    }
  })
  useEffect(() => {
    // Keep the reset token out of browser history / referrers after reading
    // it (same as invite/setup tokens).
    try {
      const url = new URL(window.location.href)
      if (url.searchParams.has('token')) {
        url.searchParams.delete('token')
        window.history.replaceState(null, '', url)
      }
    } catch {
      /* ignore */
    }
  }, [])
  const [password, setPassword] = useState('')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)

  const onSubmit = async (e: FormEvent) => {
    e.preventDefault()
    if (busy) return
    if (!token) {
      setError('Missing reset token')
      return
    }
    setBusy(true)
    setError('')
    try {
      await api.resetPassword(token, password)
      void nav({ to: '/login' })
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Reset failed')
    } finally {
      setBusy(false)
    }
  }

  return (
    <AuthShell>
      <h1 className="text-xl font-semibold tracking-tight text-gray-900 dark:text-white sm:text-2xl">
        Choose a new password
      </h1>
      <form onSubmit={onSubmit} className="mt-6 space-y-4">
        <div>
          <label htmlFor="reset-password" className="mb-1.5 block text-sm font-medium text-gray-700 dark:text-gray-300">New password</label>
          <div className="relative">
            <Lock className="pointer-events-none absolute top-1/2 left-3 h-4 w-4 -translate-y-1/2 text-gray-400" aria-hidden />
            <input
              id="reset-password"
              type="password"
              required
              autoComplete="new-password"
              minLength={8}
              value={password}
              onChange={(e) => setPassword(e.target.value)}
              className={inputClass}
            />
          </div>
        </div>
        {error && <p className="text-sm text-error-500">{error}</p>}
        <button
          type="submit"
          disabled={busy || !token}
          className="flex h-11 w-full items-center justify-center rounded-lg bg-brand-500 text-sm font-semibold text-white shadow-[0_1px_2px_rgba(70,95,255,0.2)] disabled:opacity-60"
        >
          {busy ? 'Saving…' : 'Update password'}
        </button>
      </form>
    </AuthShell>
  )
}
