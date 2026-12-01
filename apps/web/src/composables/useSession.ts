export interface MemberSummary {
  id: string
  email: string
  status: string
  createdAt: string
}

// What POST /uc/register and POST /uc/login answer: the opaque session
// token plus the Member the session belongs to.
export interface AuthTicket {
  token: string
  member: MemberSummary
}

// The Member session (ADR-0006): an opaque per-device session token
// carried by the access-auth-token header. The token lives in a cookie so
// the server render and the client agree on the session state, replacing
// the legacy localStorage TOKEN/MEMBER pair. The legacy interceptor's
// implicit redirect on auth failure is dead — session-gated navigation
// happens only through the explicit `member` route middleware.
const TOKEN_COOKIE = 'access-auth-token'

export function useSession() {
  const token = useCookie(TOKEN_COOKIE, {
    // The api slides the 7-day window on use (ADR-0006); the cookie's
    // maxAge only stops the browser from outliving the session.
    maxAge: 60 * 60 * 24 * 7,
    sameSite: 'lax',
    path: '/',
    // The token is a bearer credential: HTTPS only (audit issue #115).
    // Browsers treat localhost as a trustworthy origin, so the local
    // dev stack over http://localhost keeps working with Secure set.
    secure: true,
  })
  const member = useState<MemberSummary | null>('session:member', () => null)

  const loggedIn = computed(() => typeof token.value === 'string' && token.value !== '')

  // The login ticket calls this with the session token and the member
  // summary the api returns.
  function setSession(value: string, summary: MemberSummary): void {
    token.value = value
    member.value = summary
  }

  // clearSession only drops the client state. Revoking the session
  // server-side (POST /uc/logout) is the sign-in UI's job before it
  // calls this — useApi cannot live in here without a useApi ↔
  // useSession cycle.
  function clearSession(): void {
    token.value = null
    member.value = null
  }

  // restoreMember rehydrates the member summary after a reload
  // (audit issue #115): the token survives in the cookie but the
  // summary lives in per-load state, so without this the header fell
  // back to a generic label until the member visited a page that
  // happened to set it. One GET /uc/me when a token exists and the
  // summary is missing; repeat calls while a fetch is in flight
  // share it. Like clearSession it cannot use useApi (the cycle),
  // so it mirrors useApi's base choice and sends the token header
  // itself. A failed restore is silent: the header keeps its
  // fallback and the route middleware still gates on the token.
  let restoreInFlight: Promise<void> | null = null
  function restoreMember(): Promise<void> {
    if (member.value !== null || !token.value) {
      return Promise.resolve()
    }
    if (restoreInFlight !== null) {
      return restoreInFlight
    }
    restoreInFlight = (async () => {
      try {
        const config = useRuntimeConfig()
        const base = import.meta.server
          ? (config.apiBaseUrl || config.public.apiBaseUrl)
          : config.public.apiBaseUrl
        if (typeof base !== 'string' || base === '') {
          return
        }
        const response = await fetch(`${base}/uc/me`, {
          headers: { 'access-auth-token': token.value as string },
        })
        if (!response.ok) {
          return
        }
        member.value = (await response.json()) as MemberSummary
      } catch {
        // Unreachable api or a non-JSON answer: keep the fallback.
      } finally {
        restoreInFlight = null
      }
    })()
    return restoreInFlight
  }

  return { token, member, loggedIn, setSession, clearSession, restoreMember }
}
