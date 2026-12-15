import { address, base64, digest, integer, MAX_INT64 } from './crypto.ts'
import { validatorId, validatorPublic } from './staking-crypto.ts'

export interface StakeValidator {
  id: string
  public_key: string
  owner: string
  active_stake: bigint
  voting_power: bigint
  pending_kind: number
  pending_amount: bigint
  activation_height: bigint
}
export interface StakingState {
  chain_id: string
  network_id: string
  height: bigint
  effective_height: bigint
  minimum_stake: bigint
  activation_delay: bigint
  validators: StakeValidator[]
}

export interface Status {
  chain_id: string
  height: bigint
  earliest_height: bigint
  catching_up: boolean
}
export interface Account {
  address: string
  balance: bigint
  nonce: bigint
  height: bigint
}
export type Outcome = 'confirmed' | 'rejected' | 'failed' | 'unknown'
export interface TxResult {
  hash: string
  status: Outcome
  height?: bigint
  code?: number
  log?: string
}
export interface Transaction extends TxResult {
  kind?: 'bond' | 'unbond'
  validator_id?: string
  height: bigint
  code: number
  index: number
  bytes: string
  sender?: string
  recipient?: string
  amount?: bigint
  nonce?: bigint
}
export interface Block {
  height: bigint
  hash: string
  time: string
  proposer: string
  app_hash: string
  transactions: Transaction[]
}
export interface Page<T> {
  items: T[]
  snapshot_height: bigint
  next_cursor: string
}

export class ApiError extends Error {
  status: number
  code: string
  constructor(status: number, code: string, message: string) {
    super(message)
    this.status = status
    this.code = code
  }
}

type ObjectValue = Record<string, unknown>

function object(value: unknown): ObjectValue {
  if (!value || typeof value !== 'object' || Array.isArray(value))
    throw new Error('Некорректный ответ API.')
  return value as ObjectValue
}

function text(value: unknown): string {
  if (typeof value !== 'string') throw new Error('Некорректный ответ API.')
  return value
}

function number(value: unknown): number {
  if (
    typeof value !== 'number' ||
    !Number.isInteger(value) ||
    value < 0 ||
    value > 0xffffffff
  )
    throw new Error('Некорректный ответ API.')
  return value
}

function signedInteger(value: unknown): bigint {
  const raw = text(value)
  if (!/^-?(0|[1-9][0-9]*)$/.test(raw))
    throw new Error('Некорректное число в ответе API.')
  const decoded = BigInt(raw)
  if (decoded < -MAX_INT64 - 1n || decoded > MAX_INT64)
    throw new Error('Число в ответе API выходит за диапазон int64.')
  return decoded
}

function list<T>(value: unknown, decode: (item: unknown) => T): T[] {
  if (!Array.isArray(value)) throw new Error('Некорректный ответ API.')
  return value.map(decode)
}

function result(value: unknown): TxResult {
  const raw = object(value)
  const status = text(raw.status)
  if (!['confirmed', 'failed', 'rejected', 'unknown'].includes(status))
    throw new Error('Неизвестный результат перевода.')
  const height = raw.height === undefined ? undefined : integer(text(raw.height))
  const code = raw.code === undefined ? undefined : number(raw.code)
  if (
    status !== 'unknown' &&
    (height === undefined ||
      code === undefined ||
      (status === 'confirmed' && (height === 0n || code !== 0)) ||
      (status === 'failed' && (height === 0n || code === 0)) ||
      (status === 'rejected' && (height !== 0n || code === 0)))
  ) {
    throw new Error('Некорректный результат исполнения транзакции.')
  }
  return {
    hash: address(text(raw.hash)),
    status: status as Outcome,
    ...(height !== undefined ? { height } : {}),
    ...(code !== undefined ? { code } : {}),
    ...(raw.log !== undefined ? { log: text(raw.log) } : {}),
  }
}

function transaction(value: unknown): Transaction {
  const raw = object(value)
  const decoded = result({
    ...raw,
    status: raw.status ?? (raw.code === 0 ? 'confirmed' : 'failed'),
  })
  if (raw.kind !== undefined && raw.kind !== 'bond' && raw.kind !== 'unbond') throw new Error('Неизвестный тип стейкинга.')
  if (raw.kind !== undefined && !/^[0-9a-f]{40}$/.test(text(raw.validator_id))) throw new Error('Некорректный идентификатор валидатора.')
  return {
    ...decoded,
    ...(raw.kind !== undefined ? { kind: raw.kind as 'bond' | 'unbond', validator_id: text(raw.validator_id) } : {}),
    height: integer(text(raw.height)),
    code: number(raw.code),
    index: number(raw.index),
    bytes: text(raw.bytes),
    ...(raw.sender !== undefined ? { sender: address(text(raw.sender)) } : {}),
    ...(raw.recipient !== undefined
      ? { recipient: address(text(raw.recipient)) }
      : {}),
    ...(raw.amount !== undefined ? { amount: signedInteger(raw.amount) } : {}),
    ...(raw.nonce !== undefined ? { nonce: signedInteger(raw.nonce) } : {}),
  }
}

function block(value: unknown): Block {
  const raw = object(value)
  return {
    height: integer(text(raw.height)),
    hash: address(text(raw.hash)),
    time: text(raw.time),
    proposer: text(raw.proposer),
    app_hash: address(text(raw.app_hash)),
    transactions: list(raw.transactions, transaction),
  }
}

function page<T>(value: unknown, decode: (item: unknown) => T): Page<T> {
  const raw = object(value)
  return {
    items: list(raw.items, decode),
    snapshot_height: integer(text(raw.snapshot_height)),
    next_cursor: text(raw.next_cursor),
  }
}

export class Api {
  private base: string
  private fetcher: typeof fetch
  constructor(
    base = '/api/v1',
    fetcher: typeof fetch = globalThis.fetch.bind(globalThis),
  ) {
    this.base = base
    this.fetcher = fetcher
  }

  private async request(
    path: string,
    init: RequestInit = {},
    acceptRejection = false,
  ): Promise<unknown> {
    const response = await this.fetcher(this.base + path, {
      ...init,
      signal: AbortSignal.any([
        AbortSignal.timeout(20000),
        ...(init.signal ? [init.signal] : []),
      ]),
    })
    let body: unknown
    try {
      body = await response.json()
    } catch {
      if (response.status >= 500)
        throw new ApiError(
          response.status,
          'upstream_unavailable',
          'Узел временно недоступен.',
        )
      throw new Error(
        'Сервер вернул некорректный ответ. Повторите запрос позже.',
      )
    }
    if (!response.ok && !(acceptRejection && response.status === 422)) {
      const error = object(object(body).error)
      throw new ApiError(response.status, text(error.code), text(error.message))
    }
    return body
  }

  async status(signal?: AbortSignal): Promise<Status> {
    const raw = object(await this.request('/status', { signal }))
    if (typeof raw.catching_up !== 'boolean')
      throw new Error('Некорректный ответ API.')
    return {
      chain_id: text(raw.chain_id),
      height: integer(text(raw.height)),
      earliest_height: integer(text(raw.earliest_height)),
      catching_up: raw.catching_up,
    }
  }

  async account(value: string, signal?: AbortSignal): Promise<Account> {
    const raw = object(
      await this.request(`/accounts/${address(value)}`, { signal }),
    )
    return {
      address: address(text(raw.address)),
      balance: integer(text(raw.balance)),
      nonce: integer(text(raw.nonce)),
      height: integer(text(raw.height)),
    }
  }

  async staking(signal?: AbortSignal): Promise<StakingState> {
    const raw = object(await this.request('/staking', { signal }))
    if (!Array.isArray(raw.validators)) throw new Error('Некорректный реестр валидаторов.')
    const validators = raw.validators.map((value): StakeValidator => {
      const v = object(value)
      const key = validatorPublic(text(v.public_key))
      const id = text(v.id)
      const pending = number(v.pending_kind)
      if (id !== validatorId(key) || pending > 2) throw new Error('Некорректная запись валидатора.')
      return { id, public_key: key, owner: address(text(v.owner)), active_stake: integer(text(v.active_stake)), voting_power: integer(text(v.voting_power)), pending_kind: pending, pending_amount: integer(text(v.pending_amount)), activation_height: integer(text(v.activation_height)) }
    })
    if (new Set(validators.map((v) => v.id)).size !== validators.length) throw new Error('Повтор валидатора в реестре.')
    const state = { chain_id: text(raw.chain_id), network_id: address(text(raw.network_id)), height: integer(text(raw.height)), effective_height: integer(text(raw.effective_height), 1n), minimum_stake: integer(text(raw.minimum_stake), 1n), activation_delay: integer(text(raw.activation_delay), 1n), validators }
    if (state.effective_height !== state.height + 1n) throw new Error('Некорректная высота стейкинга.')
    return state
  }

  async transaction(hash: string, signal?: AbortSignal): Promise<Transaction> {
    const expected = address(hash)
    const tx = transaction(
      await this.request(`/transactions/${expected}`, { signal }),
    )
    if (tx.hash !== expected)
      throw new Error('Хеш ответа не совпал с запрошенной транзакцией.')
    return tx
  }

  async block(height: bigint, signal?: AbortSignal): Promise<Block> {
    integer(height.toString(), 1n)
    return block(await this.request(`/blocks/${height}`, { signal }))
  }

  async blocks(cursor = '', signal?: AbortSignal): Promise<Page<Block>> {
    return page(
      await this.request(
        `/blocks?limit=10&cursor=${encodeURIComponent(cursor)}`,
        { signal },
      ),
      block,
    )
  }

  async history(
    value: string,
    cursor = '',
    signal?: AbortSignal,
  ): Promise<Page<Transaction>> {
    return page(
      await this.request(
        `/accounts/${address(value)}/transactions?limit=10&cursor=${encodeURIComponent(cursor)}`,
        { signal },
      ),
      transaction,
    )
  }

  async broadcast(bytes: Uint8Array<ArrayBuffer>): Promise<TxResult> {
    const hash = await digest(bytes)
    try {
      const decoded = result(
        await this.request(
          '/transactions',
          {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ bytes: base64(bytes) }),
          },
          true,
        ),
      )
      if (decoded.hash !== hash)
        throw new Error('Хеш ответа не совпал с отправленной транзакцией.')
      return decoded
    } catch (error) {
      if (
        error instanceof ApiError &&
        error.status >= 400 &&
        error.status < 500
      )
        throw error
      return { hash, status: 'unknown' }
    }
  }
}
