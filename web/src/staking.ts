import type { Api, StakingState, StakeValidator } from './api.ts'
import { digest } from './crypto.ts'
import type { StakeKind } from './staking-crypto.ts'
import { validatorId, validatorPublic } from './staking-crypto.ts'
import { broadcastPending } from './transfers.ts'
import { loadPending, signWalletStake } from './wallet.ts'
import type { Pending, Wallet } from './wallet.ts'

export function validateStake(state: StakingState, owner: string, key: string, kind: StakeKind, amount: bigint, balance: bigint): StakeValidator | undefined {
  validatorPublic(key)
  const validator = state.validators.find((v) => v.public_key === key)
  if (validator && validator.owner !== owner) throw new Error('Ключ валидатора принадлежит другому кошельку.')
  if (validator?.pending_kind) throw new Error('Дождитесь активации предыдущей операции валидатора.')
  if (amount < 1n) throw new Error('Сумма должна быть положительной.')
  if (kind === 'bond') {
    if (amount > balance) throw new Error('Недостаточно свободных средств для стейкинга.')
    if ((!validator || validator.active_stake === 0n) && amount < state.minimum_stake)
      throw new Error(`Минимальный вход — ${state.minimum_stake} MonkeyMoney.`)
  } else {
    if (!validator || amount > validator.active_stake) throw new Error('Недостаточно активного стейка.')
    const remaining = validator.active_stake - amount
    if (remaining > 0n && remaining < state.minimum_stake) throw new Error(`Остаток должен быть не меньше ${state.minimum_stake}, либо выведите весь стейк.`)
  }
  return validator
}

export async function sendStake(api: Api, wallet: Wallet, owner: string, reviewed: StakingState, key: string, kind: StakeKind, amount: bigint, proof?: Uint8Array<ArrayBuffer>): Promise<void> {
  if ((await loadPending(reviewed.chain_id, owner))?.status === 'unknown') throw new Error('Сначала проверьте результат предыдущей операции.')
  const [status, state, account] = await Promise.all([api.status(), api.staking(), api.account(owner)])
  if (status.catching_up || status.chain_id !== reviewed.chain_id || state.chain_id !== reviewed.chain_id || state.network_id !== reviewed.network_id)
    throw new Error('Сеть изменилась или синхронизируется. Обновите страницу.')
  validateStake(state, owner, key, kind, amount, account.balance)
  const bytes = await signWalletStake({ chainId: state.chain_id, kind, validatorPublicKey: key, amount, nonce: account.nonce, ...(proof ? { ownershipProof: proof } : {}) }, wallet)
  const pending: Pending = { chainId: state.chain_id, networkId: state.network_id, sender: owner, recipient: validatorId(key), validatorPublicKey: key, kind, amount: amount.toString(), nonce: account.nonce.toString(), bytes, hash: await digest(bytes), status: 'unknown' }
  await broadcastPending(api, pending)
}
