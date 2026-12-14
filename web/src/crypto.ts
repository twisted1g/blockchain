import { sha3_256 } from '@noble/hashes/sha3.js'
import { ml_dsa65 } from '@noble/post-quantum/ml-dsa.js'

export const MAX_INT64 = (1n << 63n) - 1n
export const PUBLIC_KEY_SIZE = 1952
export const SEED_SIZE = 32
const addressDomain = new TextEncoder().encode('blockchain:address:v2\0')

export function hex(bytes: Uint8Array): string {
  return Array.from(bytes, (byte) => byte.toString(16).padStart(2, '0')).join(
    '',
  )
}

export function fromHex(value: string): Uint8Array<ArrayBuffer> {
  if (!/^(?:[0-9a-f]{2})+$/i.test(value))
    throw new Error('Некорректная шестнадцатеричная строка.')
  return Uint8Array.from(value.match(/../g)!, (part) => parseInt(part, 16))
}

export function address(value: string): string {
  if (!/^[0-9a-f]{64}$/i.test(value))
    throw new Error('Адрес должен содержать 64 шестнадцатеричных символа.')
  return value.toLowerCase()
}

export function integer(value: string, minimum = 0n): bigint {
  if (!/^(0|[1-9][0-9]*)$/.test(value))
    throw new Error('Введите целое число без дробной части.')
  const parsed = BigInt(value)
  if (parsed < minimum || parsed > MAX_INT64)
    throw new Error(`Число должно быть от ${minimum} до ${MAX_INT64}.`)
  return parsed
}

export function base64(bytes: Uint8Array): string {
  let value = ''
  for (const byte of bytes) value += String.fromCharCode(byte)
  return btoa(value)
}

export async function digest(bytes: Uint8Array<ArrayBuffer>): Promise<string> {
  return hex(new Uint8Array(await crypto.subtle.digest('SHA-256', bytes)))
}

export function publicAddress(publicKey: Uint8Array): string {
  return hex(sha3_256.create().update(addressDomain).update(publicKey).digest())
}

export function deriveKeys(seed: Uint8Array) {
  return ml_dsa65.keygen(seed)
}

export interface Transfer {
  chainId: string
  publicKey: Uint8Array<ArrayBuffer>
  recipient: string
  amount: bigint
  nonce: bigint
}

export function signingBytes(tx: Transfer): Uint8Array<ArrayBuffer> {
  const chain = new TextEncoder().encode(tx.chainId)
  if (
    !chain.length ||
    chain.length > 65535 ||
    new TextDecoder('utf-8', { fatal: true, ignoreBOM: true }).decode(chain) !== tx.chainId
  ) {
    throw new Error('Некорректный идентификатор сети.')
  }
  if (tx.publicKey.length !== PUBLIC_KEY_SIZE)
    throw new Error('Некорректный открытый ключ.')
  if (
    tx.amount < 1n ||
    tx.amount > MAX_INT64 ||
    tx.nonce < 0n ||
    tx.nonce > MAX_INT64
  ) {
    throw new Error('Сумма или nonce выходят за допустимый диапазон.')
  }
  const keyOffset = 3 + chain.length
  const recipientOffset = keyOffset + PUBLIC_KEY_SIZE
  const bytes = new Uint8Array(recipientOffset + 32 + 16)
  const view = new DataView(bytes.buffer)
  bytes[0] = 2
  view.setUint16(1, chain.length, false)
  bytes.set(chain, 3)
  bytes.set(tx.publicKey, keyOffset)
  bytes.set(fromHex(address(tx.recipient)), recipientOffset)
  view.setBigInt64(bytes.length - 16, tx.amount, false)
  view.setBigInt64(bytes.length - 8, tx.nonce, false)
  return bytes
}

export function signTransfer(
  tx: Transfer,
  secretKey: Uint8Array,
  extraEntropy?: false,
): Uint8Array<ArrayBuffer> {
  const message = signingBytes(tx)
  const signature = ml_dsa65.sign(message, secretKey, { extraEntropy })
  const bytes = new Uint8Array(message.length + signature.length)
  bytes.set(message)
  bytes.set(signature, message.length)
  return bytes
}
