// Deterministic OpenAI-compatible stub provider for CI browser E2E tests.
// No real upstream credentials or network access required.
import http from 'node:http'

const port = Number(process.env.E2E_STUB_PORT || 18099)
const usage = { prompt_tokens: 12, completion_tokens: 5, total_tokens: 17 }
const content = 'LLM Gateway e2e stub'

const server = http.createServer((req, res) => {
    if (req.method !== 'POST' || !req.url?.endsWith('/chat/completions')) {
        res.writeHead(404, { 'Content-Type': 'application/json' })
        res.end('{"error":{"message":"not found"}}')
        return
    }
    let raw = ''
    req.on('data', (chunk) => {
        raw += chunk
    })
    req.on('end', () => {
        let payload = {}
        try {
            payload = JSON.parse(raw)
        } catch {
            res.writeHead(400, { 'Content-Type': 'application/json' })
            res.end('{"error":{"message":"bad request"}}')
            return
        }
        if (payload.stream) {
            res.writeHead(200, {
                'Content-Type': 'text/event-stream',
                'Cache-Control': 'no-cache',
                Connection: 'keep-alive',
            })
            const promptText = (payload.messages || []).map((m) => m.content || '').join(' ')
            if (promptText.includes('SLOW_SSE')) {
                // Emit one real content chunk, then hold the stream open until
                // the client cancels; keepalive prevents idle timeout.
                res.write(
                    `data: ${JSON.stringify({
                        id: 'chatcmpl-e2e-slow',
                        object: 'chat.completion.chunk',
                        choices: [{ index: 0, delta: { content: 'LLM Gateway ' } }],
                    })}\n\n`,
                )
                const timer = setInterval(() => {
                    if (!res.writableEnded) res.write(': keepalive\n\n')
                }, 200)
                res.on('close', () => clearInterval(timer))
                return
            }
            res.write(
                `data: ${JSON.stringify({
                    id: 'chatcmpl-e2e',
                    object: 'chat.completion.chunk',
                    choices: [{ index: 0, delta: { content: 'LLM Gateway ' } }],
                })}\n\n`,
            )
            res.write(
                `data: ${JSON.stringify({
                    id: 'chatcmpl-e2e',
                    object: 'chat.completion.chunk',
                    choices: [{ index: 0, delta: { content: 'e2e stub' }, finish_reason: 'stop' }],
                    usage,
                })}\n\n`,
            )
            res.write('data: [DONE]\n\n')
            res.end()
            return
        }
        res.writeHead(200, { 'Content-Type': 'application/json' })
        res.end(
            JSON.stringify({
                id: 'chatcmpl-e2e',
                object: 'chat.completion',
                choices: [{ index: 0, message: { role: 'assistant', content }, finish_reason: 'stop' }],
                usage,
            }),
        )
    })
})

server.listen(port, '127.0.0.1', () => {
    console.log(`e2e stub provider listening on http://127.0.0.1:${port}`)
})
