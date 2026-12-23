import {
    createContext,
    useContext,
    useState,
    useEffect,
    useCallback,
    type ReactNode,
} from 'react'
import { adminLogin, adminLogout, checkAdminSession } from '../api/client'

interface AuthContextValue {
    isAuthenticated: boolean
    isLoading: boolean
    login: (token: string) => Promise<void>
    logout: () => Promise<void>
}

const AuthContext = createContext<AuthContextValue | null>(null)

export function AdminAuthProvider({ children }: { children: ReactNode }) {
    const [isAuthenticated, setIsAuthenticated] = useState(false)
    const [isLoading, setIsLoading] = useState(true)

    useEffect(() => {
        let active = true
        checkAdminSession()
            .then((ok) => {
                if (active) setIsAuthenticated(ok)
            })
            .finally(() => {
                if (active) setIsLoading(false)
            })
        return () => {
            active = false
        }
    }, [])

    const login = useCallback(async (token: string) => {
        await adminLogin(token)
        setIsAuthenticated(true)
    }, [])

    const logout = useCallback(async () => {
        try {
            await adminLogout()
        } finally {
            setIsAuthenticated(false)
        }
    }, [])

    return (
        <AuthContext.Provider value={{ isAuthenticated, isLoading, login, logout }}>
            {children}
        </AuthContext.Provider>
    )
}

export function useAdminAuth() {
    const ctx = useContext(AuthContext)
    if (!ctx) throw new Error('useAdminAuth must be used within AdminAuthProvider')
    return ctx
}
