import assert from 'node:assert/strict'
import test from 'node:test'
import { Api, ApiError } from '../src/api.ts'
import { digest } from '../src/crypto.ts'

const owner = 'ab'.repeat(32)
const response = (value: unknown, status = 200) =>
  new Response(JSON.stringify(value), {
    status,
    headers: { 'Content-Type': 'application/json' },
  })

test('account preserves int64 precision and cancels requests', async () => {
  const api = new Api('/api/v1', async (input, init) => {
    assert.equal(input, `/api/v1/accounts/${owner}`)
    assert.ok(init?.signal)
    return response({
      address: owner,
      balance: '9223372036854775807',
      nonce: '9007199254740993',
      height: '42',
    })
  })
  const account = await api.account(owner.toUpperCase())
  assert.equal(account.balance, 9223372036854775807n)
  assert.equal(account.nonce, 9007199254740993n)
  const controller = new AbortController()
  controller.abort()
  const aborting = new Api('', async (_input, init) => {
    init?.signal?.throwIfAborted()
    throw new Error('missing abort')
  })
  await assert.rejects(aborting.status(controller.signal), {
    name: 'AbortError',
  })
})

test('broadcast keeps exact signed bytes and distinguishes rejection from uncertainty', async () => {
  const bytes = new Uint8Array([1, 2, 255])
  const hash = await digest(bytes)
  const api = new Api('', async (_input, init) => {
    assert.equal(init?.method, 'POST')
    assert.deepEqual(JSON.parse(String(init.body)), { bytes: 'AQL/' })
    return response(
      {
        hash,
        height: '0',
        code: 7,
        log: 'insufficient funds',
        status: 'rejected',
      },
      422,
    )
  })
  assert.equal((await api.broadcast(bytes)).status, 'rejected')
  const unavailable = new Api('', async () => {
    throw new TypeError('connection lost')
  })
  assert.deepEqual(await unavailable.broadcast(bytes), {
    hash,
    status: 'unknown',
  })
  const badHash = new Api('', async () =>
    response({ hash: owner, height: '1', code: 0, status: 'confirmed' }),
  )
  assert.deepEqual(await badHash.broadcast(bytes), { hash, status: 'unknown' })
  const invalid = new Api('', async () =>
    response({ error: { code: 'invalid_bytes', message: 'invalid' } }, 400),
  )
  await assert.rejects(
    invalid.broadcast(bytes),
    (error) => error instanceof ApiError && error.status === 400,
  )
})

test('history forwards opaque cursors and distinguishes missing from unavailable', async () => {
  const cursor = 'a+b/=='
  const api = new Api('', async (input) => {
    assert.equal(
      input,
      `/accounts/${owner}/transactions?limit=10&cursor=${encodeURIComponent(cursor)}`,
    )
    return response({
      items: [],
      snapshot_height: '9007199254740993',
      next_cursor: '',
    })
  })
  assert.equal(
    (await api.history(owner, cursor)).snapshot_height,
    9007199254740993n,
  )
  for (const status of [404, 503]) {
    const failing = new Api('', async () =>
      response(
        {
          error: {
            code: status === 404 ? 'not_found' : 'upstream_unavailable',
            message: 'failure',
          },
        },
        status,
      ),
    )
    await assert.rejects(
      failing.transaction(owner),
      (error) => error instanceof ApiError && error.status === status,
    )
  }
})

test('explorer decodes failed transactions with signed int64 fields', async () => {
  const api = new Api('', async () =>
    response({
      hash: owner,
      height: '5',
      code: 4,
      status: 'failed',
      index: 0,
      bytes: 'AQ==',
      amount: '-1',
      nonce: '-9223372036854775808',
    }),
  )
  const tx = await api.transaction(owner)
  assert.equal(tx.amount, -1n)
  assert.equal(tx.nonce, -9223372036854775808n)
  await assert.rejects(api.transaction('0'.repeat(64)), /Хеш ответа не совпал/)
})

test('proxy HTML errors stay unavailable and do not clear uncertain submissions', async () => {
  const api = new Api(
    '',
    async () => new Response('<h1>Bad gateway</h1>', { status: 502 }),
  )
  await assert.rejects(
    api.status(),
    (error) => error instanceof ApiError && error.status === 502,
  )
  const bytes = new Uint8Array([1, 2, 3])
  assert.deepEqual(await api.broadcast(bytes), {
    hash: await digest(bytes),
    status: 'unknown',
  })
})
