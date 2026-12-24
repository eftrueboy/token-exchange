import { expect, test } from '@playwright/test'

const adminToken = process.env.E2E_ADMIN_TOKEN
if (!adminToken) {
    throw new Error('E2E_ADMIN_TOKEN must be set by the CI E2E runner')
}

test('admin console login, playground non-stream/SSE, facts views and logout', async ({ page }) => {
    // 1) Admin login via Cookie session (also exercises CSRF Origin check through Vite proxy).
    await page.goto('/login')
    await page.getByPlaceholder('请输入管理员令牌（ADMIN_TOKEN）').fill(adminToken)
    await page.getByRole('button', { name: '进入控制台' }).click()
    await expect(page).toHaveURL(/\/dashboard$/)
    await expect(page.getByRole('heading', { name: 'LLM Gateway 管理控制台' })).toBeVisible()

    // 2) Playground: non-stream request against the local stub provider.
    await page.getByRole('menuitem', { name: 'Playground' }).click()
    await expect(page).toHaveURL(/\/playground$/)
    await page.getByPlaceholder('请输入自己的 API Key').fill('sk-demo-123456')
    await page.locator('.ant-input-number-input').fill('1')

    await page.getByRole('switch').click() // default stream=true -> non-stream
    await expect(page.getByRole('switch')).toHaveAttribute('aria-checked', 'false')
    await page.getByPlaceholder('输入要发送给模型的消息').fill('ping')
    await page.getByRole('button', { name: '发送' }).last().click()
    await expect(page.getByText('usage: actual')).toHaveCount(1)
    await expect(page.getByText('LLM Gateway e2e stub')).toHaveCount(1)

    // 3) Playground: SSE request; final usage chunk preserves actual usage.
    await page.getByRole('switch').click()
    await expect(page.getByRole('switch')).toHaveAttribute('aria-checked', 'true')
    await page.getByPlaceholder('输入要发送给模型的消息').fill('ping')
    await page.getByRole('button', { name: '发送' }).last().click()
    await expect(page.getByText('usage: actual')).toHaveCount(2)
    await expect(page.getByText('LLM Gateway e2e stub')).toHaveCount(2)

    // 4) Admin read-only views reflect both PostgreSQL facts.
    const dataRows = 'tr:not(.ant-table-measure-row)'
    await page.getByRole('menuitem', { name: 'Requests' }).click()
    await expect(page).toHaveURL(/\/requests$/)
    await expect(page.locator(`.ant-table-tbody ${dataRows}`).first()).toContainText('success')
    expect(await page.locator(`.ant-table-tbody ${dataRows}`).count()).toBeGreaterThanOrEqual(2)

    await page.getByRole('menuitem', { name: 'Usage' }).click()
    await expect(page).toHaveURL(/\/usage$/)
    await expect(page.locator(`.ant-table-tbody ${dataRows}`).first()).toContainText('actual')

    await page.getByRole('menuitem', { name: 'Models & Providers' }).click()
    await expect(page).toHaveURL(/\/models$/)
    await expect(page.getByText('chat-default').first()).toBeVisible()

    await page.getByRole('menuitem', { name: 'Dashboard' }).click()
    await expect(page).toHaveURL(/\/dashboard$/)
    await expect(page.getByText('总请求数')).toBeVisible()
    await expect(page.getByText('成功率')).toBeVisible()
    const overview = await page.request.get('/admin/overview')
    expect(overview.ok()).toBeTruthy()
    const data = await overview.json()
    expect(data.total_requests).toBeGreaterThanOrEqual(2)
    expect(data.success_requests).toBeGreaterThanOrEqual(2)

    // 5) Logout clears the Cookie session.
    await page.getByRole('button', { name: '退出' }).click()
    await expect(page).toHaveURL(/\/login$/)
})

test('playground stop cancels an in-flight SSE request and records client_cancelled', async ({ page }) => {
    await page.goto('/login')
    await page.getByPlaceholder('请输入管理员令牌（ADMIN_TOKEN）').fill(adminToken)
    await page.getByRole('button', { name: '进入控制台' }).click()
    await expect(page).toHaveURL(/\/dashboard$/)

    await page.getByRole('menuitem', { name: 'Playground' }).click()
    await expect(page).toHaveURL(/\/playground$/)
    await page.getByPlaceholder('请输入自己的 API Key').fill('sk-demo-123456')
    await page.locator('.ant-input-number-input').fill('1')
    await expect(page.getByRole('switch')).toHaveAttribute('aria-checked', 'true')

    await page.getByPlaceholder('输入要发送给模型的消息').fill('SLOW_SSE cancel probe')
    await page.getByRole('button', { name: '发送' }).last().click()
    await expect(page.getByText('流式接收中…')).toBeVisible()
    await page.getByRole('button', { name: '停止' }).click()
    await expect(page.getByText('aborted', { exact: true })).toBeVisible()
    await expect(page.getByText('用户已取消请求')).toBeVisible()

    const res = await page.request.get('/admin/requests?limit=5')
    expect(res.ok()).toBeTruthy()
    const rows = (await res.json()).data || []
    const cancelled = rows.find((r) => r.model_alias === 'chat-default' && r.error_code === 'client_cancelled')
    expect(cancelled, 'expected a client_cancelled request fact').toBeTruthy()
    expect(cancelled.status).toBe('error')
    expect(cancelled.http_status).toBe(200)
})
