import { useCallback, useEffect, useState } from 'react'
import {
    Alert,
    Button,
    Card,
    Col,
    Row,
    Space,
    Table,
    Tag,
    Typography,
} from 'antd'
import type { ColumnsType } from 'antd/es/table'
import { ReloadOutlined } from '@ant-design/icons'
import { fetchModels, fetchProviders } from '../api/admin'
import type { ModelAlias, ModelPrice, Provider } from '../types/admin'

export default function ModelsPage() {
    const [loading, setLoading] = useState(false)
    const [error, setError] = useState<string | null>(null)
    const [aliases, setAliases] = useState<ModelAlias[]>([])
    const [prices, setPrices] = useState<ModelPrice[]>([])
    const [providers, setProviders] = useState<Provider[]>([])

    const load = useCallback(async () => {
        setLoading(true)
        setError(null)
        try {
            const [m, p] = await Promise.all([fetchModels(), fetchProviders()])
            setAliases(m.aliases ?? [])
            setPrices(m.prices ?? [])
            setProviders(p.data ?? [])
        } catch (e) {
            setError(e instanceof Error ? e.message : '加载模型配置失败')
        } finally {
            setLoading(false)
        }
    }, [])

    useEffect(() => {
        load()
    }, [load])

    const aliasColumns: ColumnsType<ModelAlias> = [
        { title: '模型别名', dataIndex: 'alias', width: 160 },
        { title: 'Provider', dataIndex: 'provider', width: 130 },
        { title: '上游模型', dataIndex: 'upstream_model', width: 140 },
        { title: '优先级', dataIndex: 'priority', width: 90 },
        {
            title: '启用',
            dataIndex: 'enabled',
            width: 90,
            render: (v: boolean) => <Tag color={v ? 'green' : 'default'}>{v ? '启用' : '停用'}</Tag>,
        },
    ]

    const priceColumns: ColumnsType<ModelPrice> = [
        { title: '模型别名', dataIndex: 'model_alias', width: 160 },
        { title: '成本/输入(1M)', dataIndex: 'cost_input_per_1m', width: 140 },
        { title: '成本/输出(1M)', dataIndex: 'cost_output_per_1m', width: 140 },
        { title: '售价/输入(1M)', dataIndex: 'sell_input_per_1m', width: 140 },
        { title: '售价/输出(1M)', dataIndex: 'sell_output_per_1m', width: 140 },
        { title: '币种', dataIndex: 'currency', width: 90 },
    ]

    return (
        <Space direction="vertical" size={16} style={{ width: '100%' }}>
            <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
                <Typography.Title level={4} style={{ margin: 0 }}>
                    模型与 Provider（只读）
                </Typography.Title>
                <Button icon={<ReloadOutlined />} loading={loading} onClick={load}>
                    刷新
                </Button>
            </div>

            {error && <Alert type="error" showIcon message={error} />}

            <Row gutter={[16, 16]}>
                {providers.map((p) => (
                    <Col xs={24} md={12} key={p.name}>
                        <Card
                            title={
                                <Space>
                                    <span>{p.name}</span>
                                    <Tag color={p.enabled ? 'green' : 'default'}>
                                        {p.enabled ? '已启用' : '已停用'}
                                    </Tag>
                                </Space>
                            }
                        >
                            <Space direction="vertical" style={{ width: '100%' }}>
                                <div>
                                    <Typography.Text type="secondary">Base URL：</Typography.Text>
                                    <Typography.Text code>{p.base_url || '-'}</Typography.Text>
                                </div>
                                <div>
                                    <Typography.Text type="secondary">API Key 配置：</Typography.Text>
                                    <Tag color={p.key_configured ? 'green' : 'red'}>
                                        {p.key_configured ? '已配置（不展示明文）' : '未配置'}
                                    </Tag>
                                </div>
                                <div>
                                    <Typography.Text type="secondary">挂载模型：</Typography.Text>
                                    {(p.models ?? []).map((m) => (
                                        <Tag key={m} color="blue" style={{ marginTop: 4 }}>
                                            {m}
                                        </Tag>
                                    ))}
                                </div>
                            </Space>
                        </Card>
                    </Col>
                ))}
            </Row>

            <Card title="模型别名路由（model_aliases）">
                <Table
                    rowKey="alias"
                    loading={loading}
                    columns={aliasColumns}
                    dataSource={aliases}
                    pagination={false}
                    scroll={{ x: 700 }}
                />
            </Card>

            <Card title="模型价格配置（model_prices）">
                {prices.length === 0 ? (
                    <Typography.Text type="secondary">
                        价格表为空，M1 阶段仅保留表结构，暂不参与扣费；M3 账本阶段启用。
                    </Typography.Text>
                ) : (
                    <Table
                        rowKey={(r) => `${r.model_alias}-${r.currency}`}
                        loading={loading}
                        columns={priceColumns}
                        dataSource={prices}
                        pagination={false}
                        scroll={{ x: 900 }}
                    />
                )}
            </Card>
        </Space>
    )
}