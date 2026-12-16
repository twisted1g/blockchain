import { ApiError } from './api.ts'
import type { Account, Api, Status } from './api.ts'
import { address, integer, publicAddress } from './crypto.ts'
import { history, historySection } from './history.ts'
import { executionErrors, retryTransfer, sendTransfer } from './transfers.ts'
import { action, amount, coin, button, h, heading, link, message, notice, page, short } from './view.ts'
import {
  checkSupport,
  createWallet,
  loadPending,
  loadWallet,
  savePending,
  savedTransfers,
} from './wallet.ts'
import type { Pending } from './wallet.ts'

let busy = false

const outcomeLabels = {
  confirmed: 'Перевод подтверждён',
  rejected: 'Перевод отклонён',
  failed: 'Ошибка исполнения',
  unknown: 'Подтверждение пока неизвестно',
}
export function pendingMarkup(pending: Pending, connected = true): string {
  const color =
    pending.status === 'confirmed'
      ? 'success'
      : pending.status === 'unknown'
        ? 'waiting'
        : 'failure'
  const controls =
    connected && pending.status === 'unknown'
      ? `<div class="button-row">${button('Проверить результат', 'check-pending')}${button('Повторить отправку', 'retry-pending', 'text-button')}</div>`
      : ''
  const note =
    pending.status === 'unknown'
      ? 'Проверьте результат по хешу после подключения к сети. Автоматическая повторная отправка отключена.'
      : pending.status === 'confirmed'
        ? ''
        : (executionErrors[pending.result?.code ?? 0] ??
          pending.result?.log ??
          'Запрос отклонён. Обновите данные перед следующей отправкой.')
  const staking = pending.kind !== undefined
  const label = staking ? { confirmed: 'Операция стейкинга подтверждена', rejected: 'Операция стейкинга отклонена', failed: 'Ошибка исполнения стейкинга', unknown: 'Подтверждение пока неизвестно' }[pending.status] : outcomeLabels[pending.status]
  return `<div class="transfer-result ${color}"><span class="eyebrow">${staking ? 'ПОСЛЕДНИЙ СТЕЙКИНГ' : 'ПОСЛЕДНИЙ ПЕРЕВОД'} · ${h(pending.chainId)}</span><h3>${label}</h3><p>${staking ? (pending.kind === 'bond' ? 'Внести' : 'Вывести') + ' ' : ''}${amount(BigInt(pending.amount))} ${coin} → ${h(short(pending.recipient))}</p><p>${link(`tx/${pending.hash}`, pending.hash, 'mono hash')}</p>${note ? `<p class="small">${h(note)}</p>` : ''}${controls}</div>`
}

function walletAddress(owner: string): string {
  return `<div class="address-box">
    <label>Адрес кошелька</label>
    <div><code id="wallet-address">${owner}</code>${button('Копировать', 'copy-address', 'copy-button')}</div>
  </div>`
}

function bindCopyAddress(owner: string, signal: AbortSignal): void {
  action('copy-address', async () => {
    await navigator.clipboard.writeText(owner)
    if (!signal.aborted) notice('Адрес скопирован.', 'success')
  })
}

export async function walletPage(
  api: Api,
  signal: AbortSignal,
  refresh: (failure?: unknown) => Promise<void>,
): Promise<void> {
  page().innerHTML =
    heading(
      'ЛИЧНЫЙ КАБИНЕТ',
      'Мой кошелёк',
      'Ваши MonkeyMoney, переводы и история операций.',
    ) + '<div class="card loading">Открываем кошелёк…</div>'
  checkSupport()
  const wallet = await loadWallet()
  if (signal.aborted) return
  if (!wallet) {
    page().innerHTML =
      heading(
        'ЛИЧНЫЙ КАБИНЕТ',
        'Мой кошелёк',
        'Ваши MonkeyMoney, переводы и история операций.',
      ) +
      `<section class="card welcome"><img class="welcome-mascot" src="/monkey.svg" alt="Дружелюбная обезьяна BananaChain" width="96" height="96"><p class="eyebrow">ДОБРО ПОЖАЛОВАТЬ В BANANACHAIN</p><h2>Ваши MonkeyMoney — под рукой</h2><p>Создайте кошелёк, пополните его MonkeyMoney<br class="desktop-only"> и отправьте первый перевод.</p>${button('Создать кошелёк <span>↗</span>', 'create-wallet', 'button primary')}<p class="small subtle">Ключ хранится только в этом браузере. Очистка данных сайта приведёт к потере доступа к кошельку.</p></section>`
    action('create-wallet', async () => {
      await createWallet()
      if (!signal.aborted) await refresh()
    })
    return
  }
  const owner = publicAddress(wallet.publicKey)
  let status: Status
  let account: Account
  try {
    status = await api.status(signal)
    account = await api.account(owner, signal)
  } catch (error) {
    if (signal.aborted) return
    const saved = await savedTransfers(owner)
    if (signal.aborted) return
    page().innerHTML =
      heading(
        'ЛИЧНЫЙ КАБИНЕТ',
        'Мой кошелёк',
        'Адрес и сохранённые результаты доступны без сети.',
        button('↻ Обновить', 'refresh-wallet'),
      ) +
      `<section class="card offline-wallet">
        <p class="eyebrow">БАЛАНС ВРЕМЕННО НЕДОСТУПЕН</p>
        <h2>Подключение к узлу прервано</h2>
        ${walletAddress(owner)}
      </section>
      <div id="pending">${saved.map((item) => pendingMarkup(item, false)).join('')}</div>`
    action('refresh-wallet', refresh)
    bindCopyAddress(owner, signal)
    notice(message(error))
    return
  }
  const pending = await loadPending(status.chain_id, owner)
  if (signal.aborted) return
  page().innerHTML =
    heading(
      'ЛИЧНЫЙ КАБИНЕТ',
      'Мой кошелёк',
      'Ваши MonkeyMoney, переводы и история операций.',
      button('↻ Обновить', 'refresh-wallet'),
    ) +
    `<div class="wallet-grid">
      <section class="balance-card"><p class="eyebrow">ДОСТУПНЫЙ БАЛАНС</p>
        <div class="balance" id="balance">${amount(account.balance)} ${coin}</div>
        <span class="balance-caption">MonkeyMoney · ваша монета в BananaChain</span>
        ${walletAddress(owner)}
        <div class="balance-meta"><span>Сеть <b>${h(status.chain_id)}</b></span><span>Блок <b>${amount(account.height)}</b></span></div></section>
      <section class="card transfer-card">
        <p class="eyebrow">ПЕРЕВОД БЕЗ КОМИССИИ</p><h2>Отправить средства <span>↗</span></h2>
        <form id="transfer-form">
          <label for="recipient">Адрес получателя</label>
          <input id="recipient" name="recipient" autocomplete="off" placeholder="64 символа адреса" required minlength="64" maxlength="64" pattern="[0-9a-fA-F]{64}">
          <label for="amount">Сумма перевода</label><div class="amount-input"><input id="amount" name="amount" inputmode="numeric" autocomplete="off" placeholder="0" required pattern="[0-9]+"><span>${coin}</span></div><p class="small subtle">Комиссия сети <strong>0 ${coin}</strong></p>
          <button class="button primary" type="submit" ${pending?.status === 'unknown' ? 'disabled' : ''}>Продолжить <span>→</span></button>
        </form><div id="review"></div>
      </section>
    </div>
    <div id="pending">${pending ? pendingMarkup(pending) : ''}</div>${account.balance === 0n ? '<p class="funding-hint">Чтобы получить MonkeyMoney, скопируйте адрес кошелька и передайте его отправителю.</p>' : ''}${historySection()}`
  action('refresh-wallet', refresh)
  bindCopyAddress(owner, signal)
  action('check-pending', async () => {
    if (!pending) return
    try {
      if (pending.networkId) {
        const state = await api.staking(signal)
        if (state.network_id !== pending.networkId || state.chain_id !== pending.chainId)
          throw new Error('Сохранённая операция относится к другой сети.')
      }
      const found = await api.transaction(pending.hash, signal)
      await savePending({ ...pending, status: found.status, result: found })
      if (!signal.aborted) await refresh()
    } catch (error) {
      if (signal.aborted) return
      if (error instanceof ApiError && error.status === 404)
        notice(
          'Транзакция пока не найдена. Она может ещё ожидать подтверждения или индексации.',
          'info',
        )
      else throw error
    }
  })
  const runTransfer = async (run: () => Promise<void>) => {
    if (busy) return
    busy = true
    let failure: unknown
    try {
      await run()
    } catch (error) {
      failure = error
    } finally {
      busy = false
    }
    if (!signal.aborted) await refresh(failure)
  }
  action('retry-pending', async () => {
    if (pending) await runTransfer(() => retryTransfer(api, pending))
  })
  document.querySelector<HTMLFormElement>('#transfer-form')!.onsubmit = async (
    event,
  ) => {
    event.preventDefault()
    document.querySelector('#notice')!.innerHTML = ''
    try {
      if (busy || pending?.status === 'unknown')
        throw new Error('Сначала проверьте результат предыдущего перевода.')
      const recipient = address(
        document.querySelector<HTMLInputElement>('#recipient')!.value.trim(),
      )
      if (recipient === owner)
        throw new Error('Нельзя отправить перевод самому себе.')
      const value = integer(
        document.querySelector<HTMLInputElement>('#amount')!.value.trim(),
        1n,
      )
      if (value > account.balance)
        throw new Error('Недостаточно средств для перевода.')
      document.querySelector('#review')!.innerHTML =
        `<div class="review"><p class="eyebrow">ПРОВЕРЬТЕ ПЕРЕВОД</p><h3>${amount(value)} ${coin}</h3><p class="mono hash">${recipient}</p><p class="small subtle">Сеть ${h(status.chain_id)} · комиссия 0 ${coin}</p><div class="button-row">${button('Подписать и отправить', 'confirm-transfer', 'button primary')}${button('Изменить', 'cancel-transfer', 'text-button')}</div></div>`
      document.querySelector<HTMLFormElement>('#transfer-form')!.hidden = true
      action('cancel-transfer', async () => {
        document.querySelector('#review')!.innerHTML = ''
        document.querySelector<HTMLFormElement>('#transfer-form')!.hidden =
          false
      })
      action('confirm-transfer', () =>
        runTransfer(() => sendTransfer(api, wallet, owner, status.chain_id, recipient, value)),
      )
    } catch (error) {
      if (!signal.aborted) notice(message(error))
    }
  }
  await history(owner, api, signal)
}
