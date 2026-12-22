import { useCallback, useEffect, useState } from 'react'
import {
    Alert,
    Button,
    Card,
    Col,
    Empty,
    Row,
    Segmented,
    Space,
    Spin,
    Statistic,
    Tag,
    Typography,
} from 'antd'
import { ReloadOutlined } from '@ant-design/icons'
import ReactECharts from 'echarts-for-react'
import { fetchOverview, fetchTimeseries } from '../api/admin'
import type { Overview, TimeseriesPoint } from '../types/admin'

const { Title, Text } = Typography

function formatBucket(iso: string) {
    const d = new Date(iso)
    if (Number.isNaN(d.getTime())) return iso
    const pad = (n: number) => String(n).padStart(2, '0')
    return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:00`
}

export default function DashboardPage() {
    const [loading, setLoading] = useState(true)
    const [error, setError] = useState<string | null>(null)
    const [overview, setOverview] = useState<Overview | null>(null)
    const [points, setPoints] = useState<TimeseriesPoint[]>([])
    const [hours, setHours] = useState<number>(24)

    const load = useCallback(async (h: number) => {
        setLoading(true)
        setError(null)
        try {
            const [ov, ts] = await Promise.all([fetchOverview(), fetchTimeseries(h)])
            setOverview(ov)
            setPoints(ts.data ?? [])
        } catch (e) {
            setError(e instanceof Error ? e.message : '加载 Dashboard 数据失败')
        } finally {
            setLoading(false)
        }
    }, [])

    useEffect(() => {
        load(hours)
    }, [hours, load])

    const trendOption = {
        tooltip: { trigger: 'axis' },
        legend: { data: ['请求数', '错误数', '平均延迟(ms)'] },
        grid: { left: 48, right: 56, top: 44, bottom: 36 },
        xAxis: {
            type: 'category',
            data: points.map((p) => formatBucket(p.bucket)),
            axisLabel: { rotate: points.length > 12 ? 30 : 0 },
        },
        yAxis: [
            { type: 'value', name: '请求数', minInterval: 1 },
            { type: 'value', name: '延迟(ms)' },
        ],
        series: [
            {
                name: '请求数',
                type: 'bar',
                barMaxWidth: 28,
                data: points.map((p) => p.requests),
                itemStyle: { color: '#1677ff' },
            },
            {
                name: '错误数',
                type: 'line',
                smooth: true,
                data: points.map((p) => p.errors),
                itemStyle: { color: '#ff4d4f' },
            },
            {
                name: '平均延迟(ms)',
                type: 'line',
                yAxisIndex: 1,
                smooth: true,
                data: points.map((p) => Number(p.avg_latency_ms.toFixed(1))),
                itemStyle: { color: '#faad14' },
            },
        ],
    }

    const sourceDist = overview?.usage_source_dist ?? {}
    const sourceData = Object.entries(sourceDist).map(([name, value]) => ({ name, value }))

    const sourceOption = {
        tooltip: { trigger: 'item' },
        legend: { bottom: 0 },
        series: [
            {
                type: 'pie',
                radius: ['45%', '72%'],
                avoidLabelOverlap: true,
                label: { formatter: '{b}: {c} ({d}%)' },
                data: sourceData,
            },
        ],
    }

    if (loading && !overview) {
        return (
            <Card>
                <div style={{ display: 'flex', justifyContent: 'center', padding: 48 }}>
                    <Spin size="large" />
                </div>
            </Card>
        )
    }

    return (
        <Space direction="vertical" size={16} style={{ width: '100%' }}>
            <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
                <div>
                    <Title level={4} style={{ margin: 0 }}>
                        Dashboard 总览
                    </Title>
                    <Text type="secondary">数据直接来自 PostgreSQL 事实表，不依赖内存计数器</Text>
                </div>
                <Space>
                    <Segmented
                        value={hours}
                        options={[
                            { label: '24 小时', value: 24 },
                            { label: '7 天', value: 168 },
                        ]}
                        onChange={(v) => setHours(Number(v))}
                    />
                    <Button icon={<ReloadOutlined />} onClick={() => load(hours)} loading={loading}>
                        刷新
                    </Button>
                </Space>
            </div>

            {error && <Alert type="error" showIcon message={error} />}

            <Row gutter={[16, 16]}>
                <Col xs={24} sm={12} lg={6}>
                    <Card>
                        <Statistic title="总请求数" value={overview?.total_requests ?? 0} />
                        <div style={{ marginTop: 8 }}>
                            <Tag color="green">成功 {overview?.success_requests ?? 0}</Tag>
                            <Tag color="red">失败 {overview?.error_requests ?? 0}</Tag>
                        </div>
                    </Card>
                </Col>

                <Col xs={24} sm={12} lg={6}>
                    <Card>
                        <Statistic
                            title="成功率"
                            value={Number((overview?.success_rate ?? 0).toFixed(2))}
                            suffix="%"
                        />
                        <div style={{ marginTop: 8 }}>
                            <Text type="secondary">
                                P95 延迟：{Number((overview?.p95_latency_ms ?? 0).toFixed(1))} ms
                            </Text>
                        </div>
                    </Card>
                </Col>

                <Col xs={24} sm={12} lg={6}>
                    <Card>
                        <Statistic
                            title="平均延迟"
                            value={Number((overview?.avg_latency_ms ?? 0).toFixed(1))}
                            suffix="ms"
                        />
                        <div style={{ marginTop: 8 }}>
                            <Text type="secondary">
                                模型 {overview?.model_count ?? 0} / Provider {overview?.provider_count ?? 0}
                            </Text>
                        </div>
                    </Card>
                </Col>

                <Col xs={24} sm={12} lg={6}>
                    <Card>
                        <Statistic title="Token 总消耗" value={overview?.total_tokens ?? 0} />
                        <div style={{ marginTop: 8 }}>
                            <Tag>Prompt {overview?.prompt_tokens ?? 0}</Tag>
                            <Tag>Completion {overview?.completion_tokens ?? 0}</Tag>
                            <Tag color="purple">Reasoning {overview?.reasoning_tokens ?? 0}</Tag>
                        </div>
                    </Card>
                </Col>
            </Row>

            <Row gutter={[16, 16]}>
                <Col xs={24} lg={16}>
                    <Card title={`请求与延迟趋势（最近 ${hours === 24 ? '24 小时' : '7 天'}）`}>
                        {points.length === 0 ? (
                            <Empty
                                description="当前时间段暂无请求记录。先到 Playground 发一次请求，或切换到 7 天查看历史数据。"
                                style={{ padding: 32 }}
                            />
                        ) : (
                            <ReactECharts option={trendOption} style={{ height: 320 }} notMerge />
                        )}
                    </Card>
                </Col>

                <Col xs={24} lg={8}>
                    <Card title="Usage Source 分布" style={{ marginBottom: 16 }}>
                        {sourceData.length === 0 ? (
                            <Empty description="暂无 Usage Event" style={{ padding: 16 }} />
                        ) : (
                            <ReactECharts option={sourceOption} style={{ height: 180 }} notMerge />
                        )}
                    </Card>

                    <Card title="Provider / 模型">
                        <Space direction="vertical" size={8} style={{ width: '100%' }}>
                            <div style={{ display: 'flex', justifyContent: 'space-between' }}>
                                <Text>启用模型别名</Text>
                                <Text strong>{overview?.model_count ?? 0}</Text>
                            </div>
                            <div style={{ display: 'flex', justifyContent: 'space-between' }}>
                                <Text>Provider 数量</Text>
                                <Text strong>{overview?.provider_count ?? 0}</Text>
                            </div>
                            <div style={{ marginTop: 8 }}>
                                {Object.entries(sourceDist).map(([k, v]) => (
                                    <Tag
                                        key={k}
                                        color={k === 'actual' ? 'green' : k === 'unknown' ? 'orange' : 'blue'}
                                    >
                                        {k}: {v}
                                    </Tag>
                                ))}
                            </div>
                        </Space>
                    </Card>
                </Col>
            </Row>
        </Space>
    )
}