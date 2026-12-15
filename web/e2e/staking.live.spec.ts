import { test, expect } from '@playwright/test'
import { execFileSync } from 'node:child_process'
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'

const root = resolve(dirname(fileURLToPath(import.meta.url)), '../..')

test('browser bond, partial unbond and exit activate on a running PoS validator', async ({ page }) => {
  test.setTimeout(180000)
  const project = process.env.BC_COMPOSE_PROJECT
  if (!project || !/^blockchain-web-[a-z0-9-]+$/.test(project)) throw new Error('An isolated blockchain-web-* project is required')
  const docker = (...args: string[]) => execFileSync('docker', ['compose', '-p', project, ...args], { cwd: root, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'], timeout: 60000 })
  const home = '/wallet/.staking-live-node'
  const container = `${project}-staking-observer`
  let started = false
  try {
    const status = JSON.parse(docker('run', '--rm', '-T', '--no-deps', 'cli', 'status')) as { peer_id: string }
    docker('run', '--rm', '-T', '--no-deps', '--entrypoint', 'bcposnode', 'cli', 'init', '--home', home, '--genesis', '/owner/home/genesis.json', '--listen', '/ip4/0.0.0.0/tcp/27756', '--rpc-listen', '0.0.0.0:8091', '--bootstrap', `/dns4/node0/tcp/27656/p2p/${status.peer_id}`)
    const key = Buffer.from(docker('run', '--rm', '-T', '--no-deps', '--entrypoint', 'base64', 'cli', `${home}/validator.key`).trim(), 'base64')
    docker('run', '--rm', '--detach', '--no-deps', '--name', container, '--entrypoint', 'bcposnode', 'cli', 'start', '--home', home)
    started = true
    await page.goto('/#/wallet')
    await page.getByRole('button', { name: 'Создать кошелёк' }).click()
    await expect(page.locator('#wallet-address')).toHaveText(/^[0-9a-f]{64}$/)
    const owner = await page.locator('#wallet-address').innerText()
    docker('run', '--rm', '-T', '--no-deps', 'cli', 'transfer', '--key', '/wallet/sender.key', '--to', owner, '--amount', '500')
    await page.getByRole('link', { name: /Стейкинг/ }).click()
    await expect(page.locator('#stake-balance')).toHaveText('500 MonkeyMoney')
    await page.locator('#stake-key').setInputFiles({ name: 'validator.key', mimeType: 'application/octet-stream', buffer: key })
    await expect(page.locator('#stake-selected-key')).toContainText('Валидатор:')
    key.fill(0)
    const execute = async (value: string) => {
      await page.getByLabel('Сумма стейка').fill(value)
      await page.getByRole('button', { name: 'Проверить операцию' }).click()
      await page.getByRole('button', { name: 'Подписать стейкинг' }).click()
      await expect(page.getByRole('heading', { name: 'Операция стейкинга подтверждена' })).toBeVisible({ timeout: 30000 })
    }
    const waitStake = async (value: string) => {
      await expect.poll(async () => {
        const response = await page.request.get('/api/v1/staking')
        if (!response.ok()) return ''
        const state = await response.json() as { validators: { owner: string; active_stake: string; pending_kind: number }[] }
        const record = state.validators.find((v) => v.owner === owner)
        return record?.pending_kind === 0 ? record.active_stake : ''
      }, { timeout: 30000 }).toBe(value)
      await page.getByRole('button', { name: 'Обновить' }).click()
    }
    await execute('150')
    await waitStake('150')
    const observer = JSON.parse(execFileSync('docker', ['exec', container, 'bcposctl', '--rpc', 'http://127.0.0.1:8091', 'status'], { encoding: 'utf8', timeout: 15000 })) as { height: string; peers: number }
    expect(BigInt(observer.height)).toBeGreaterThan(0n)
    expect(observer.peers).toBeGreaterThan(0)
    await expect(page.locator('#stake-balance')).toHaveText('350 MonkeyMoney')
    await page.reload()
    await page.getByLabel('Действие').selectOption('unbond')
    await execute('50')
    await waitStake('100')
    await expect(page.locator('#stake-balance')).toHaveText('400 MonkeyMoney')
    await page.getByLabel('Действие').selectOption('unbond')
    await execute('100')
    await waitStake('0')
    await expect(page.locator('#stake-balance')).toHaveText('500 MonkeyMoney')
    await page.locator('#pending a').click()
    await expect(page.getByRole('heading', { name: 'Детали стейкинга' })).toBeVisible()
    await page.getByRole('link', { name: /Кошелёк/ }).first().click()
    await expect(page.locator('#balance')).toHaveText('500 MonkeyMoney')
    const account = await (await page.request.get(`/api/v1/accounts/${owner}`)).json() as { nonce: string }
    expect(account.nonce).toBe('3')
  } finally {
    if (started) execFileSync('docker', ['rm', '-f', container], { cwd: root, stdio: ['ignore', 'pipe', 'pipe'], timeout: 30000 })
  }
})
