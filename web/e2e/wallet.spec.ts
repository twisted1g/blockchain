import { test, expect } from '@playwright/test'
import { createHash } from 'node:crypto'
import { ml_dsa65 } from '@noble/post-quantum/ml-dsa.js'
import { transactionVector } from '../tests/transaction-vector.ts'

const recipient = 'ab'.repeat(32)
const blockHash = 'cd'.repeat(32)

test('real browser matches the Go signing vector', async ({ page }) => {
  await page.goto('/')
  await expect(
    page.getByRole('button', { name: 'Создать кошелёк' }),
  ).toBeVisible()
  const actual = await page.evaluate(
    async (vector) => {
      const modulePath = '/src/crypto.ts'
      const { deriveKeys, digest, fromHex, publicAddress, signTransfer } = (
        await import(modulePath)
      ) as typeof import('../src/crypto.ts')
      const { publicKey, secretKey } = deriveKeys(fromHex(vector.seed))
      const bytes = signTransfer(
        {
          chainId: vector.chainId,
          publicKey,
          recipient: vector.recipient,
          amount: BigInt(vector.amount),
          nonce: BigInt(vector.nonce),
        },
        secretKey,
        false,
      )
      return { hash: await digest(bytes), address: publicAddress(publicKey) }
    },
    transactionVector,
  )
  expect(actual).toEqual({
    hash: transactionVector.transactionHash,
    address: transactionVector.address,
  })
})

test('wallet persists an encrypted seed, confirms before sending and recovers unknown results', async ({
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
      expect(bytes[0]).toBe(2)
      expect(bytes.subarray(3, 3 + chainLength).toString()).toBe('test-browser')
      const messageEnd = bytes.length - 3309
      expect(bytes.readBigInt64BE(messageEnd - 16)).toBe(3n)
      const keyStart = 3 + chainLength
      const publicKey = bytes.subarray(keyStart, keyStart + 1952)
      expect(messageEnd).toBe(keyStart + 1952 + 32 + 16)
      expect(
        ml_dsa65.verify(bytes.subarray(messageEnd), bytes.subarray(0, messageEnd), publicKey),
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
  const storedKey = await page.evaluate(
    async () =>
      new Promise<{ extractable: boolean; ciphertextLength: number; plainSeed: boolean }>((resolve, reject) => {
        const request = indexedDB.open('blockchain-wallet-v2', 1)
        request.onerror = () => reject(request.error)
        request.onsuccess = () => {
          const db = request.result
          const tx = db.transaction('wallet', 'readonly')
          const get = tx.objectStore('wallet').get('current')
          tx.oncomplete = () => {
            resolve({
              extractable: get.result.wrappingKey.extractable,
              ciphertextLength: get.result.encryptedSeed.byteLength,
              plainSeed: 'seed' in get.result || 'privateKey' in get.result,
            })
            db.close()
          }
        }
      }),
  )
  expect(storedKey).toEqual({ extractable: false, ciphertextLength: 48, plainSeed: false })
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
    Object.defineProperty(crypto, 'subtle', { value: undefined })
  })
  await page.goto('/#/wallet')
  await expect(
    page.getByText('Для кошелька нужны HTTPS или localhost, Web Crypto и IndexedDB.'),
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
    const sender = codec.publicAddress(first.publicKey)
    const secondSender = codec.publicAddress(second.publicKey)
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
    const saved = (await wallet.loadPending('race', sender))!
    await wallet.savePending({ ...saved, status: 'confirmed' })
    await wallet.savePending(saved)
    await wallet.savePending({ ...saved, status: 'rejected' })
    return {
      sender,
      secondSender,
      reserved: reserved.map((item) => item.status),
      saved: await wallet.loadPending('race', sender),
    }
  })
  expect(result.sender).toBe(result.secondSender)
  expect(result.reserved.filter((item) => item === 'fulfilled')).toHaveLength(1)
  expect(result.saved?.hash).toBe(
    result.reserved[0] === 'fulfilled' ? 'a'.repeat(64) : 'b'.repeat(64),
  )
  expect(result.saved?.status).toBe('confirmed')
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
