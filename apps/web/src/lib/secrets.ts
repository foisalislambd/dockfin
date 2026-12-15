/** Keys that should stay masked in the Environment Variables UI. */
export function isSecretEnvKey(key: string): boolean {
  const k = key.trim().toUpperCase()
  if (!k) return false
  if (
    k.startsWith('SERVICE_PASSWORD_') ||
    k.startsWith('SERVICE_BASE64_') ||
    k.startsWith('SERVICE_HEX_') ||
    k.startsWith('SERVICE_USER_')
  ) {
    return true
  }
  // URL / FQDN pairs are public — unless the value itself carries credentials
  // (see isSecretEnvValue, which callers should also check).
  if (k.startsWith('SERVICE_URL_') || k.startsWith('SERVICE_FQDN_')) {
    return false
  }
  return (
    k.includes('PASSWORD') ||
    k.includes('PASSWD') ||
    k.includes('SECRET') ||
    k.includes('TOKEN') ||
    k.includes('PRIVATE') ||
    k.includes('CREDENTIAL') ||
    k.includes('PASSPHRASE') ||
    /(^|_)(API[_-]?KEY|ACCESS[_-]?KEY|AUTH[_-]?KEY|PRIVATE[_-]?KEY|SIGNING[_-]?KEY|ENCRYPTION[_-]?KEY|SSH[_-]?KEY|CLIENT[_-]?KEY|MASTER[_-]?KEY)(_|$)/.test(k) ||
    /(^|_)(AWS_SECRET|CLIENT_SECRET|WEBHOOK_SECRET)(_|$)/.test(k) ||
    /(^|_)(DSN|DATABASE_URL|REDIS_URL|MONGO(_DB)?_URI|AMQP_URL|SMTP_URL)(_|$)/.test(k) ||
    /(^|_)(JWT|BEARER|SESSION|COOKIE|SALT|OTP|MNEMONIC|SEED_PHRASE|AUTH)(_|$)/.test(k)
  )
}

/**
 * Value-based detection: a connection string with embedded credentials or a
 * PEM block is secret whatever the key is called (e.g. DATABASE_URL under a
 * custom name, or a SERVICE_URL_* that embeds basic-auth credentials).
 */
export function isSecretEnvValue(value: string | undefined | null): boolean {
  const v = (value || '').trim()
  if (!v) return false
  if (/-----BEGIN [A-Z ]*PRIVATE KEY-----/.test(v)) return true
  // scheme://user:password@host
  if (/^[a-z][a-z0-9+.-]*:\/\/[^/@\s:]+:[^/@\s]+@/i.test(v)) return true
  return false
}

export function isSecretEnv(key: string, value?: string | null): boolean {
  return isSecretEnvKey(key) || isSecretEnvValue(value)
}
