import { test, expect } from '@playwright/test'
import { createHash, createPublicKey, verify } from 'node:crypto'
import { readFileSync } from 'node:fs'

const recipient = 'ab'.repeat(32)
const blockHash = 'cd'.repeat(32)

test('real browser matches the Go signing vector', async ({ page }) => {
  await page.goto('/')
  await expect(
    page.getByRole('button', { name: 'Создать кошелёк' }),
  ).toBeVisible()
  const source = readFileSync(
    new URL('../../internal/ledger/transaction_test.go', import.meta.url),
    'utf8',
  )
  const read = (name: string) => {
    const raw = new RegExp(
      name + '\\s*=\\s*((?:"[0-9a-f]+"\\s*\\+?\\s*)+)',
    ).exec(source)?.[1]
    return [...(raw ?? '').matchAll(/"([0-9a-f]+)"/g)]
      .map((part) => part[1])
      .join('')
  }
  const actual = await page.evaluate(
    async ({ seed, message }) => {
      const modulePath = '/src/crypto.ts'
      const cryptoModule = (await import(
        modulePath
      )) as typeof import('../src/crypto.ts')
      const privateKey = await crypto.subtle.importKey(
        'pkcs8',
        cryptoModule.fromHex('302e020100300506032b657004220420' + seed),
        'Ed25519',
        false,
        ['sign'],
      )
      const bytes = await cryptoModule.signTransfer(
        {
          chainId: 'local-1',
          publicKey: cryptoModule.fromHex(message.slice(20, 84)),
          recipient:
            '000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f',
          amount: 0x0102030405060708n,
          nonce: 9n,
        },
        privateKey,
      )
      return cryptoModule.hex(bytes)
    },
    { seed: read('vectorSeed'), message: read('vectorMessage') },
  )
  expect(actual).toBe(read('vectorMessage') + read('vectorSignature'))
})

test('wallet persists a non-extractable key, confirms before sending and recovers unknown results', async ({
  page,
}, testInfo) => {
  let posts = 0
  let confirmed = false
  let offline = false
  let submitted: Record<string, unknown> | undefined
  await page.route('**/api/v1/**', async (route) => {
    const path = new URL(route.request().url()).pathname
    let body: unknown
    let status = 200
    if (offline) {
      await route.fulfill({
        status: 502,
        body: '<h1>Bad gateway</h1>',
        contentType: 'text/html',
      })
      return
    }
    if (path.endsWith('/status'))
      body = {
        chain_id: 'test-browser',
        height: '7',
        earliest_height: '1',
        catching_up: false,
      }
    else if (
      path.endsWith('/transactions') &&
      route.request().method() === 'POST'
    ) {
      posts++
      const bytes = Buffer.from(route.request().postDataJSON().bytes, 'base64')
      const chainLength = bytes.readUInt16BE(1)
      expect(bytes[0]).toBe(1)
      expect(bytes.subarray(3, 3 + chainLength).toString()).toBe('test-browser')
      expect(bytes.readBigInt64BE(bytes.length - 80)).toBe(3n)
      const publicKey = createPublicKey({
        format: 'der',
        type: 'spki',
        key: Buffer.concat([
          Buffer.from('302a300506032b6570032100', 'hex'),
          bytes.subarray(3 + chainLength, 35 + chainLength),
        ]),
      })
      expect(
        verify(null, bytes.subarray(0, -64), publicKey, bytes.subarray(-64)),
      ).toBe(true)
      const hash = createHash('sha256').update(bytes).digest('hex')
      submitted = {
        hash,
        height: '7',
        code: 0,
        log: 'ok',
        status: 'confirmed',
        index: 0,
        bytes: bytes.toString('base64'),
        recipient,
        amount: '3',
        nonce: '0',
      }
      body = { hash, status: 'unknown' }
      status = 202
    } else if (path.includes('/accounts/') && path.endsWith('/transactions'))
      body = {
        items: confirmed && submitted ? [submitted] : [],
        snapshot_height: '7',
        next_cursor: '',
      }
    else if (path.includes('/accounts/'))
      body = {
        address: path.split('/').at(-1),
        balance: confirmed ? '9007199254740990' : '9007199254740993',
        nonce: confirmed ? '1' : '0',
        height: '7',
      }
    else if (path.includes('/transactions/')) {
      if (confirmed && submitted) body = submitted
      else {
        status = 404
        body = { error: { code: 'not_found', message: 'not found' } }
      }
    } else if (path.endsWith('/blocks'))
      body = {
        items: [
          {
            height: '7',
            hash: blockHash,
            app_hash: blockHash,
            proposer: 'ab'.repeat(20),
            time: new Date().toISOString(),
            transactions: [],
          },
        ],
        snapshot_height: '7',
        next_cursor: '',
      }
    else {
      status = 404
      body = { error: { code: 'not_found', message: 'not found' } }
    }
    await route.fulfill({ status, json: body })
  })
  await page.goto('/#/wallet')
  await page.getByRole('button', { name: 'Создать кошелёк' }).click()
  await expect(page.locator('#wallet-address')).toHaveText(/^[0-9a-f]{64}$/)
  const owner = await page.locator('#wallet-address').innerText()
  await page.reload()
  await expect(page.locator('#wallet-address')).toHaveText(owner)
  await expect(page.locator('#balance')).toContainText('9 007 199 254 740 993')
  const extractable = await page.evaluate(
    async () =>
      new Promise<boolean>((resolve, reject) => {
        const request = indexedDB.open('blockchain-wallet', 1)
        request.onerror = () => reject(request.error)
        request.onsuccess = () => {
          const db = request.result
          const tx = db.transaction('wallet', 'readonly')
          const get = tx.objectStore('wallet').get('current')
          tx.oncomplete = () => {
            resolve(get.result.privateKey.extractable)
            db.close()
          }
        }
      }),
  )
  expect(extractable).toBe(false)
  await page.getByLabel('Адрес получателя', { exact: true }).fill(recipient)
  await page.getByLabel('Сумма перевода').fill('3')
  await page.getByRole('button', { name: 'Продолжить' }).click()
  expect(posts).toBe(0)
  await expect(page.getByText('ПРОВЕРЬТЕ ПЕРЕВОД')).toBeVisible()
  await page.getByRole('button', { name: 'Подписать и отправить' }).click()
  await expect(page.getByText('Подтверждение пока неизвестно')).toBeVisible()
  expect(posts).toBe(1)
  offline = true
  await page.reload()
  await expect(page.locator('#wallet-address')).toHaveText(owner)
  await expect(page.getByText('Подключение к узлу прервано')).toBeVisible()
  await expect(page.getByText('Подтверждение пока неизвестно')).toBeVisible()
  await expect(
    page.getByRole('button', { name: 'Повторить отправку' }),
  ).toHaveCount(0)
  expect(posts).toBe(1)
  offline = false
  await page.reload()
  await expect(page.getByText('Подтверждение пока неизвестно')).toBeVisible()
  await expect(page.getByRole('button', { name: 'Продолжить' })).toBeDisabled()
  await page.getByRole('button', { name: 'Проверить результат' }).click()
  await expect(
    page.getByText('Транзакция пока не найдена.', { exact: false }),
  ).toBeVisible()
  expect(posts).toBe(1)
  confirmed = true
  await page.getByRole('button', { name: 'Проверить результат' }).click()
  await expect(page.getByText('Перевод подтверждён')).toBeVisible()
  expect(posts).toBe(1)
  await page.screenshot({
    path: testInfo.outputPath('wallet.png'),
    fullPage: true,
  })
  await page.getByRole('link', { name: 'Обозреватель', exact: false }).click()
  await expect(
    page.getByRole('heading', { name: 'Последние блоки' }),
  ).toBeVisible()
  await expect(
    page.getByRole('link', { name: '#7', exact: true }),
  ).toBeVisible()
})

test('unsupported crypto gives an actionable error while explorer stays available', async ({
  page,
}) => {
  await page.addInitScript(() => {
    crypto.subtle.generateKey = async () => {
      throw new DOMException('unsupported', 'NotSupportedError')
    }
  })
  await page.goto('/#/wallet')
  await expect(
    page.getByText('Браузер не поддерживает Ed25519.', { exact: false }),
  ).toBeVisible()
  await expect(
    page.getByRole('link', { name: 'Открыть обозреватель' }),
  ).toBeVisible()
})

test('mobile layout keeps the wallet controls within the viewport', async ({
  page,
}, testInfo) => {
  await page.setViewportSize({ width: 390, height: 844 })
  await page.goto('/#/wallet')
  await expect(
    page.getByRole('button', { name: 'Создать кошелёк' }),
  ).toBeVisible()
  expect(
    await page.evaluate(
      () => document.documentElement.scrollWidth <= innerWidth,
    ),
  ).toBe(true)
  await page.screenshot({
    path: testInfo.outputPath('mobile.png'),
    fullPage: true,
  })
})

test('two tabs cannot replace the wallet or reserve competing transfers', async ({
  page,
}) => {
  await page.goto('/')
  await expect(
    page.getByRole('button', { name: 'Создать кошелёк' }),
  ).toBeVisible()
  const result = await page.evaluate(async () => {
    const walletPath = '/src/wallet.ts'
    const cryptoPath = '/src/crypto.ts'
    const wallet = (await import(
      walletPath
    )) as typeof import('../src/wallet.ts')
    const codec = (await import(
      cryptoPath
    )) as typeof import('../src/crypto.ts')
    const [first, second] = await Promise.all([
      wallet.createWallet(),
      wallet.createWallet(),
    ])
    const sender = await codec.publicAddress(first.publicKey)
    const secondSender = await codec.publicAddress(second.publicKey)
    const initial = {
      chainId: 'race',
      sender,
      recipient: 'ab'.repeat(32),
      amount: '1',
      nonce: '0',
      bytes: new Uint8Array([1]),
      hash: 'a'.repeat(64),
      status: 'unknown' as const,
    }
    const reserved = await Promise.allSettled([
      wallet.savePending(initial, true),
      wallet.savePending({ ...initial, hash: 'b'.repeat(64) }, true),
    ])
    return {
      sender,
      secondSender,
      reserved: reserved.map((item) => item.status),
      saved: (await wallet.loadPending('race', sender))?.hash,
    }
  })
  expect(result.sender).toBe(result.secondSender)
  expect(result.reserved.filter((item) => item === 'fulfilled')).toHaveLength(1)
  expect(result.saved).toBe(
    result.reserved[0] === 'fulfilled' ? 'a'.repeat(64) : 'b'.repeat(64),
  )
})

test('blocked storage never creates a replacement wallet', async ({ page }) => {
  await page.addInitScript(() => {
    indexedDB.open = () => {
      throw new DOMException('denied', 'SecurityError')
    }
  })
  await page.goto('/#/wallet')
  await expect(
    page.getByText('Браузер запретил хранилище кошелька.', { exact: false }),
  ).toBeVisible()
  await expect(
    page.getByRole('button', { name: 'Создать кошелёк' }),
  ).toHaveCount(0)
})
