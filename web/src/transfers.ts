import { ApiError } from './api.ts'
import type { Api, TxResult } from './api.ts'
import { digest } from './crypto.ts'
import { loadPending, savePending, signWalletTransfer } from './wallet.ts'
import type { Pending, Wallet } from './wallet.ts'

export const executionErrors: Record<number, string> = {
  1: 'Некорректный формат транзакции.',
  2: 'Транзакция подписана для другой сети.',
  3: 'Неверная подпись.',
  4: 'Сумма должна быть положительной.',
  5: 'Нельзя отправить перевод самому себе.',
  6: 'Nonce уже использован или изменился. Обновите баланс.',
  7: 'Недостаточно средств.',
  8: 'Превышен допустимый диапазон числа.',
  9: 'Ключ валидатора принадлежит другому кошельку.',
  10: 'Неверная подпись владения ключом валидатора.',
  11: 'У валидатора уже есть ожидающая операция стейкинга.',
  12: 'Стейк или остаток после вывода меньше минимального.',
  13: 'Недостаточно активного стейка.',
  14: 'Операция нарушает допустимое число активных валидаторов.',
  15: 'Валидатор не зарегистрирован.',
  16: 'Конфликт идентификаторов валидаторов.',
}

async function requireChain(api: Api, chainId: string): Promise<void> {
  const status = await api.status()
  if (status.chain_id !== chainId || status.catching_up)
    throw new Error('Сеть изменилась или синхронизируется. Обновите кошелёк.')
}

async function recordResult(pending: Pending, result: TxResult): Promise<void> {
  await savePending({ ...pending, status: result.status, result })
}

export async function retryTransfer(api: Api, pending: Pending): Promise<void> {
  // A different tab may have already resolved or replaced this transfer.
  const saved = await loadPending(pending.chainId, pending.sender)
  if (saved?.hash !== pending.hash || saved.status !== 'unknown') return
  await requireChain(api, saved.chainId)
  if (saved.networkId) {
    const state = await api.staking()
    if (state.network_id !== saved.networkId || state.chain_id !== saved.chainId)
      throw new Error('Сеть изменилась. Сохранённая операция относится к другому genesis.')
  }
  try {
    await recordResult(saved, await api.transaction(saved.hash))
  } catch (error) {
    if (!(error instanceof ApiError) || error.status !== 404) throw error
    const result = await api.broadcast(saved.bytes)
    // The original transfer may already be committed and waiting for indexing.
    if (result.status === 'rejected' && result.code === 6) return
    await recordResult(saved, result)
  }
}

export async function sendTransfer(
  api: Api,
  wallet: Wallet,
  sender: string,
  chainId: string,
  recipient: string,
  amount: bigint,
): Promise<void> {
  await requireChain(api, chainId)
  const account = await api.account(sender)
  if (account.balance < amount)
    throw new Error('Баланс изменился: недостаточно средств.')
  const bytes = await signWalletTransfer({ chainId, recipient, amount, nonce: account.nonce }, wallet)
  const pending: Pending = {
    chainId,
    sender,
    recipient,
    amount: amount.toString(),
    nonce: account.nonce.toString(),
    bytes,
    hash: await digest(bytes),
    status: 'unknown',
  }
  await broadcastPending(api, pending)
}

export async function broadcastPending(api: Api, pending: Pending): Promise<void> {
  await savePending(pending, true)

  let result: TxResult
  try {
    result = await api.broadcast(pending.bytes)
  } catch (error) {
    if (error instanceof ApiError && error.status >= 400 && error.status < 500) {
      await recordResult(pending, { hash: pending.hash, status: 'rejected', log: error.message })
    }
    throw error
  }
  await recordResult(pending, result)
}
