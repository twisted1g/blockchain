import { ml_dsa65 } from '@noble/post-quantum/ml-dsa.js'
import { sha3_256 } from '@noble/hashes/sha3.js'
import { address, deriveKeys, fromHex, hex, MAX_INT64, publicAddress, PUBLIC_KEY_SIZE, SEED_SIZE } from './crypto.ts'

export type StakeKind = 'bond' | 'unbond'
export const SIGNATURE_SIZE = 3309
export const VALIDATOR_KEY_HEADER = new TextEncoder().encode('blockchain:pos:validator:v1\0')
export interface Stake {
  chainId: string
  kind: StakeKind
  publicKey: Uint8Array<ArrayBuffer>
  validatorPublicKey: string
  amount: bigint
  nonce: bigint
  ownershipProof?: Uint8Array<ArrayBuffer>
}

export function validatorPublic(value: string): string {
  if (!new RegExp(`^[0-9a-f]{${PUBLIC_KEY_SIZE * 2}}$`, 'i').test(value))
    throw new Error('Некорректный открытый ключ валидатора.')
  return value.toLowerCase()
}

export function validatorId(value: string): string {
  return hex(sha3_256.create().update(new TextEncoder().encode('blockchain:pos:v1:validator\0')).update(fromHex(validatorPublic(value))).digest().slice(0, 20))
}

export function readValidatorKey(bytes: Uint8Array<ArrayBuffer>) {
  if (bytes.length !== VALIDATOR_KEY_HEADER.length + SEED_SIZE ||
      !VALIDATOR_KEY_HEADER.every((value, i) => bytes[i] === value))
    throw new Error('Нужен файл ключа голосования PoS v1. Файл кошелька или сетевого ключа не подходит.')
  const seed = bytes.slice(VALIDATOR_KEY_HEADER.length)
  try { return deriveKeys(seed) } finally { seed.fill(0) }
}

export function ownershipProof(networkId: string, walletPublic: Uint8Array, validatorPublicKey: string, secretKey: Uint8Array, extraEntropy?: false): Uint8Array<ArrayBuffer> {
  if (walletPublic.length !== PUBLIC_KEY_SIZE) throw new Error('Некорректный ключ кошелька.')
  const domain = new TextEncoder().encode('blockchain:pos:v1:ownership\0')
  const network = fromHex(address(networkId))
  const owner = fromHex(publicAddress(walletPublic))
  const validator = fromHex(validatorPublic(validatorPublicKey))
  const message = new Uint8Array(domain.length + network.length + owner.length + validator.length)
  let offset = 0
  for (const part of [domain, network, owner, validator]) { message.set(part, offset); offset += part.length }
  return ml_dsa65.sign(message, secretKey, { extraEntropy })
}

export function stakingSigningBytes(tx: Stake): Uint8Array<ArrayBuffer> {
  const chain = new TextEncoder().encode(tx.chainId)
  if (!chain.length || chain.length > 50 || new TextDecoder('utf-8', { fatal: true, ignoreBOM: true }).decode(chain) !== tx.chainId)
    throw new Error('Некорректный идентификатор сети.')
  if (tx.publicKey.length !== PUBLIC_KEY_SIZE || tx.amount < 1n || tx.amount > MAX_INT64 || tx.nonce < 0n || tx.nonce > MAX_INT64)
    throw new Error('Некорректные поля операции стейкинга.')
  if ((tx.kind === 'bond' && tx.ownershipProof?.length !== SIGNATURE_SIZE) || (tx.kind === 'unbond' && tx.ownershipProof !== undefined))
    throw new Error('Некорректная подпись владения ключом валидатора.')
  if (tx.kind !== 'bond' && tx.kind !== 'unbond') throw new Error('Неизвестная операция стейкинга.')
  const proof = tx.ownershipProof ?? new Uint8Array()
  const bytes = new Uint8Array(3 + chain.length + 1 + 2 * PUBLIC_KEY_SIZE + 16 + proof.length)
  const view = new DataView(bytes.buffer)
  bytes[0] = 3; view.setUint16(1, chain.length, false); bytes.set(chain, 3)
  let offset = 3 + chain.length
  bytes[offset++] = tx.kind === 'bond' ? 1 : 2
  bytes.set(tx.publicKey, offset); offset += PUBLIC_KEY_SIZE
  bytes.set(fromHex(validatorPublic(tx.validatorPublicKey)), offset); offset += PUBLIC_KEY_SIZE
  view.setBigInt64(offset, tx.amount, false); view.setBigInt64(offset + 8, tx.nonce, false)
  bytes.set(proof, offset + 16)
  return bytes
}

export function signStake(tx: Stake, secretKey: Uint8Array, extraEntropy?: false): Uint8Array<ArrayBuffer> {
  const message = stakingSigningBytes(tx)
  const signature = ml_dsa65.sign(message, secretKey, { extraEntropy })
  const bytes = new Uint8Array(message.length + signature.length)
  bytes.set(message); bytes.set(signature, message.length)
  return bytes
}
