import React from 'react'
import ReactDOM from 'react-dom/client'
import { ConfigProvider } from 'antd'
import zhCN from 'antd/locale/zh_CN'
import App from './App'
import { AdminAuthProvider } from './auth/AdminAuthContext'
import './index.css'

ReactDOM.createRoot(document.getElementById('root')!).render(
    <React.StrictMode>
        <ConfigProvider locale={zhCN}>
            <AdminAuthProvider>
                <App />
            </AdminAuthProvider>
        </ConfigProvider>
    </React.StrictMode>,
)