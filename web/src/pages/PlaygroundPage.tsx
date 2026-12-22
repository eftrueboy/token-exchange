import { useRef, useState } from 'react'
import {
    Alert,
    Button,
    Card,
    Col,
    Divider,
    Form,
    Input,
    InputNumber,
    Row,
    Space,
    Switch,
    Tag,
    Typography,
    message,
} from 'antd'
import { ClearOutlined, SendOutlined, StopOutlined } from '@ant-design/icons'

const { Text, Paragraph } = Typography

type Role = 'user' | 'assistant'

interface CallMeta {
    status: string
    latencyMs?: number
    usage?: any
    usageSource?: string
    requestId?: string
    error?: string
}

interface Message {
    role: Role
    content: string
    reasoning?: string
    meta?: CallMeta
}

const DEMO_API_KEY = 'sk-demo-123456'
const DEMO_MODEL = 'chat-default'

export default function PlaygroundPage() {
    const [apiKey, setApiKey] = useState(DEMO_API_KEY)
    const [modelAlias, setModelAlias] = useState(DEMO_MODEL)
    const [stream, setStream] = useState(true)
    const [maxTokens, setMaxTokens] = useState(128)
    const [input, setInput] = useState('用一句话解释什么是 LLM Gateway。')

    const [messages, setMessages] = useState<Message[]>([])
    const [streaming, setStreaming] = useState<{ content: string; reasoning: string } | null>(null)
    const [sending, setSending] = useState(false)
    const [error, setError] = useState<string | null>(null)

    const abortRef = useRef<AbortController | null>(null)
    const streamRef = useRef({ content: '', reasoning: '' })

    const appendMessage = (m: Message) => setMessages((prev) => [...prev, m])

    const handleSend = async () => {
        const text = input.trim()
        if (!text) {
            message.warning('请输入内容')
            return
        }
        if (!apiKey.trim()) {
            message.warning('请输入 API Key')
            return
        }
        if (!modelAlias.trim()) {
            message.warning('请输入模型别名')
            return
        }

        setError(null)
        setSending(true)

        const userMsg: Message = { role: 'user', content: text }
        const history = [...messages, userMsg]
        setMessages(history)
        setInput('')

        const payloadMessages = history
            .filter((m) => m.role === 'user' || (m.role === 'assistant' && m.content))
            .map((m) => ({ role: m.role, content: m.content }))

        const payload: any = {
            model: modelAlias.trim(),
            messages: payloadMessages,
            max_tokens: maxTokens,
        }
        if (stream) payload.stream = true

        const controller = new AbortController()
        abortRef.current = controller
        const startTime = performance.now()

        try {
            const res = await fetch('/v1/chat/completions', {
                method: 'POST',
                headers: {
                    'Content-Type': 'application/json',
                    Authorization: `Bearer ${apiKey.trim()}`,
                },
                body: JSON.stringify(payload),
                signal: controller.signal,
            })

            if (!res.ok) {
                let msg = `HTTP ${res.status}`
                try {
                    const data = await res.json()
                    msg = data?.error?.message || data?.error || msg
                } catch {
                    const t = await res.text().catch(() => '')
                    if (t) msg = t
                }
                throw new Error(String(msg))
            }

            if (!stream) {
                const data = await res.json()
                const choice = data?.choices?.[0]?.message
                const latency = Math.round(performance.now() - startTime)
                appendMessage({
                    role: 'assistant',
                    content: choice?.content || '',
                    reasoning: choice?.reasoning_content || '',
                    meta: {
                        status: 'success',
                        latencyMs: latency,
                        usage: data?.usage,
                        usageSource: data?.usage ? 'actual' : 'unknown',
                        requestId: data?.id,
                    },
                })
                return
            }

            const reader = res.body?.getReader()
            if (!reader) throw new Error('响应体不可读，无法流式读取')

            const decoder = new TextDecoder()
            let buffer = ''
            streamRef.current = { content: '', reasoning: '' }
            setStreaming({ content: '', reasoning: '' })

            while (true) {
                const { done, value } = await reader.read()
                if (done) break
                buffer += decoder.decode(value, { stream: true })
                const lines = buffer.split('\n')
                buffer = lines.pop() || ''

                for (const rawLine of lines) {
                    const line = rawLine.trim()
                    if (!line.startsWith('data:')) continue
                    const dataStr = line.slice(5).trim()
                    if (!dataStr || dataStr === '[DONE]') continue
                    if (!dataStr.startsWith('{')) continue
                    try {
                        const obj = JSON.parse(dataStr)
                        const delta = obj?.choices?.[0]?.delta
                        if (delta?.content) streamRef.current.content += delta.content
                        if (delta?.reasoning_content) streamRef.current.reasoning += delta.reasoning_content
                        if (obj?.usage) {
                            // 最后一个 usage 块，暂存到 meta
                            ;(streamRef.current as any).usage = obj.usage
                        }
                        setStreaming({ ...streamRef.current })
                    } catch {
                        // 忽略无法解析的块
                    }
                }
            }

            const latency = Math.round(performance.now() - startTime)
            const finalContent = streamRef.current.content
            const finalReasoning = streamRef.current.reasoning
            const usage = (streamRef.current as any).usage
            setStreaming(null)
            appendMessage({
                role: 'assistant',
                content: finalContent,
                reasoning: finalReasoning,
                meta: {
                    status: 'success',
                    latencyMs: latency,
                    usage,
                    usageSource: usage ? 'actual' : 'unknown',
                },
            })
        } catch (e) {
            const aborted = controller.signal.aborted
            const latency = Math.round(performance.now() - startTime)
            setStreaming(null)

            if (aborted) {
                appendMessage({
                    role: 'assistant',
                    content: streamRef.current.content,
                    reasoning: streamRef.current.reasoning,
                    meta: {
                        status: 'aborted',
                        latencyMs: latency,
                        error: '用户已取消请求',
                        usageSource: 'unknown',
                    },
                })
            } else {
                const msg = e instanceof Error ? e.message : '请求失败'
                setError(msg)
                appendMessage({
                    role: 'assistant',
                    content: '',
                    meta: { status: 'error', latencyMs: latency, error: msg },
                })
            }
        } finally {
            setSending(false)
            abortRef.current = null
        }
    }

    const handleStop = () => {
        abortRef.current?.abort()
    }

    const handleClear = () => {
        if (sending) return
        setMessages([])
        setStreaming(null)
        setError(null)
    }

    const renderMessage = (m: Message, idx: number) => {
        const isUser = m.role === 'user'
        const meta = m.meta

        return (
            <div
                key={idx}
                style={{
                    display: 'flex',
                    justifyContent: isUser ? 'flex-end' : 'flex-start',
                    marginBottom: 16,
                }}
            >
                <div
                    style={{
                        maxWidth: '82%',
                        padding: '12px 16px',
                        borderRadius: 10,
                        background: isUser ? '#1677ff' : '#f5f5f5',
                        color: isUser ? '#fff' : '#222',
                        whiteSpace: 'pre-wrap',
                        wordBreak: 'break-word',
                    }}
                >
                    {!isUser && m.reasoning && (
                        <div style={{ marginBottom: 8 }}>
                            <Text type="secondary" style={{ fontSize: 12 }}>
                                推理过程（reasoning）
                            </Text>
                            <Paragraph
                                style={{
                                    margin: '4px 0 0',
                                    padding: 8,
                                    background: '#fffbe6',
                                    border: '1px solid #ffe58f',
                                    borderRadius: 6,
                                    fontSize: 12,
                                    color: '#614700',
                                    maxHeight: 160,
                                    overflow: 'auto',
                                }}
                            >
                                {m.reasoning}
                            </Paragraph>
                        </div>
                    )}

                    <div>{m.content || (meta?.status === 'error' ? '' : '（空）')}</div>

                    {meta && (
                        <div style={{ marginTop: 8, fontSize: 12, color: isUser ? '#dbeafe' : '#888' }}>
                            <Space size={4} wrap>
                                <Tag color={meta.status === 'success' ? 'green' : meta.status === 'aborted' ? 'orange' : 'red'}>
                                    {meta.status}
                                </Tag>
                                {typeof meta.latencyMs === 'number' && <span>{meta.latencyMs} ms</span>}
                                {meta.usageSource && <span>usage: {meta.usageSource}</span>}
                                {meta.usage?.prompt_tokens != null && (
                                    <span>
                    prompt {meta.usage.prompt_tokens} / completion {meta.usage.completion_tokens}
                  </span>
                                )}
                                {meta.usage?.completion_tokens_details?.reasoning_tokens != null && (
                                    <span>reasoning {meta.usage.completion_tokens_details.reasoning_tokens}</span>
                                )}
                                {meta.requestId && <span>id: {String(meta.requestId).slice(0, 8)}</span>}
                            </Space>
                            {meta.error && (
                                <div style={{ marginTop: 4, color: '#ff4d4f' }}>{meta.error}</div>
                            )}
                        </div>
                    )}
                </div>
            </div>
        )
    }

    return (
        <Row gutter={[16, 16]}>
            <Col xs={24} lg={7}>
                <Card title="调用配置">
                    <Form layout="vertical">
                        <Form.Item label="API Key" tooltip="用户侧 Bearer Token，演示 Key 为 sk-demo-123456">
                            <Input.Password
                                value={apiKey}
                                onChange={(e) => setApiKey(e.target.value)}
                                placeholder="sk-demo-123456"
                            />
                        </Form.Item>

                        <Form.Item label="模型别名">
                            <Input
                                value={modelAlias}
                                onChange={(e) => setModelAlias(e.target.value)}
                                placeholder="chat-default"
                            />
                        </Form.Item>

                        <Form.Item label="max_tokens">
                            <InputNumber
                                min={1}
                                max={4096}
                                value={maxTokens}
                                onChange={(v) => setMaxTokens(Number(v) || 128)}
                                style={{ width: '100%' }}
                            />
                        </Form.Item>

                        <Form.Item label="流式输出（SSE）">
                            <Switch
                                checked={stream}
                                onChange={setStream}
                                checkedChildren="stream"
                                unCheckedChildren="非流式"
                            />
                        </Form.Item>

                        <Divider style={{ margin: '12px 0' }} />

                        <Space>
                            <Button onClick={handleClear} icon={<ClearOutlined />} disabled={sending}>
                                清空会话
                            </Button>
                        </Space>

                        <Paragraph type="secondary" style={{ marginTop: 12, marginBottom: 0, fontSize: 12 }}>
                            请求路径：浏览器 → Vite proxy → Gateway（18090）→ TokenHub。流式会实时显示
                            reasoning/content；取消会中止连接并记录 aborted。
                        </Paragraph>
                    </Form>
                </Card>
            </Col>

            <Col xs={24} lg={17}>
                <Card
                    title="对话"
                    extra={
                        sending ? (
                            <Button danger icon={<StopOutlined />} onClick={handleStop}>
                                停止
                            </Button>
                        ) : (
                            <Button type="primary" icon={<SendOutlined />} onClick={handleSend}>
                                发送
                            </Button>
                        )
                    }
                >
                    {error && <Alert type="error" showIcon message={error} style={{ marginBottom: 12 }} />}

                    <div
                        style={{
                            minHeight: 360,
                            maxHeight: 520,
                            overflow: 'auto',
                            padding: '8px 4px',
                            background: '#fafafa',
                            borderRadius: 8,
                        }}
                    >
                        {messages.length === 0 && !streaming && (
                            <div style={{ padding: 40, textAlign: 'center', color: '#999' }}>
                                输入内容后点击“发送”，这里会显示对话与 usage 元信息
                            </div>
                        )}

                        {messages.map(renderMessage)}

                        {streaming && (
                            <div style={{ display: 'flex', justifyContent: 'flex-start', marginBottom: 16 }}>
                                <div
                                    style={{
                                        maxWidth: '82%',
                                        padding: '12px 16px',
                                        borderRadius: 10,
                                        background: '#f5f5f5',
                                        whiteSpace: 'pre-wrap',
                                    }}
                                >
                                    {streaming.reasoning && (
                                        <div style={{ marginBottom: 8 }}>
                                            <Text type="secondary" style={{ fontSize: 12 }}>
                                                推理中…
                                            </Text>
                                            <Paragraph
                                                style={{
                                                    margin: '4px 0 0',
                                                    padding: 8,
                                                    background: '#fffbe6',
                                                    border: '1px solid #ffe58f',
                                                    borderRadius: 6,
                                                    fontSize: 12,
                                                    color: '#614700',
                                                    maxHeight: 160,
                                                    overflow: 'auto',
                                                }}
                                            >
                                                {streaming.reasoning}
                                            </Paragraph>
                                        </div>
                                    )}
                                    <div>{streaming.content || '…'}</div>
                                    <div style={{ marginTop: 6, fontSize: 12, color: '#888' }}>流式接收中…</div>
                                </div>
                            </div>
                        )}
                    </div>

                    <Divider style={{ margin: '12px 0' }} />

                    <Space.Compact style={{ width: '100%' }}>
                        <Input.TextArea
                            value={input}
                            onChange={(e) => setInput(e.target.value)}
                            placeholder="输入要发送给模型的消息"
                            autoSize={{ minRows: 2, maxRows: 5 }}
                            disabled={sending}
                        />
                        <Button
                            type="primary"
                            icon={<SendOutlined />}
                            onClick={handleSend}
                            loading={sending}
                            disabled={!input.trim()}
                        >
                            发送
                        </Button>
                    </Space.Compact>
                </Card>
            </Col>
        </Row>
    )
}