import { deriveKeys, hex, PUBLIC_KEY_SIZE, SEED_SIZE, signTransfer } from './crypto.ts'
import type { Transfer } from './crypto.ts'
import type { Outcome, TxResult } from './api.ts'

export interface Wallet {
  publicKey: Uint8Array<ArrayBuffer>
  wrappingKey: CryptoKey
  iv: Uint8Array<ArrayBuffer>
  encryptedSeed: ArrayBuffer
}
export interface Pending {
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
    request.onsuccess = () => resolve(request.result)
    request.onerror = () =>
      reject(
        new Error(
          'Не удалось открыть хранилище кошелька. Проверьте настройки браузера.',
        ),
      )
    request.onblocked = () =>
      reject(new Error('Закройте другие вкладки кошелька и повторите попытку.'))
  })
}

async function read<T>(store: string, key: string): Promise<T | undefined> {
  const db = await database()
  try {
    return await new Promise((resolve, reject) => {
      const tx = db.transaction(store, 'readonly')
      const request = tx.objectStore(store).get(key)
      tx.oncomplete = () => resolve(request.result as T | undefined)
      tx.onabort = () =>
        reject(tx.error ?? new Error('Не удалось прочитать данные кошелька.'))
      tx.onerror = () =>
        reject(tx.error ?? new Error('Не удалось прочитать данные кошелька.'))
    })
  } finally {
    db.close()
  }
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
  const db = await database()
  let duplicate = false
  try {
    await new Promise<void>((resolve, reject) => {
      const tx = db.transaction('wallet', 'readwrite')
      const request = tx.objectStore('wallet').add(wallet, 'current')
      request.onerror = () => {
        duplicate = request.error?.name === 'ConstraintError'
      }
      tx.oncomplete = () => resolve()
      tx.onabort = () =>
        reject(tx.error ?? new Error('Не удалось сохранить ключ.'))
      tx.onerror = () =>
        reject(tx.error ?? new Error('Не удалось сохранить ключ.'))
    })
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
  } finally {
    db.close()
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

export function loadPending(
  chainId: string,
  sender: string,
): Promise<Pending | undefined> {
  return read('pending', JSON.stringify([chainId, sender]))
}

export async function savedTransfers(sender: string): Promise<Pending[]> {
  const db = await database()
  try {
    return await new Promise((resolve, reject) => {
      const tx = db.transaction('pending', 'readonly')
      const request = tx.objectStore('pending').getAll()
      tx.oncomplete = () =>
        resolve(
          (request.result as Pending[]).filter(
            (item) => item.sender === sender,
          ),
        )
      tx.onabort = () =>
        reject(new Error('Не удалось прочитать сохранённые переводы.'))
      tx.onerror = () =>
        reject(new Error('Не удалось прочитать сохранённые переводы.'))
    })
  } finally {
    db.close()
  }
}

export async function savePending(
  pending: Pending,
  reserve = false,
): Promise<void> {
  const db = await database()
  try {
    await new Promise<void>((resolve, reject) => {
      const tx = db.transaction('pending', 'readwrite')
      const store = tx.objectStore('pending')
      const key = JSON.stringify([pending.chainId, pending.sender])
      const request = store.get(key)
      let conflict = false
      request.onsuccess = () => {
        const previous = request.result as Pending | undefined
        if (reserve && previous?.status === 'unknown') {
          conflict = true
          tx.abort()
          return
        }
        if (!reserve && previous && previous.hash !== pending.hash) {
          conflict = true
          tx.abort()
          return
        }
        store.put(pending, key)
      }
      tx.oncomplete = () => resolve()
      tx.onabort = () =>
        reject(
          new Error(
            conflict
              ? 'В другой вкладке уже есть ожидающий перевод. Обновите кошелёк и проверьте его результат.'
              : 'Не удалось сохранить результат перевода.',
          ),
        )
      tx.onerror = () =>
        reject(tx.error ?? new Error('Не удалось сохранить перевод.'))
    })
  } finally {
    db.close()
  }
}
