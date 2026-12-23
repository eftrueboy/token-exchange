export class ApiError extends Error {
    status: number
    constructor(message: string, status: number) {
        super(message)
        this.status = status
    }
}

async function parseErrorMessage(res: Response): Promise<string> {
    let message = res.statusText
    try {
        const data = await res.json()
        message = data?.error?.message || data?.error || JSON.stringify(data)
    } catch {
        // ignore
    }
    return String(message)
}

async function assertOk(res: Response): Promise<void> {
    if (!res.ok) {
        throw new ApiError(await parseErrorMessage(res), res.status)
    }
}

export async function adminLogin(token: string): Promise<void> {
    const res = await fetch('/admin/login', {
        method: 'POST',
        credentials: 'include',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ token }),
    })
    await assertOk(res)
}

export async function adminLogout(): Promise<void> {
    const res = await fetch('/admin/logout', {
        method: 'POST',
        credentials: 'include',
    })
    await assertOk(res)
}

export async function checkAdminSession(): Promise<boolean> {
    try {
        const res = await fetch('/admin/session', {
            credentials: 'include',
        })
        return res.ok
    } catch {
        return false
    }
}

export async function adminFetch<T>(path: string, options: RequestInit = {}): Promise<T> {
    const headers = new Headers(options.headers)
    headers.set('Content-Type', 'application/json')

    const res = await fetch(path, { ...options, headers, credentials: 'include' })
    await assertOk(res)

    return res.json() as Promise<T>
}
