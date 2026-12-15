import { test, expect } from '@playwright/test'
import { createHash } from 'node:crypto'
import { ml_dsa65 } from '@noble/post-quantum/ml-dsa.js'

test('staking imports only in memory, signs v3, waits for activation and shares the unknown nonce lock', async ({ page }, testInfo) => {
  const chain = 'browser-stake'
  const network = '11'.repeat(32)
  const seed = Buffer.alloc(32); seed[0] = 90
  const keys = ml_dsa65.keygen(seed)
  const id = createHash('sha3-256').update('blockchain:pos:v1:validator\0').update(keys.publicKey).digest('hex').slice(0, 40)
  const file = Buffer.concat([Buffer.from('blockchain:pos:validator:v1\0'), seed])
  let owner = ''
  let stage = 0
  let posts = 0
  let unknown: Buffer | undefined
  let confirmed = false
  let lastHash = ''
  await page.route('**/api/v1/**', async (route) => {
    const url = new URL(route.request().url())
    const path = url.pathname
    let status = 200
    let body: unknown
    if (path.endsWith('/status')) body = { chain_id: chain, height: stage < 2 ? '12' : '20', earliest_height: '1', catching_up: false }
    else if (path.endsWith('/staking')) body = { chain_id: chain, network_id: network, height: stage < 2 ? '12' : '20', effective_height: stage < 2 ? '13' : '21', minimum_stake: '100', activation_delay: '2', validators: stage ? [{ id, public_key: Buffer.from(keys.publicKey).toString('hex'), owner, active_stake: stage === 1 ? '0' : confirmed ? '100' : '125', voting_power: stage === 1 ? '125' : confirmed ? '100' : '125', pending_kind: stage === 1 ? 1 : 0, pending_amount: stage === 1 ? '125' : '0', activation_height: stage === 1 ? '13' : '0' }] : [] }
    else if (/\/accounts\/[^/]+$/.test(path)) body = { address: path.split('/').at(-1), balance: !stage ? '1000' : confirmed ? '900' : '875', nonce: !stage ? '0' : confirmed ? '2' : '1', height: '20' }
    else if (path.includes('/accounts/') && path.endsWith('/transactions')) body = { items: [], snapshot_height: '20', next_cursor: '' }
    else if (path.endsWith('/transactions') && route.request().method() === 'POST') {
      const request = route.request().postDataJSON() as { bytes: string }
      const raw = Buffer.from(request.bytes, 'base64')
      posts++
      expect(raw[0]).toBe(3)
      expect(raw.indexOf(seed)).toBe(-1)
      const length = raw.readUInt16BE(1)
      expect(raw.subarray(3, 3 + length).toString()).toBe(chain)
      let offset = 3 + length
      const kind = raw[offset++]!
      const publicKey = raw.subarray(offset, offset + 1952); offset += 1952
      expect(raw.subarray(offset, offset + 1952)).toEqual(Buffer.from(keys.publicKey)); offset += 1952
      const amount = raw.readBigInt64BE(offset), nonce = raw.readBigInt64BE(offset + 8); offset += 16
      expect(ml_dsa65.verify(raw.subarray(raw.length - 3309), raw.subarray(0, raw.length - 3309), publicKey)).toBe(true)
      if (kind === 1) {
        expect(amount).toBe(125n); expect(nonce).toBe(0n)
        const address = createHash('sha3-256').update('blockchain:address:v2\0').update(publicKey).digest()
        const proofMessage = Buffer.concat([Buffer.from('blockchain:pos:v1:ownership\0'), Buffer.from(network, 'hex'), address, Buffer.from(keys.publicKey)])
        expect(ml_dsa65.verify(raw.subarray(offset, offset + 3309), proofMessage, keys.publicKey)).toBe(true)
        stage = 1
      } else {
        expect(kind).toBe(2); expect(amount).toBe(25n); expect(nonce).toBe(1n)
        expect(raw.length).toBe(offset + 3309)
        if (unknown) expect(raw).toEqual(unknown)
        unknown = raw
        status = 202
      }
      lastHash = createHash('sha256').update(raw).digest('hex')
      body = kind === 1 ? { hash: lastHash, height: '11', code: 0, log: 'ok', status: 'confirmed' } : { hash: lastHash, status: 'unknown' }
    } else if (path.includes('/transactions/')) {
      if (!confirmed) { status = 404; body = { error: { code: 'not_found', message: 'not found' } } }
      else body = { hash: lastHash, height: '18', code: 0, log: 'ok', status: 'confirmed', index: 0, bytes: unknown!.toString('base64'), kind: 'unbond', validator_id: id, amount: '25', nonce: '1', sender: owner }
    } else throw new Error(`Unexpected API request: ${path}`)
    await route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) })
  })
  await page.goto('/#/wallet')
  await page.getByRole('button', { name: 'Создать кошелёк' }).click()
  owner = await page.locator('#wallet-address').innerText()
  await page.getByRole('link', { name: /Стейкинг/ }).click()
  await expect(page.getByRole('heading', { name: 'Стейкинг', exact: true })).toBeVisible()
  await page.locator('#stake-key').setInputFiles({ name: 'wrong.key', mimeType: 'application/octet-stream', buffer: Buffer.alloc(32) })
  await expect(page.locator('#notice')).toContainText('размер')
  await page.locator('#stake-key').setInputFiles({ name: 'validator.key', mimeType: 'application/octet-stream', buffer: file })
  await expect(page.locator('#stake-selected-key')).toContainText(id)
  await page.getByLabel('Сумма стейка').fill('99')
  await page.getByRole('button', { name: 'Проверить операцию' }).click()
  await expect(page.locator('#notice')).toContainText('Минимальный вход')
  expect(posts).toBe(0)
  await page.getByLabel('Сумма стейка').fill('125')
  await page.getByRole('button', { name: 'Проверить операцию' }).click()
  await page.getByRole('button', { name: 'Подписать стейкинг' }).click()
  await expect(page.getByRole('heading', { name: 'Операция стейкинга подтверждена' })).toBeVisible()
  await expect(page.locator('#stake-validators')).toContainText('Взнос 125 MonkeyMoney на высоте #13')
  await page.screenshot({ path: testInfo.outputPath('staking-pending.png'), fullPage: true })
  await page.setViewportSize({ width: 390, height: 844 })
  const width = await page.evaluate(() => ({ viewport: window.innerWidth, document: document.documentElement.scrollWidth }))
  expect(width.document).toBeLessThanOrEqual(width.viewport + 1)
  await page.setViewportSize({ width: 1280, height: 720 })
  stage = 2
  await page.getByRole('button', { name: 'Обновить' }).click()
  await expect(page.locator('#stake-validators')).toContainText('125 MonkeyMoney')
  await page.getByLabel('Действие').selectOption('unbond')
  await expect(page.locator('#stake-key-import')).toBeHidden()
  await page.getByLabel('Сумма стейка').fill('26')
  await page.getByRole('button', { name: 'Проверить операцию' }).click()
  await expect(page.locator('#notice')).toContainText('Остаток')
  await page.getByLabel('Сумма стейка').fill('25')
  await page.getByRole('button', { name: 'Проверить операцию' }).click()
  await page.getByRole('button', { name: 'Подписать стейкинг' }).click()
  await expect(page.getByRole('heading', { name: 'Подтверждение пока неизвестно' })).toBeVisible()
  await page.reload()
  await expect(page.getByRole('button', { name: 'Проверить операцию' })).toBeDisabled()
  expect(posts).toBe(2)
  await page.getByRole('button', { name: 'Повторить отправку' }).click()
  await expect.poll(() => posts).toBe(3)
  await page.getByRole('link', { name: /Кошелёк/ }).first().click()
  await expect(page.getByRole('button', { name: 'Продолжить' })).toBeDisabled()
  await page.getByRole('link', { name: /Стейкинг/ }).click()
  confirmed = true
  await page.getByRole('button', { name: 'Проверить результат' }).click()
  await expect(page.getByRole('heading', { name: 'Операция стейкинга подтверждена' })).toBeVisible()
  await expect(page.locator('#stake-balance')).toHaveText('900 MonkeyMoney')
  expect(posts).toBe(3)
  const persisted = await page.evaluate(async () => {
    const db = await new Promise<IDBDatabase>((resolve) => { const r = indexedDB.open('blockchain-wallet-v2'); r.onsuccess = () => resolve(r.result) })
    const names = [...db.objectStoreNames]
    const rows = await new Promise<unknown[]>((resolve) => { const r = db.transaction('pending').objectStore('pending').getAll(); r.onsuccess = () => resolve(r.result) })
    db.close(); return { names, fields: Object.keys(rows[0] as object) }
  })
  expect(persisted.names.sort()).toEqual(['pending', 'wallet'])
  expect(persisted.fields).not.toContain('secretKey')
  await page.locator('#pending a').click()
  await expect(page.getByRole('heading', { name: 'Детали стейкинга' })).toBeVisible()
  await expect(page.getByText('Вывести стейк', { exact: true })).toBeVisible()
  keys.secretKey.fill(0)
})
