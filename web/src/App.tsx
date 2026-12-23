import type { ReactNode } from 'react'
import { BrowserRouter, Routes, Route, Navigate } from 'react-router-dom'
import { Spin } from 'antd'
import { useAdminAuth } from './auth/AdminAuthContext'
import AdminLogin from './pages/AdminLogin'
import AdminLayout from './layouts/AdminLayout'
import DashboardPage from './pages/DashboardPage'
import PlaygroundPage from './pages/PlaygroundPage'
import RequestsPage from './pages/RequestsPage'
import UsagePage from './pages/UsagePage'
import ModelsPage from './pages/ModelsPage'

function RequireAuth({ children }: { children: ReactNode }) {
    const { isAuthenticated, isLoading } = useAdminAuth()
    if (isLoading) {
        return (
            <div
                style={{
                    minHeight: '100vh',
                    display: 'flex',
                    alignItems: 'center',
                    justifyContent: 'center',
                }}
            >
                <Spin size="large" />
            </div>
        )
    }
    if (!isAuthenticated) return <Navigate to="/login" replace />
    return <>{children}</>
}

export default function App() {
    return (
        <BrowserRouter>
            <Routes>
                <Route path="/login" element={<AdminLogin />} />
                <Route
                    path="/"
                    element={
                        <RequireAuth>
                            <AdminLayout />
                        </RequireAuth>
                    }
                >
                    <Route index element={<Navigate to="/dashboard" replace />} />
                    <Route path="dashboard" element={<DashboardPage />} />
                    <Route path="playground" element={<PlaygroundPage />} />
                    <Route path="requests" element={<RequestsPage />} />
                    <Route path="usage" element={<UsagePage />} />
                    <Route path="models" element={<ModelsPage />} />
                </Route>
                <Route path="*" element={<Navigate to="/dashboard" replace />} />
            </Routes>
        </BrowserRouter>
    )
}