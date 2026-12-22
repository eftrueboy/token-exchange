import { useCallback, useEffect, useState } from 'react'
import {
    Alert,
    Button,
    Card,
    Drawer,
    Select,
    Space,
    Table,
    Tag,
    Typography,
} from 'antd'
import type { ColumnsType } from 'antd/es/table'
import { ReloadOutlined } from '@ant-design/icons'
import { fetchUsageEvents } from '../api/admin'
import type { UsageEvent } from '../types/admin'

function fmtTime(iso: string) {
    const d = new Date(iso)
    return Number.isNaN(d.getTime()) ? iso : d.toLocaleString()
}

function sourceColor(s: string) {
    if (s === 'actual') return 'green'
    if (s === 'estimated') return 'blue'
    return 'orange'
}

interface UsageNumbers {
    prompt: number
    completion: number
    total: number
    reasoning: number
}

function extractUsage(details: Record<string, unknown> | null | undefined): UsageNumbers {
    const d = (details ?? {}) as Record<string, any>
    const ctd = (d.completion_tokens_details ?? {}) as Record<string, any>
    return {
        prompt: Number(d.prompt_tokens ?? 0) || 0,
        completion: Number(d.completion_tokens ?? 0) || 0,
        total: Number(d.total_tokens ?? 0) || 0,
        reasoning: Number(ctd.reasoning_tokens ?? 0) || 0,
    }
}

export default function UsagePage() {
    const [limit, setLimit] = useState(50)
    const [loading, setLoading] = useState(false)
    const [error, setError] = useState<string | null>(null)
    const [rows, setRows] = useState<UsageEvent[]>([])
    const [active, setActive] = useState<UsageEvent | null>(null)

    const load = useCallback(async (l: number) => {
        setLoading(true)
        setError(null)
        try {
            const res = await fetchUsageEvents(l)
            setRows(res.data ?? [])
        } catch (e) {
            setError(e instanceof Error ? e.message : '加载 Usage Events 失败')
        } finally {
            setLoading(false)
        }
    }, [])

    useEffect(() => {
        load(limit)
    }, [limit, load])

    const columns: ColumnsType<UsageEvent> = [
        {
            title: '时间',
            dataIndex: 'created_at',
            width: 180,
            render: (v: string) => fmtTime(v),
        },
        {
            title: '来源',
            dataIndex: 'usage_source',
            width: 100,
            render: (v: string) => <Tag color={sourceColor(v)}>{v}</Tag>,
        },
        { title: '事件类型', dataIndex: 'event_type', width: 110 },
        { title: '资源模型', dataIndex: 'resource_id', width: 110 },
        {
            title: 'Prompt',
            width: 90,
            render: (_, r) => extractUsage(r.usage_details).prompt,
        },
        {
            title: 'Completion',
            width: 110,
            render: (_, r) => extractUsage(r.usage_details).completion,
        },
        {
            title: 'Reasoning',
            width: 100,
            render: (_, r) => extractUsage(r.usage_details).reasoning,
        },
        {
            title: 'Total',
            width: 90,
            render: (_, r) => extractUsage(r.usage_details).total,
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
                    用量事件（Usage Events）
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
                    rowKey="event_id"
                    loading={loading}
                    columns={columns}
                    dataSource={rows}
                    pagination={{ pageSize: 10, showSizeChanger: true }}
                    scroll={{ x: 1200 }}
                    onRow={(record) => ({
                        onClick: () => setActive(record),
                        style: { cursor: 'pointer' },
                    })}
                />
            </Card>

            <Drawer
                width={620}
                title="Usage Event 详情"
                open={!!active}
                onClose={() => setActive(null)}
            >
                {active && (
                    <Space direction="vertical" size={12} style={{ width: '100%' }}>
                        <div>
                            <Typography.Text type="secondary">event_id：</Typography.Text>
                            <Typography.Text copyable>{active.event_id}</Typography.Text>
                        </div>
                        <div>
                            <Typography.Text type="secondary">request_id：</Typography.Text>
                            <Typography.Text copyable>{active.request_id}</Typography.Text>
                        </div>
                        <div>
                            <Typography.Text type="secondary">attempt_id：</Typography.Text>
                            <Typography.Text copyable>{active.attempt_id}</Typography.Text>
                        </div>
                        <div>
                            <Typography.Text type="secondary">usage_source：</Typography.Text>
                            <Tag color={sourceColor(active.usage_source)}>{active.usage_source}</Tag>
                        </div>
                        <div>
                            <Typography.Text type="secondary">usage_details 原始 JSON：</Typography.Text>
                            <pre
                                style={{
                                    marginTop: 8,
                                    padding: 12,
                                    background: '#0f172a',
                                    color: '#e2e8f0',
                                    borderRadius: 8,
                                    overflow: 'auto',
                                    fontSize: 12,
                                }}
                            >
                {JSON.stringify(active.usage_details, null, 2)}
              </pre>
                        </div>
                    </Space>
                )}
            </Drawer>
        </Space>
    )
}