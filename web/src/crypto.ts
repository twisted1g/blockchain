export const MAX_INT64 = (1n << 63n) - 1n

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

export async function publicAddress(publicKey: CryptoKey): Promise<string> {
  return digest(new Uint8Array(await crypto.subtle.exportKey('raw', publicKey)))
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
    new TextDecoder('utf-8', { fatal: true }).decode(chain) !== tx.chainId
  ) {
    throw new Error('Некорректный идентификатор сети.')
  }
  if (tx.publicKey.length !== 32) throw new Error('Некорректный открытый ключ.')
  if (
    tx.amount < 1n ||
    tx.amount > MAX_INT64 ||
    tx.nonce < 0n ||
    tx.nonce > MAX_INT64
  ) {
    throw new Error('Сумма или nonce выходят за допустимый диапазон.')
  }
  const bytes = new Uint8Array(3 + chain.length + 32 + 32 + 16)
  const view = new DataView(bytes.buffer)
  bytes[0] = 1
  view.setUint16(1, chain.length, false)
  bytes.set(chain, 3)
  bytes.set(tx.publicKey, 3 + chain.length)
  bytes.set(fromHex(address(tx.recipient)), 35 + chain.length)
  view.setBigInt64(bytes.length - 16, tx.amount, false)
  view.setBigInt64(bytes.length - 8, tx.nonce, false)
  return bytes
}

export async function signTransfer(
  tx: Transfer,
  privateKey: CryptoKey,
): Promise<Uint8Array<ArrayBuffer>> {
  const message = signingBytes(tx)
  const signature = new Uint8Array(
    await crypto.subtle.sign('Ed25519', privateKey, message),
  )
  const bytes = new Uint8Array(message.length + signature.length)
  bytes.set(message)
  bytes.set(signature, message.length)
  return bytes
}
