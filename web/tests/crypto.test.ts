import assert from 'node:assert/strict'
import test from 'node:test'
import {
  address,
  base64,
  deriveKeys,
  digest,
  fromHex,
  hex,
  integer,
  MAX_INT64,
  publicAddress,
  PUBLIC_KEY_SIZE,
  signingBytes,
  signTransfer,
} from '../src/crypto.ts'
import { transactionVector as vector } from './transaction-vector.ts'

test('browser signing matches the Go ML-DSA-65 v2 vector', async () => {
  const { publicKey, secretKey } = deriveKeys(fromHex(vector.seed))
  const tx = {
    chainId: vector.chainId,
    publicKey,
    recipient: vector.recipient,
    amount: BigInt(vector.amount),
    nonce: BigInt(vector.nonce),
  }
  const message = signingBytes(tx)
  assert.equal(await digest(message), vector.messageHash)
  const bytes = signTransfer(tx, secretKey, false)
  assert.equal(await digest(bytes), vector.transactionHash)
  assert.equal(bytes.length - message.length, 3309)
  assert.equal(publicAddress(publicKey), vector.address)
  assert.equal(
    hex(Uint8Array.from(atob(base64(bytes)), (c) => c.charCodeAt(0))),
    hex(bytes),
  )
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
    publicKey: new Uint8Array(PUBLIC_KEY_SIZE),
    recipient: 'ab'.repeat(32),
    amount: MAX_INT64,
    nonce: MAX_INT64,
  }
  const bytes = signingBytes(tx)
  const view = new DataView(bytes.buffer)
  assert.equal(bytes[0], 2)
  assert.equal(view.getUint16(1, false), 8)
  assert.equal(hex(bytes.subarray(11 + PUBLIC_KEY_SIZE, -16)), tx.recipient)
  assert.equal(view.getBigInt64(bytes.length - 16, false), MAX_INT64)
  assert.equal(view.getBigInt64(bytes.length - 8, false), MAX_INT64)
  for (const chainId of ['', '\ud800', 'a'.repeat(65536)])
    assert.throws(() => signingBytes({ ...tx, chainId }))
  assert.throws(() => signingBytes({ ...tx, amount: 0n }))
  assert.throws(() => signingBytes({ ...tx, nonce: -1n }))
  assert.throws(() => signingBytes({ ...tx, publicKey: new Uint8Array(32) }))
  assert.doesNotThrow(() => signingBytes({ ...tx, chainId: '\ufeffa' }))
  assert.throws(() => address('x'.repeat(64)))
})
