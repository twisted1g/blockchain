import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import {
  address,
  base64,
  digest,
  fromHex,
  hex,
  integer,
  MAX_INT64,
  publicAddress,
  signingBytes,
  signTransfer,
} from '../src/crypto.ts'

const source = readFileSync(
  new URL('../../internal/ledger/transaction_test.go', import.meta.url),
  'utf8',
)
function vector(name: string): string {
  const match = new RegExp(
    name + '\\s*=\\s*((?:"[0-9a-f]+"\\s*\\+?\\s*)+)',
  ).exec(source)
  assert.ok(match?.[1], `Go vector ${name} is missing`)
  return [...match[1].matchAll(/"([0-9a-f]+)"/g)]
    .map((part) => part[1])
    .join('')
}

test('browser signing matches the Go v1 vector byte for byte', async () => {
  const message = vector('vectorMessage')
  const signature = vector('vectorSignature')
  const seed = vector('vectorSeed')
  const privateKey = await crypto.subtle.importKey(
    'pkcs8',
    fromHex('302e020100300506032b657004220420' + seed),
    'Ed25519',
    false,
    ['sign'],
  )
  const publicBytes = fromHex(message.slice(20, 84))
  const publicKey = await crypto.subtle.importKey(
    'raw',
    publicBytes,
    'Ed25519',
    true,
    ['verify'],
  )
  const tx = {
    chainId: 'local-1',
    publicKey: publicBytes,
    recipient:
      '000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f',
    amount: 0x0102030405060708n,
    nonce: 9n,
  }
  assert.equal(hex(signingBytes(tx)), message)
  const bytes = await signTransfer(tx, privateKey)
  assert.equal(hex(bytes), message + signature)
  assert.equal(
    await publicAddress(publicKey),
    '21fe31dfa154a261626bf854046fd2271b7bed4b6abe45aa58877ef47f9721b9',
  )
  assert.equal(
    await crypto.subtle.verify(
      'Ed25519',
      publicKey,
      fromHex(signature),
      fromHex(message),
    ),
    true,
  )
  await assert.rejects(crypto.subtle.exportKey('pkcs8', privateKey))
  assert.equal(
    hex(Uint8Array.from(atob(base64(bytes)), (c) => c.charCodeAt(0))),
    hex(bytes),
  )
  assert.equal((await digest(bytes)).length, 64)
})

test('int64 values never pass through floating point', () => {
  assert.equal(integer('9223372036854775807'), MAX_INT64)
  assert.equal(integer('9007199254740993'), 9007199254740993n)
  for (const raw of ['9223372036854775808', '-1', '1.1', '1e3', '01', '', ' 1'])
    assert.throws(() => integer(raw))
  assert.throws(() => integer('0', 1n))
})

test('wire encoding uses UTF-8 byte lengths and signed big-endian integers', () => {
  const tx = {
    chainId: 'сеть',
    publicKey: new Uint8Array(32),
    recipient: 'ab'.repeat(32),
    amount: MAX_INT64,
    nonce: MAX_INT64,
  }
  const bytes = signingBytes(tx)
  const view = new DataView(bytes.buffer)
  assert.equal(view.getUint16(1, false), 8)
  assert.equal(view.getBigInt64(bytes.length - 16, false), MAX_INT64)
  assert.equal(view.getBigInt64(bytes.length - 8, false), MAX_INT64)
  for (const chainId of ['', '\ud800', 'a'.repeat(65536)])
    assert.throws(() => signingBytes({ ...tx, chainId }))
  assert.throws(() => signingBytes({ ...tx, amount: 0n }))
  assert.throws(() => signingBytes({ ...tx, nonce: -1n }))
  assert.throws(() => signingBytes({ ...tx, publicKey: new Uint8Array(31) }))
  assert.throws(() => address('x'.repeat(64)))
})
