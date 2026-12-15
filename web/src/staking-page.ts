import { ApiError } from './api.ts'
import type { Api, StakeValidator } from './api.ts'
import { hex, integer, publicAddress, PUBLIC_KEY_SIZE, SEED_SIZE } from './crypto.ts'
import { ownershipProof, readValidatorKey, validatorId, VALIDATOR_KEY_HEADER } from './staking-crypto.ts'
import type { StakeKind } from './staking-crypto.ts'
import { sendStake, validateStake } from './staking.ts'
import { retryTransfer } from './transfers.ts'
import { checkSupport, loadPending, loadWallet, savePending } from './wallet.ts'
import { pendingMarkup } from './wallet-page.ts'
import { action, amount, coin, button, h, heading, link, message, notice, page } from './view.ts'

let busy = false

function validatorMarkup(v: StakeValidator): string {
  return `<article class="card stake-validator"><p class="eyebrow">ВАЛИДАТОР</p><p class="mono hash">${h(v.id)}</p><dl class="stake-values"><div><dt>Активный стейк</dt><dd>${amount(v.active_stake)} ${coin}</dd></div><div><dt>Вес следующего блока</dt><dd>${amount(v.voting_power)}</dd></div><div><dt>Ожидает активации</dt><dd>${v.pending_kind ? `${v.pending_kind === 1 ? 'Взнос' : 'Вывод'} ${amount(v.pending_amount)} ${coin} на высоте #${amount(v.activation_height)}` : 'Нет'}</dd></div></dl><details><summary>Открытый ключ</summary><p class="mono hash">${h(v.public_key)}</p></details></article>`
}

export async function stakingPage(api: Api, signal: AbortSignal, refresh: (failure?: unknown) => Promise<void>): Promise<void> {
  checkSupport()
  const wallet = await loadWallet()
  if (signal.aborted) return
  if (!wallet) {
    page().innerHTML = heading('УЧАСТИЕ В СЕТИ', 'Стейкинг', 'Создайте кошелёк, чтобы управлять своим стейком.') + `<section class="card empty">${link('wallet', 'Открыть кошелёк', 'button primary')}</section>`
    return
  }
  const owner = publicAddress(wallet.publicKey)
  let state
  try { state = await api.staking(signal) } catch (error) {
    if (error instanceof ApiError && error.status === 501) {
      page().innerHTML = heading('УЧАСТИЕ В СЕТИ', 'Стейкинг', 'Эта сеть не поддерживает стейкинг.')
      return
    }
    throw error
  }
  const [account, pending] = await Promise.all([api.account(owner, signal), loadPending(state.chain_id, owner)])
  if (signal.aborted) return
  const owned = state.validators.filter((v) => v.owner === owner)
  const blocked = pending?.status === 'unknown'
  page().innerHTML = heading('УЧАСТИЕ В СЕТИ', 'Стейкинг', 'Вносите средства и управляйте весом своего валидатора.', button('↻ Обновить', 'refresh-staking')) +
    `<section class="card staking-overview"><p>Свободный баланс: <strong id="stake-balance">${amount(account.balance)} ${coin}</strong> · блок #${amount(account.height)}</p><p class="small subtle">Сеть ${h(state.chain_id)} · реестр на #${amount(state.height)}. Изменения веса и возврат средств применяются через ${state.activation_delay} блока после включения операции.</p><p class="small">Для участия нужен настроенный и работающий узел с соответствующим ключом голосования. ${link('wallet', 'Открыть кошелёк', 'text-button')}</p></section>
    <div id="stake-validators" class="stake-grid">${owned.length ? owned.map(validatorMarkup).join('') : '<section class="card empty">У этого кошелька пока нет валидаторов.</section>'}</div>
    <section class="card staking-operation"><h2>Операция со стейком</h2><form id="stake-form">
    <label for="stake-kind">Действие</label><select id="stake-kind"><option value="bond">Внести стейк</option><option value="unbond">Вывести стейк</option></select>
    <div id="stake-key-import"><label for="stake-key">Файл ключа голосования</label><input id="stake-key" type="file"><p class="small subtle">Ключ используется только в памяти для подписи владения. Он не сохраняется в браузере и не отправляется на сервер.</p></div>
    <div id="stake-owned-select" hidden><label for="stake-validator">Мой валидатор</label><select id="stake-validator">${owned.map((v) => `<option value="${v.id}">${h(v.id)} · ${amount(v.active_stake)} MonkeyMoney</option>`).join('')}</select></div>
    <p id="stake-selected-key" class="mono hash"></p><label for="stake-amount">Сумма стейка (${coin})</label><input id="stake-amount" inputmode="numeric" autocomplete="off" required pattern="[0-9]+"><p class="small subtle">Минимальный вход — ${amount(state.minimum_stake)} ${coin}. Частичный вывод должен оставлять не меньше этой суммы; полный вывод разрешён.</p>
    <button class="button primary" type="submit" ${blocked ? 'disabled' : ''}>Проверить операцию</button></form><div id="stake-review"></div></section><div id="pending">${pending ? pendingMarkup(pending) : ''}</div>`
  let imported: ReturnType<typeof readValidatorKey> | undefined
  let importGeneration = 0
  const clearKey = () => { imported?.secretKey.fill(0); imported = undefined }
  signal.addEventListener('abort', clearKey, { once: true })
  action('refresh-staking', refresh)
  const form = document.querySelector<HTMLFormElement>('#stake-form')!
  const kindInput = document.querySelector<HTMLSelectElement>('#stake-kind')!
  const keyInput = document.querySelector<HTMLInputElement>('#stake-key')!
  keyInput.onchange = async () => {
    const generation = ++importGeneration
    clearKey()
    document.querySelector('#stake-selected-key')!.textContent = ''
    const file = keyInput.files?.[0]
    if (!file) return
    let bytes: Uint8Array<ArrayBuffer> | undefined
    try {
      if (file.size !== VALIDATOR_KEY_HEADER.length + SEED_SIZE) throw new Error('Некорректный размер файла ключа голосования.')
      bytes = new Uint8Array(await file.arrayBuffer())
      if (signal.aborted || generation !== importGeneration) return
      imported = readValidatorKey(bytes)
      if (imported.publicKey.length !== PUBLIC_KEY_SIZE) throw new Error('Некорректный ключ.')
      document.querySelector('#stake-selected-key')!.textContent = `Валидатор: ${validatorId(hex(imported.publicKey))}`
    } catch (error) { if (generation === importGeneration) { clearKey(); if (!signal.aborted) notice(message(error)) } } finally { bytes?.fill(0); keyInput.value = '' }
  }
  kindInput.onchange = () => {
    importGeneration++
    clearKey()
    document.querySelector('#stake-selected-key')!.textContent = ''
    document.querySelector<HTMLElement>('#stake-key-import')!.hidden = kindInput.value !== 'bond'
    document.querySelector<HTMLElement>('#stake-owned-select')!.hidden = kindInput.value !== 'unbond'
  }
  const run = async (fn: () => Promise<void>) => {
    if (busy) return
    busy = true
    let failure: unknown
    try { await fn() } catch (error) { failure = error } finally { busy = false; clearKey() }
    if (!signal.aborted) await refresh(failure)
  }
  action('retry-pending', async () => { if (pending) await run(() => retryTransfer(api, pending)) })
  action('check-pending', async () => {
    if (!pending) return
    try {
      const current = await api.staking(signal)
      if (pending.networkId && pending.networkId !== current.network_id) throw new Error('Сохранённая операция относится к другому genesis.')
      const found = await api.transaction(pending.hash, signal)
      await savePending({ ...pending, status: found.status, result: found })
      if (!signal.aborted) await refresh()
    } catch (error) {
      if (signal.aborted) return
      if (error instanceof ApiError && error.status === 404) notice('Операция пока не найдена. Повторная отправка возможна только по вашему действию.', 'info')
      else notice(message(error))
    }
  })
  form.onsubmit = (event) => {
    event.preventDefault()
    try {
      if (busy || blocked) throw new Error('Сначала проверьте результат предыдущей операции.')
      const kind = kindInput.value as StakeKind
      const key = kind === 'bond' ? (imported ? hex(imported.publicKey) : '') : owned.find((v) => v.id === document.querySelector<HTMLSelectElement>('#stake-validator')!.value)?.public_key ?? ''
      if (!key) throw new Error(kind === 'bond' ? 'Выберите файл ключа голосования.' : 'У кошелька нет валидатора для вывода.')
      const value = integer(document.querySelector<HTMLInputElement>('#stake-amount')!.value.trim(), 1n)
      validateStake(state, owner, key, kind, value, account.balance)
      form.hidden = true
      document.querySelector('#stake-review')!.innerHTML = `<div class="review"><p class="eyebrow">ПРОВЕРЬТЕ СТЕЙКИНГ</p><h3>${kind === 'bond' ? 'Внести' : 'Вывести'} ${amount(value)} ${coin}</h3><p class="mono hash">${h(validatorId(key))}</p><p>Сеть ${h(state.chain_id)}. Изменения вступят в силу через ${state.activation_delay} блока после включения операции.</p><div class="button-row">${button('Подписать стейкинг', 'confirm-stake', 'button primary')}${button('Изменить', 'cancel-stake', 'text-button')}</div></div>`
      action('cancel-stake', async () => { form.hidden = false; document.querySelector('#stake-review')!.innerHTML = '' })
      action('confirm-stake', () => run(async () => {
        const proof = kind === 'bond' && imported ? ownershipProof(state.network_id, wallet.publicKey, key, imported.secretKey) : undefined
        clearKey()
        await sendStake(api, wallet, owner, state, key, kind, value, proof)
      }))
    } catch (error) { notice(message(error)) }
  }
}
