import { publicAddress } from './crypto.ts'
import type { Outcome, TxResult } from './api.ts'

export interface Wallet {
  version: 1
  privateKey: CryptoKey
  publicKey: CryptoKey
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
      request = indexedDB.open('blockchain-wallet', 1)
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

export async function checkSupport(): Promise<void> {
  if (
    !globalThis.isSecureContext ||
    !globalThis.crypto?.subtle ||
    !globalThis.indexedDB
  ) {
    throw new Error(
      'Для кошелька нужны HTTPS или localhost, Web Crypto и IndexedDB.',
    )
  }
  try {
    const pair = (await crypto.subtle.generateKey('Ed25519', false, [
      'sign',
      'verify',
    ])) as CryptoKeyPair
    await crypto.subtle.sign('Ed25519', pair.privateKey, new Uint8Array([1]))
  } catch {
    throw new Error(
      'Браузер не поддерживает Ed25519. Обновите браузер или откройте кошелёк в современной версии Chrome, Edge или Firefox.',
    )
  }
}

export async function loadWallet(): Promise<Wallet | undefined> {
  const wallet = await read<Wallet>('wallet', 'current')
  if (!wallet) return undefined
  if (
    wallet.version !== 1 ||
    !wallet.privateKey ||
    !wallet.publicKey ||
    wallet.privateKey.extractable ||
    wallet.privateKey.type !== 'private' ||
    wallet.publicKey.type !== 'public' ||
    wallet.privateKey.algorithm.name !== 'Ed25519'
  ) {
    throw new Error('Не удалось проверить сохранённый ключ кошелька.')
  }
  try {
    const challenge = crypto.getRandomValues(new Uint8Array(32))
    const signature = await crypto.subtle.sign(
      'Ed25519',
      wallet.privateKey,
      challenge,
    )
    if (
      !(await crypto.subtle.verify(
        'Ed25519',
        wallet.publicKey,
        signature,
        challenge,
      ))
    )
      throw new Error('Key mismatch')
  } catch {
    throw new Error(
      'Не удалось проверить сохранённую пару ключей. Данные кошелька не изменены.',
    )
  }
  return wallet
}

export async function createWallet(): Promise<Wallet> {
  await checkSupport()
  const keys = (await crypto.subtle.generateKey('Ed25519', false, [
    'sign',
    'verify',
  ])) as CryptoKeyPair
  const wallet: Wallet = {
    version: 1,
    privateKey: keys.privateKey,
    publicKey: keys.publicKey,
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
  if (
    !saved ||
    (await publicAddress(saved.publicKey)) !==
      (await publicAddress(wallet.publicKey))
  )
    throw new Error('Не удалось проверить сохранение кошелька.')
  return saved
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
