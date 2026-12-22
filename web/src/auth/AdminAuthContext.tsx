import { createContext, useContext, useState, useCallback, type ReactNode } from 'react'
import { getAdminToken, setAdminToken as saveToken, clearAdminToken } from '../api/client'

interface AuthContextValue {
    token: string | null
    isAuthenticated: boolean
    login: (token: string) => void
    logout: () => void
}

const AuthContext = createContext<AuthContextValue | null>(null)

export function AdminAuthProvider({ children }: { children: ReactNode }) {
    const [token, setToken] = useState<string | null>(() => getAdminToken())

    const login = useCallback((newToken: string) => {
        saveToken(newToken)
        setToken(newToken)
    }, [])

    const logout = useCallback(() => {
        clearAdminToken()
        setToken(null)
    }, [])

    return (
        <AuthContext.Provider value={{ token, isAuthenticated: !!token, login, logout }}>
            {children}
        </AuthContext.Provider>
    )
}

export function useAdminAuth() {
    const ctx = useContext(AuthContext)
    if (!ctx) throw new Error('useAdminAuth must be used within AdminAuthProvider')
    return ctx
}