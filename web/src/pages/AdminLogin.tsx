import { useState } from 'react'
import { Card, Form, Input, Button, Typography, Alert, message } from 'antd'
import { LockOutlined, SafetyOutlined } from '@ant-design/icons'
import { useNavigate } from 'react-router-dom'
import { checkAdminToken } from '../api/admin'
import { useAdminAuth } from '../auth/AdminAuthContext'

export default function AdminLogin() {
    const navigate = useNavigate()
    const { login } = useAdminAuth()
    const [loading, setLoading] = useState(false)
    const [error, setError] = useState<string | null>(null)

    const onFinish = async (values: { token: string }) => {
        setLoading(true)
        setError(null)
        try {
            const ok = await checkAdminToken(values.token)
            if (!ok) {
                setError('Admin Token 无效，请检查后重试')
                return
            }
            login(values.token)
            message.success('登录成功')
            navigate('/dashboard', { replace: true })
        } catch {
            setError('无法连接网关，请确认 gateway 已启动')
        } finally {
            setLoading(false)
        }
    }

    return (
        <div
            style={{
                minHeight: '100vh',
                display: 'flex',
                alignItems: 'center',
                justifyContent: 'center',
                background: 'linear-gradient(135deg, #0f172a 0%, #1e293b 100%)',
            }}
        >
            <Card style={{ width: 420, borderRadius: 12 }}>
                <Typography.Title level={3} style={{ marginBottom: 4 }}>
                    Token Exchange Console
                </Typography.Title>
                <Typography.Paragraph type="secondary" style={{ marginBottom: 24 }}>
                    请输入管理员令牌（ADMIN_TOKEN）进入控制台
                </Typography.Paragraph>

                {error && <Alert type="error" message={error} showIcon style={{ marginBottom: 16 }} />}

                <Form layout="vertical" onFinish={onFinish} initialValues={{ token: '' }}>
                    <Form.Item
                        label="Admin Token"
                        name="token"
                        rules={[{ required: true, message: '请输入 Admin Token' }]}
                    >
                        <Input.Password
                            prefix={<SafetyOutlined />}
                            placeholder="例如：change-me"
                            size="large"
                        />
                    </Form.Item>
                    <Form.Item style={{ marginBottom: 0 }}>
                        <Button
                            type="primary"
                            htmlType="submit"
                            loading={loading}
                            icon={<LockOutlined />}
                            size="large"
                            block
                        >
                            进入控制台
                        </Button>
                    </Form.Item>
                </Form>
            </Card>
        </div>
    )
}