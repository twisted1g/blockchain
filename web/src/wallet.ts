import { deriveKeys, hex, PUBLIC_KEY_SIZE, SEED_SIZE, signTransfer } from './crypto.ts'
import type { Transfer } from './crypto.ts'
import type { Outcome, TxResult } from './api.ts'
import { signStake } from './staking-crypto.ts'
import type { Stake, StakeKind } from './staking-crypto.ts'

export interface Wallet {
  publicKey: Uint8Array<ArrayBuffer>
  wrappingKey: CryptoKey
  iv: Uint8Array<ArrayBuffer>
  encryptedSeed: ArrayBuffer
}
export interface Pending {
  kind?: StakeKind
  validatorPublicKey?: string
  networkId?: string
  chainId: string
  sender: string
  recipient: string
  amount: string
  nonce: string
  bytes: Uint8Array<ArrayBuffer>
  hash: string
  status: Outcome
  result?: TxResult
}

async function database(): Promise<IDBDatabase> {
  return new Promise((resolve, reject) => {
    let request: IDBOpenDBRequest
    try {
      request = indexedDB.open('blockchain-wallet-v2', 1)
    } catch {
      reject(
        new Error(
          'Браузер запретил хранилище кошелька. Разрешите хранение данных сайта или откройте обычное окно браузера.',
        ),
      )
      return
    }
    request.onupgradeneeded = () => {
      request.result.createObjectStore('wallet')
      request.result.createObjectStore('pending')
    }
    request.onsuccess = () => {
      const db = request.result
      db.onversionchange = () => db.close()
      resolve(db)
    }
    request.onerror = () =>
      reject(
        new Error(
          'Не удалось открыть хранилище кошелька. Проверьте настройки браузера.',
        ),
      )
    request.onblocked = () => {
      // The open request can still succeed after another tab releases the DB.
      request.onsuccess = () => request.result.close()
      reject(new Error('Закройте другие вкладки кошелька и повторите попытку.'))
    }
  })
}

type Store = 'wallet' | 'pending'

async function transact<T>(
  name: Store,
  mode: IDBTransactionMode,
  run: (store: IDBObjectStore, tx: IDBTransaction) => () => T,
  errorMessage: () => string,
): Promise<T> {
  const db = await database()
  try {
    return await new Promise((resolve, reject) => {
      const tx = db.transaction(name, mode)
      tx.onabort = () => reject(tx.error ?? new Error(errorMessage()))
      const result = run(tx.objectStore(name), tx)
      tx.oncomplete = () => resolve(result())
    })
  } finally {
    db.close()
  }
}

function read<T>(store: Store, key: string): Promise<T | undefined> {
  return transact(
    store,
    'readonly',
    (records) => {
      const request = records.get(key)
      return () => request.result as T | undefined
    },
    () => 'Не удалось прочитать данные кошелька.',
  )
}

export function checkSupport(): void {
  if (
    !globalThis.isSecureContext ||
    !globalThis.crypto?.subtle ||
    !globalThis.indexedDB
  ) {
    throw new Error(
      'Для кошелька нужны HTTPS или localhost, Web Crypto и IndexedDB.',
    )
  }
}

async function decryptSeed(wallet: Wallet): Promise<Uint8Array<ArrayBuffer>> {
  return new Uint8Array(await crypto.subtle.decrypt(
    { name: 'AES-GCM', iv: wallet.iv, additionalData: wallet.publicKey },
    wallet.wrappingKey,
    wallet.encryptedSeed,
  ))
}

export async function loadWallet(): Promise<Wallet | undefined> {
  const wallet = await read<Wallet>('wallet', 'current')
  if (!wallet) return undefined
  if (
    wallet.publicKey?.length !== PUBLIC_KEY_SIZE ||
    wallet.iv?.length !== 12 ||
    wallet.encryptedSeed?.byteLength !== SEED_SIZE + 16 ||
    wallet.wrappingKey?.type !== 'secret' ||
    wallet.wrappingKey.extractable ||
    wallet.wrappingKey.algorithm.name !== 'AES-GCM'
  ) {
    throw new Error('Не удалось проверить сохранённый ключ кошелька.')
  }
  try {
    const seed = await decryptSeed(wallet)
    seed.fill(0)
  } catch {
    throw new Error(
      'Не удалось проверить сохранённую пару ключей. Данные кошелька не изменены.',
    )
  }
  return wallet
}

export async function createWallet(): Promise<Wallet> {
  checkSupport()
  const wrappingKey = await crypto.subtle.generateKey(
    { name: 'AES-GCM', length: 256 }, false, ['encrypt', 'decrypt'],
  )
  const iv = crypto.getRandomValues(new Uint8Array(12))
  const seed = crypto.getRandomValues(new Uint8Array(SEED_SIZE))
  let wallet: Wallet
  try {
    const { publicKey, secretKey } = deriveKeys(seed)
    secretKey.fill(0)
    const encryptedSeed = await crypto.subtle.encrypt(
      { name: 'AES-GCM', iv, additionalData: publicKey }, wrappingKey, seed,
    )
    wallet = { publicKey, wrappingKey, iv, encryptedSeed }
  } finally {
    seed.fill(0)
  }
  let duplicate = false
  try {
    await transact(
      'wallet',
      'readwrite',
      (records) => {
        const request = records.add(wallet, 'current')
        request.onerror = () => {
          duplicate = request.error?.name === 'ConstraintError'
        }
        return () => undefined
      },
      () => 'Не удалось сохранить ключ.',
    )
  } catch (error) {
    if (!duplicate) {
      if (error instanceof DOMException && error.name === 'DataCloneError')
        throw new Error(
          'Браузер не поддерживает сохранение ключа кошелька. Используйте современную версию Chrome, Edge или Firefox.',
        )
      throw error
    }
    const existing = await loadWallet()
    if (!existing) throw error
    return existing
  }
  const saved = await loadWallet()
  if (!saved || hex(saved.publicKey) !== hex(wallet.publicKey))
    throw new Error('Не удалось проверить сохранение кошелька.')
  return saved
}

export async function signWalletTransfer(
  tx: Omit<Transfer, 'publicKey'>,
  wallet: Wallet,
): Promise<Uint8Array<ArrayBuffer>> {
  const seed = await decryptSeed(wallet)
  try {
    const { publicKey, secretKey } = deriveKeys(seed)
    try {
      if (hex(publicKey) !== hex(wallet.publicKey))
        throw new Error('Не удалось проверить сохранённую пару ключей.')
      return signTransfer({ ...tx, publicKey }, secretKey)
    } finally {
      secretKey.fill(0)
    }
  } finally {
    seed.fill(0)
  }
}

export async function signWalletStake(tx: Omit<Stake, 'publicKey'>, wallet: Wallet): Promise<Uint8Array<ArrayBuffer>> {
  const seed = await decryptSeed(wallet)
  try {
    const { publicKey, secretKey } = deriveKeys(seed)
    try {
      if (hex(publicKey) !== hex(wallet.publicKey)) throw new Error('Не удалось проверить сохранённую пару ключей.')
      return signStake({ ...tx, publicKey }, secretKey)
    } finally { secretKey.fill(0) }
  } finally { seed.fill(0) }
}

function pendingKey(chainId: string, sender: string): string {
  return JSON.stringify([chainId, sender])
}

export function loadPending(
  chainId: string,
  sender: string,
): Promise<Pending | undefined> {
  return read('pending', pendingKey(chainId, sender))
}

export async function savedTransfers(sender: string): Promise<Pending[]> {
  const entries = await transact(
    'pending',
    'readonly',
    (records) => {
      const request = records.getAll()
      return () => request.result as Pending[]
    },
    () => 'Не удалось прочитать сохранённые переводы.',
  )
  return entries.filter((item) => item.sender === sender)
}

export function savePending(pending: Pending, reserve = false): Promise<void> {
  const key = pendingKey(pending.chainId, pending.sender)
  let conflict = false
  return transact(
    'pending',
    'readwrite',
    (records, tx) => {
      const request = records.get(key)
      request.onsuccess = () => {
        const previous = request.result as Pending | undefined
        if (reserve ? previous?.status === 'unknown' : previous?.hash !== pending.hash) {
          conflict = true
          tx.abort()
          return
        }
        if (!reserve && previous) {
          // Keep a committed result when a late response arrives from another tab.
          if (previous.status === 'confirmed' || previous.status === 'failed') return
          if (previous.status === 'rejected' && pending.status === 'unknown') return
        }
        records.put(pending, key)
      }
      return () => undefined
    },
    () =>
      conflict
        ? 'В другой вкладке изменился последний перевод. Обновите кошелёк и проверьте результат.'
        : 'Не удалось сохранить результат перевода.',
  )
}
