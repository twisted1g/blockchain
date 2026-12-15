import { test, expect } from '@playwright/test'
import { execFileSync } from 'node:child_process'
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'

const root = resolve(dirname(fileURLToPath(import.meta.url)), '../..')

test('browser transfer survives page and network restart', async ({
  browser,
  page,
}, testInfo) => {
  test.setTimeout(180000)
  const project = process.env.BC_COMPOSE_PROJECT
  if (!project || !/^blockchain-web-[a-z0-9-]+$/.test(project))
    throw new Error(
      'BC_COMPOSE_PROJECT must name an isolated blockchain-web-* testnet',
    )
  const docker = (...args: string[]) =>
    execFileSync('docker', ['compose', '-p', project, ...args], {
      cwd: root,
      encoding: 'utf8',
      stdio: ['ignore', 'pipe', 'pipe'],
      timeout: 120000,
    })
  const receiverContext = await browser.newContext({
    baseURL: testInfo.project.use.baseURL,
  })
  const receiverPage = await receiverContext.newPage()
  try {
    await page.goto('/#/wallet')
    await page.getByRole('button', { name: 'Создать кошелёк' }).click()
    await expect(page.locator('#wallet-address')).toHaveText(/^[0-9a-f]{64}$/)
    const sender = await page.locator('#wallet-address').innerText()
    await receiverPage.goto('/#/wallet')
    await receiverPage.getByRole('button', { name: 'Создать кошелёк' }).click()
    await expect(receiverPage.locator('#wallet-address')).toHaveText(
      /^[0-9a-f]{64}$/,
    )
    const recipient = await receiverPage.locator('#wallet-address').innerText()
    docker(
      'run',
      '--rm',
      '-T',
      'cli',
      'transfer',
      '--key',
      '/wallet/sender.key',
      '--to',
      sender,
      '--amount',
      '20',
    )
    await page.reload()
    await expect(page.locator('#balance')).toHaveText('20 MonkeyMoney')
    await page.getByLabel('Адрес получателя', { exact: true }).fill(recipient)
    await page.getByLabel('Сумма перевода').fill('7')
    await page.getByRole('button', { name: 'Продолжить' }).click()
    await page.getByRole('button', { name: 'Подписать и отправить' }).click()
    await expect(page.getByText('Перевод подтверждён')).toBeVisible({
      timeout: 30000,
    })
    await expect(page.locator('#balance')).toHaveText('13 MonkeyMoney')
    const txLink = page.locator('#pending a')
    const hash = (await txLink.innerText()).trim()
    expect(hash).toMatch(/^[a-f0-9]{64}$/)
    await receiverPage.reload()
    await expect(receiverPage.locator('#balance')).toHaveText('7 MonkeyMoney')
    await expect(
      receiverPage.getByText('↙ Входящий', { exact: true }),
    ).toBeVisible()
    await page.reload()
    await expect(page.locator('#wallet-address')).toHaveText(sender)
    await expect(page.getByText('Перевод подтверждён')).toBeVisible()
    await page.screenshot({
      path: testInfo.outputPath('wallet-live.png'),
      fullPage: true,
    })
    await page.locator('#pending a').click()
    await expect(
      page.getByRole('heading', { name: 'Детали перевода' }),
    ).toBeVisible()
    await page.getByRole('link', { name: /^#\d+$/ }).click()
    await expect(page.getByRole('heading', { name: /^Блок #/ })).toBeVisible()
    docker('stop', 'web', 'api', 'node0', 'node1', 'node2', 'node3')
    docker('up', '--no-build', '--wait', '--wait-timeout', '120')
    await page.goto('/#/wallet')
    await expect(page.locator('#wallet-address')).toHaveText(sender)
    await expect(page.locator('#balance')).toHaveText('13 MonkeyMoney')
    await expect(page.getByText('Перевод подтверждён')).toBeVisible()
    await receiverPage.reload()
    await expect(receiverPage.locator('#wallet-address')).toHaveText(recipient)
    await expect(receiverPage.locator('#balance')).toHaveText('7 MonkeyMoney')
    await expect(
      receiverPage.getByText('↙ Входящий', { exact: true }),
    ).toBeVisible()
    await page.goto(`/#/tx/${hash}`)
    await expect(
      page.getByRole('heading', { name: 'Детали перевода' }),
    ).toBeVisible()
  } finally {
    await receiverContext.close()
  }
})
