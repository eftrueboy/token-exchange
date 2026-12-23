import { Layout, Menu, Button, Typography, Tag, message } from 'antd'
import { Outlet, useLocation, useNavigate } from 'react-router-dom'
import {
    DashboardOutlined,
    ApiOutlined,
    FileSearchOutlined,
    BarChartOutlined,
    SettingOutlined,
    LogoutOutlined,
} from '@ant-design/icons'
import { useAdminAuth } from '../auth/AdminAuthContext'

const { Header, Sider, Content } = Layout

const menuItems = [
    { key: '/dashboard', icon: <DashboardOutlined />, label: 'Dashboard' },
    { key: '/playground', icon: <ApiOutlined />, label: 'Playground' },
    { key: '/requests', icon: <FileSearchOutlined />, label: 'Requests' },
    { key: '/usage', icon: <BarChartOutlined />, label: 'Usage' },
    { key: '/models', icon: <SettingOutlined />, label: 'Models & Providers' },
]

export default function AdminLayout() {
    const navigate = useNavigate()
    const location = useLocation()
    const { logout } = useAdminAuth()

    const selectedKey =
        menuItems.find((item) => location.pathname.startsWith(item.key))?.key || '/dashboard'

    return (
        <Layout style={{ minHeight: '100vh' }}>
            <Sider width={220} theme="dark">
                <div style={{ color: '#fff', padding: '18px 16px', fontWeight: 600, fontSize: 15 }}>
                    Token Exchange
                    <div style={{ fontSize: 12, opacity: 0.65, fontWeight: 400 }}>
                        LLM Gateway Console
                    </div>
                </div>
                <Menu
                    theme="dark"
                    mode="inline"
                    selectedKeys={[selectedKey]}
                    items={menuItems}
                    onClick={({ key }) => navigate(key)}
                />
            </Sider>

            <Layout>
                <Header
                    style={{
                        background: '#fff',
                        borderBottom: '1px solid #f0f0f0',
                        display: 'flex',
                        alignItems: 'center',
                        justifyContent: 'space-between',
                        padding: '0 24px',
                    }}
                >
                    <Typography.Title level={4} style={{ margin: 0 }}>
                        LLM Gateway 管理控制台
                    </Typography.Title>
                    <div style={{ display: 'flex', alignItems: 'center', gap: 12 }}>
                        <Tag color="green">M1</Tag>
                        <Button
                            icon={<LogoutOutlined />}
                            onClick={async () => {
                                try {
                                    await logout()
                                } catch {
                                    message.error('退出请求失败，已清除本地会话状态')
                                } finally {
                                    navigate('/login')
                                }
                            }}
                        >
                            退出
                        </Button>
                    </div>
                </Header>

                <Content style={{ padding: 24, background: '#f5f7fa' }}>
                    <Outlet />
                </Content>
            </Layout>
        </Layout>
    )
}