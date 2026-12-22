import { useCallback, useEffect, useState } from 'react'
import {
    Alert,
    Button,
    Card,
    Descriptions,
    Drawer,
    Select,
    Space,
    Table,
    Tag,
    Typography,
} from 'antd'
import type { ColumnsType } from 'antd/es/table'
import { ReloadOutlined } from '@ant-design/icons'
import { fetchRequests } from '../api/admin'
import type { RequestLog } from '../types/admin'

function fmtTime(iso: string) {
    const d = new Date(iso)
    return Number.isNaN(d.getTime()) ? iso : d.toLocaleString()
}

export default function RequestsPage() {
    const [limit, setLimit] = useState(50)
    const [loading, setLoading] = useState(false)
    const [error, setError] = useState<string | null>(null)
    const [rows, setRows] = useState<RequestLog[]>([])
    const [active, setActive] = useState<RequestLog | null>(null)

    const load = useCallback(async (l: number) => {
        setLoading(true)
        setError(null)
        try {
            const res = await fetchRequests(l)
            setRows(res.data ?? [])
        } catch (e) {
            setError(e instanceof Error ? e.message : '加载请求日志失败')
        } finally {
            setLoading(false)
        }
    }, [])

    useEffect(() => {
        load(limit)
    }, [limit, load])

    const columns: ColumnsType<RequestLog> = [
        {
            title: '时间',
            dataIndex: 'created_at',
            width: 180,
            render: (v: string) => fmtTime(v),
        },
        {
            title: '状态',
            dataIndex: 'status',
            width: 90,
            render: (v: string) => <Tag color={v === 'success' ? 'green' : 'red'}>{v}</Tag>,
        },
        { title: '模型别名', dataIndex: 'model_alias', width: 140 },
        { title: 'Provider', dataIndex: 'provider', width: 110 },
        { title: '上游模型', dataIndex: 'upstream_model', width: 120 },
        {
            title: 'HTTP',
            dataIndex: 'http_status',
            width: 80,
        },
        {
            title: '延迟(ms)',
            dataIndex: 'latency_ms',
            width: 100,
            sorter: (a, b) => a.latency_ms - b.latency_ms,
        },
        { title: 'API Key', dataIndex: 'api_key_id', width: 120 },
        {
            title: 'Request ID',
            dataIndex: 'request_id',
            render: (v: string) => <Typography.Text copyable>{v}</Typography.Text>,
        },
    ]

    return (
        <Space direction="vertical" size={16} style={{ width: '100%' }}>
            <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
                <Typography.Title level={4} style={{ margin: 0 }}>
                    请求日志（Request Logs）
                </Typography.Title>
                <Space>
                    <Select
                        value={limit}
                        style={{ width: 120 }}
                        options={[
                            { label: '最近 20 条', value: 20 },
                            { label: '最近 50 条', value: 50 },
                            { label: '最近 100 条', value: 100 },
                            { label: '最近 200 条', value: 200 },
                        ]}
                        onChange={setLimit}
                    />
                    <Button icon={<ReloadOutlined />} loading={loading} onClick={() => load(limit)}>
                        刷新
                    </Button>
                </Space>
            </div>

            {error && <Alert type="error" showIcon message={error} />}

            <Card>
                <Table
                    rowKey="request_id"
                    loading={loading}
                    columns={columns}
                    dataSource={rows}
                    pagination={{ pageSize: 10, showSizeChanger: true }}
                    scroll={{ x: 1100 }}
                    onRow={(record) => ({
                        onClick: () => setActive(record),
                        style: { cursor: 'pointer' },
                    })}
                />
            </Card>

            <Drawer
                width={560}
                title="请求详情"
                open={!!active}
                onClose={() => setActive(null)}
            >
                {active && (
                    <Descriptions column={1} bordered size="small">
                        <Descriptions.Item label="request_id">{active.request_id}</Descriptions.Item>
                        <Descriptions.Item label="attempt_id">{active.attempt_id}</Descriptions.Item>
                        <Descriptions.Item label="tenant_id">{active.tenant_id}</Descriptions.Item>
                        <Descriptions.Item label="user_id">{active.user_id}</Descriptions.Item>
                        <Descriptions.Item label="api_key_id">{active.api_key_id}</Descriptions.Item>
                        <Descriptions.Item label="model_alias">{active.model_alias}</Descriptions.Item>
                        <Descriptions.Item label="provider">{active.provider}</Descriptions.Item>
                        <Descriptions.Item label="upstream_model">{active.upstream_model}</Descriptions.Item>
                        <Descriptions.Item label="status">
                            <Tag color={active.status === 'success' ? 'green' : 'red'}>{active.status}</Tag>
                        </Descriptions.Item>
                        <Descriptions.Item label="http_status">{active.http_status}</Descriptions.Item>
                        <Descriptions.Item label="latency_ms">{active.latency_ms}</Descriptions.Item>
                        <Descriptions.Item label="error_code">{active.error_code || '-'}</Descriptions.Item>
                        <Descriptions.Item label="created_at">{fmtTime(active.created_at)}</Descriptions.Item>
                    </Descriptions>
                )}
            </Drawer>
        </Space>
    )
}