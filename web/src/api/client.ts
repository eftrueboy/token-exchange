const TOKEN_KEY = 'token_exchange_admin_token'

export function getAdminToken(): string | null {
    return localStorage.getItem(TOKEN_KEY)
}

export function setAdminToken(token: string) {
    localStorage.setItem(TOKEN_KEY, token)
}

export function clearAdminToken() {
    localStorage.removeItem(TOKEN_KEY)
}

export class ApiError extends Error {
    status: number
    constructor(message: string, status: number) {
        super(message)
        this.status = status
    }
}

export async function verifyAdminToken(token: string): Promise<boolean> {
    try {
        const res = await fetch('/admin/overview', {
            headers: { 'X-Admin-Token': token },
        })
        return res.ok
    } catch {
        return false
    }
}

export async function adminFetch<T>(path: string, options: RequestInit = {}): Promise<T> {
    const token = getAdminToken()
    const headers = new Headers(options.headers)
    headers.set('Content-Type', 'application/json')
    if (token) {
        headers.set('X-Admin-Token', token)
    }

    const res = await fetch(path, { ...options, headers })

    if (!res.ok) {
        let message = res.statusText
        try {
            const data = await res.json()
            message = data?.error?.message || data?.error || JSON.stringify(data)
        } catch {
            // ignore
        }
        throw new ApiError(String(message), res.status)
    }

    return res.json() as Promise<T>
}