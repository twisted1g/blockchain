import './style.css'
import { Api, ApiError } from './api.ts'
import type { Account, Block, Status, Transaction, TxResult } from './api.ts'
import {
  address,
  digest,
  integer,
  publicAddress,
  signTransfer,
} from './crypto.ts'
import {
  checkSupport,
  createWallet,
  loadPending,
  loadWallet,
  savePending,
  savedTransfers,
} from './wallet.ts'
import type { Pending, Wallet } from './wallet.ts'

const api = new Api()
const root = document.querySelector<HTMLDivElement>('#app')!
let view = 0
let controller = new AbortController()
let wallet: Wallet | undefined
let busy = false

function h(value: unknown): string {
  return String(value ?? '').replace(
    /[&<>"']/g,
    (c) =>
      ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' })[
        c
      ]!,
  )
}

function short(value: string): string {
  return value.length > 22 ? `${value.slice(0, 10)}…${value.slice(-8)}` : value
}
function amount(value: bigint): string {
  return new Intl.NumberFormat('ru-RU').format(value)
}
function time(value: string): string {
  return new Intl.DateTimeFormat('ru-RU', {
    day: 'numeric',
    month: 'short',
    hour: '2-digit',
    minute: '2-digit',
  }).format(new Date(value))
}
function link(path: string, label: unknown, className = ''): string {
  return `<a class="${className}" href="#/${path}">${h(label)}</a>`
}
function button(
  label: string,
  id: string,
  className = 'button secondary',
): string {
  return `<button type="button" class="${className}" id="${id}">${label}</button>`
}
function page(): HTMLElement {
  return document.querySelector('#page')!
}
function current(id: number): boolean {
  return id === view
}

function message(error: unknown): string {
  if (error instanceof ApiError) {
    if (error.code === 'index_not_ready')
      return 'История ещё индексируется. Обновите её через несколько секунд.'
    if (error.status === 404)
      return 'Запись пока не найдена. Транзакция может ещё ожидать подтверждения или индексации.'
    if (error.status >= 500)
      return 'Узел временно недоступен. Повторите запрос позже.'
  }
  if (error instanceof TypeError)
    return 'Не удалось связаться с сетью. Проверьте подключение и повторите запрос.'
  return error instanceof Error
    ? error.message
    : 'Не удалось выполнить действие.'
}

function notice(value: string, kind = 'error'): void {
  const target = document.querySelector('#notice')!
  target.innerHTML = `<div class="notice ${kind}" role="${kind === 'error' ? 'alert' : 'status'}">${h(value)}</div>`
}

function action(id: string, run: () => Promise<void>): void {
  const target = document.getElementById(id) as HTMLButtonElement | null
  if (!target) return
  const origin = view
  target.onclick = async () => {
    target.disabled = true
    document.querySelector('#notice')!.innerHTML = ''
    try {
      await run()
    } catch (error) {
      if (current(origin)) notice(message(error))
    } finally {
      if (target.isConnected) target.disabled = false
    }
  }
}

root.innerHTML = `<aside class="sidebar">
  <a class="brand" href="#/wallet"><span class="brand-mark">▥</span>блок<span class="brand-dot">.</span></a>
  <p class="sidebar-label">ВАША СЕТЬ</p>
  <nav aria-label="Главная навигация"><a href="#/wallet" data-nav="wallet"><span>▣</span> Кошелёк</a><a href="#/blocks" data-nav="blocks"><span>▦</span> Обозреватель</a></nav>
  <div class="sidebar-bottom"><span class="network-dot"></span><span id="network-label">Подключение к сети</span><small id="network-height">Локальный тестнет</small></div>
</aside>
<div class="workspace"><header class="topbar"><span class="eyebrow">УЧЕБНЫЙ БЛОКЧЕЙН</span><span class="testnet-badge">Тестовая сеть</span></header><main><div id="notice" aria-live="polite"></div><div id="page"></div></main><footer>Блок · локальный тестнет<span>4 валидатора · переводы без комиссии</span></footer></div>`

async function network(): Promise<void> {
  try {
    const status = await api.status()
    document.querySelector('#network-label')!.textContent = status.catching_up
      ? 'Синхронизация'
      : 'Сеть подключена'
    document.querySelector('#network-height')!.textContent =
      `${status.chain_id} · блок ${amount(status.height)}`
    document
      .querySelector('.network-dot')!
      .classList.toggle('offline', status.catching_up)
  } catch {
    document.querySelector('#network-label')!.textContent = 'Сеть недоступна'
    document.querySelector('#network-height')!.textContent =
      'Проверьте подключение'
    document.querySelector('.network-dot')!.classList.add('offline')
  }
}

function heading(
  kicker: string,
  title: string,
  description: string,
  extra = '',
): string {
  return `<div class="page-heading"><div><p class="eyebrow">${h(kicker)}</p><h1>${h(title)}</h1><p class="subtle">${h(description)}</p></div>${extra}</div>`
}

function txTable(items: Transaction[], owner?: string): string {
  if (!items.length)
    return '<div class="empty"><span>↔</span><h3>Переводов пока нет</h3><p>Подтверждённые переводы появятся здесь.</p></div>'
  return `<div class="table-scroll"><table><thead><tr><th>Транзакция</th><th>${owner ? 'Направление / адрес' : 'Отправитель → получатель'}</th><th>Сумма</th><th>Блок</th></tr></thead><tbody>${items
    .map((tx) => {
      const incoming = tx.recipient === owner
      const counterparty = incoming ? tx.sender : tx.recipient
      return `<tr><td>${link(`tx/${tx.hash}`, short(tx.hash), 'mono')}<small>${tx.code === 0 ? 'Подтверждено' : `Ошибка ${tx.code}`}</small></td><td>${owner ? `<span class="direction ${incoming ? 'incoming' : ''}">${incoming ? '↙ Входящий' : '↗ Исходящий'}</span>${counterparty ? link(`address/${counterparty}`, short(counterparty), 'mono small') : '—'}` : `${tx.sender ? link(`address/${tx.sender}`, short(tx.sender), 'mono small') : '—'}<span class="subtle"> → </span>${tx.recipient ? link(`address/${tx.recipient}`, short(tx.recipient), 'mono small') : '—'}`}</td><td class="number ${owner && incoming ? 'positive' : ''}">${tx.amount === undefined ? '—' : `${owner ? (incoming ? '+' : '−') : ''}${amount(tx.amount)}`}<small>единиц</small></td><td>${link(`blocks/${tx.height}`, `#${tx.height}`)}</td></tr>`
    })
    .join('')}</tbody></table></div>`
}

function historySection(): string {
  return `<section class="card history"><div class="section-heading"><div><p class="eyebrow">АКТИВНОСТЬ</p><h2>История переводов</h2></div>${button('Обновить', 'refresh-history', 'text-button')}</div><div id="history-list"><p class="loading">Загружаем историю…</p></div><div class="pagination"><span class="subtle small" id="snapshot"></span>${button('Показать ещё', 'more-history')}</div></section>`
}

async function history(
  owner: string,
  id: number,
  signal: AbortSignal,
): Promise<void> {
  let items: Transaction[] = []
  let cursor = ''
  const load = async (reset = false) => {
    const result = await api.history(owner, reset ? '' : cursor, signal)
    if (!current(id)) return
    if (reset) items = []
    const known = new Set(items.map((tx) => tx.hash))
    items.push(...result.items.filter((tx) => !known.has(tx.hash)))
    cursor = result.next_cursor
    document.querySelector('#history-list')!.innerHTML = txTable(items, owner)
    document.querySelector('#snapshot')!.textContent =
      `История до блока ${amount(result.snapshot_height)}`
    document.querySelector<HTMLButtonElement>('#more-history')!.hidden = !cursor
  }
  action('refresh-history', () => load(true))
  action('more-history', () => load())
  try {
    await load()
  } catch (error) {
    if (current(id)) {
      document.querySelector('#history-list')!.innerHTML =
        `<div class="empty"><p>${h(message(error))}</p></div>`
      document.querySelector<HTMLButtonElement>('#more-history')!.hidden = true
    }
  }
}

const outcomeLabels = {
  confirmed: 'Перевод подтверждён',
  rejected: 'Перевод отклонён',
  failed: 'Ошибка исполнения',
  unknown: 'Подтверждение пока неизвестно',
}
const executionErrors: Record<number, string> = {
  1: 'Некорректный формат транзакции.',
  2: 'Транзакция подписана для другой сети.',
  3: 'Неверная подпись.',
  4: 'Сумма должна быть положительной.',
  5: 'Нельзя отправить перевод самому себе.',
  6: 'Nonce уже использован или изменился. Обновите баланс.',
  7: 'Недостаточно средств.',
  8: 'Превышен допустимый диапазон числа.',
}

function pendingMarkup(pending: Pending, connected = true): string {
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
  return `<div class="transfer-result ${color}"><span class="eyebrow">ПОСЛЕДНИЙ ПЕРЕВОД · ${h(pending.chainId)}</span><h3>${outcomeLabels[pending.status]}</h3><p>${amount(BigInt(pending.amount))} единиц → ${h(short(pending.recipient))}</p><p>${link(`tx/${pending.hash}`, pending.hash, 'mono hash')}</p>${note ? `<p class="small">${h(note)}</p>` : ''}${controls}</div>`
}

async function walletPage(id: number, signal: AbortSignal): Promise<void> {
  page().innerHTML =
    heading(
      'ЛИЧНЫЙ КАБИНЕТ',
      'Мой кошелёк',
      'Ваши средства и переводы в локальной сети.',
    ) + '<div class="card loading">Открываем кошелёк…</div>'
  await checkSupport()
  wallet = await loadWallet()
  if (!current(id)) return
  if (!wallet) {
    page().innerHTML =
      heading(
        'ЛИЧНЫЙ КАБИНЕТ',
        'Мой кошелёк',
        'Ваши средства и переводы в локальной сети.',
      ) +
      `<section class="card welcome"><div class="welcome-symbol">▥</div><p class="eyebrow">НАЧНИТЕ С КОШЕЛЬКА</p><h2>Ваша точка входа в сеть</h2><p>Создайте кошелёк, пополните его тестовыми единицами<br class="desktop-only"> и отправьте первый перевод.</p>${button('Создать кошелёк <span>↗</span>', 'create-wallet', 'button primary')}<p class="small subtle">Ключ хранится только в этом браузере. Очистка данных сайта приведёт к потере доступа к кошельку.</p></section>`
    action('create-wallet', async () => {
      wallet = await createWallet()
      if (current(id)) await route()
    })
    return
  }
  const owner = await publicAddress(wallet.publicKey)
  let status: Status
  let account: Account
  try {
    status = await api.status(signal)
    account = await api.account(owner, signal)
  } catch (error) {
    if (!current(id) || signal.aborted) return
    const saved = await savedTransfers(owner)
    if (!current(id)) return
    page().innerHTML =
      heading(
        'ЛИЧНЫЙ КАБИНЕТ',
        'Мой кошелёк',
        'Адрес и сохранённые результаты доступны без сети.',
        button('↻ Обновить', 'refresh-wallet'),
      ) +
      `<section class="card offline-wallet"><p class="eyebrow">БАЛАНС ВРЕМЕННО НЕДОСТУПЕН</p><h2>Подключение к узлу прервано</h2><div class="address-box"><label>Адрес кошелька</label><div><code id="wallet-address">${owner}</code>${button('Копировать', 'copy-address', 'copy-button')}</div></div></section><div id="pending">${saved.map((item) => pendingMarkup(item, false)).join('')}</div>`
    action('refresh-wallet', route)
    action('copy-address', async () => {
      await navigator.clipboard.writeText(owner)
      notice('Адрес скопирован.', 'success')
    })
    notice(message(error))
    return
  }
  let pending = await loadPending(status.chain_id, owner)
  if (!current(id)) return
  page().innerHTML =
    heading(
      'ЛИЧНЫЙ КАБИНЕТ',
      'Мой кошелёк',
      'Ваши средства и переводы в локальной сети.',
      button('↻ Обновить', 'refresh-wallet'),
    ) +
    `<div class="wallet-grid"><section class="balance-card"><p class="eyebrow">ДОСТУПНЫЙ БАЛАНС</p><div class="balance" id="balance">${amount(account.balance)} <span>ед.</span></div><span class="balance-caption">Тестовые единицы · без комиссии</span><div class="address-box"><label>Адрес кошелька</label><div><code id="wallet-address">${owner}</code>${button('Копировать', 'copy-address', 'copy-button')}</div></div><div class="balance-meta"><span>Сеть <b>${h(status.chain_id)}</b></span><span>Блок <b>${amount(account.height)}</b></span></div></section><section class="card transfer-card"><p class="eyebrow">ПЕРЕВОД БЕЗ КОМИССИИ</p><h2>Отправить средства <span>↗</span></h2><form id="transfer-form"><label for="recipient">Адрес получателя</label><input id="recipient" name="recipient" autocomplete="off" placeholder="64 символа адреса" required minlength="64" maxlength="64" pattern="[0-9a-fA-F]{64}"><label for="amount">Сумма перевода</label><div class="amount-input"><input id="amount" name="amount" inputmode="numeric" autocomplete="off" placeholder="0" required pattern="[0-9]+"><span>ед.</span></div><p class="small subtle">Комиссия сети <strong>0 ед.</strong></p><button class="button primary" type="submit" ${pending?.status === 'unknown' || busy ? 'disabled' : ''}>Продолжить <span>→</span></button></form><div id="review"></div></section></div><div id="pending">${pending ? pendingMarkup(pending) : ''}</div>${account.balance === 0n ? '<p class="funding-hint">Для пополнения скопируйте адрес и отправьте на него тестовые единицы через CLI.</p>' : ''}${historySection()}`
  action('refresh-wallet', route)
  action('copy-address', async () => {
    await navigator.clipboard.writeText(owner)
    notice('Адрес скопирован.', 'success')
  })
  const showPending = () => {
    if (!current(id)) return
    document.querySelector('#pending')!.innerHTML = pending
      ? pendingMarkup(pending)
      : ''
    document.querySelector<HTMLButtonElement>(
      '#transfer-form button[type=submit]',
    )!.disabled = pending?.status === 'unknown' || busy
    action('check-pending', async () => {
      if (!pending) return
      try {
        const found = await api.transaction(pending.hash, signal)
        pending = { ...pending, status: found.status, result: found }
        await savePending(pending)
        if (current(id)) await route()
      } catch (error) {
        if (error instanceof ApiError && error.status === 404)
          notice(
            'Транзакция пока не найдена. Она может ещё ожидать подтверждения или индексации.',
            'info',
          )
        else throw error
      }
    })
    action('retry-pending', async () => {
      if (!pending || busy) return
      busy = true
      let failure: unknown
      try {
        let result: TxResult
        try {
          result = await api.transaction(pending.hash)
        } catch (error) {
          if (!(error instanceof ApiError) || error.status !== 404) throw error
          result = await api.broadcast(pending.bytes)
          if (result.status === 'rejected' && result.code === 6)
            result = { hash: pending.hash, status: 'unknown' }
        }
        pending = { ...pending, status: result.status, result }
        await savePending(pending)
      } catch (error) {
        failure = error
      } finally {
        busy = false
        if (current(id)) {
          await route()
          if (failure) notice(message(failure))
        }
      }
    })
  }
  showPending()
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
        `<div class="review"><p class="eyebrow">ПРОВЕРЬТЕ ПЕРЕВОД</p><h3>${amount(value)} ед.</h3><p class="mono hash">${recipient}</p><p class="small subtle">Сеть ${h(status.chain_id)} · комиссия 0 ед.</p><div class="button-row">${button('Подписать и отправить', 'confirm-transfer', 'button primary')}${button('Изменить', 'cancel-transfer', 'text-button')}</div></div>`
      document.querySelector<HTMLFormElement>('#transfer-form')!.hidden = true
      action('cancel-transfer', async () => {
        document.querySelector('#review')!.innerHTML = ''
        document.querySelector<HTMLFormElement>('#transfer-form')!.hidden =
          false
      })
      action('confirm-transfer', async () => {
        if (!wallet || busy) return
        busy = true
        let submitted: Pending | undefined
        let failure: unknown
        try {
          const latestStatus = await api.status()
          if (
            latestStatus.chain_id !== status.chain_id ||
            latestStatus.catching_up
          )
            throw new Error(
              'Сеть изменилась или синхронизируется. Обновите кошелёк.',
            )
          const latest = await api.account(owner)
          if (latest.balance < value)
            throw new Error('Баланс изменился: недостаточно средств.')
          const publicKey = new Uint8Array(
            await crypto.subtle.exportKey('raw', wallet.publicKey),
          )
          const bytes = await signTransfer(
            {
              chainId: status.chain_id,
              publicKey,
              recipient,
              amount: value,
              nonce: latest.nonce,
            },
            wallet.privateKey,
          )
          submitted = {
            chainId: status.chain_id,
            sender: owner,
            recipient,
            amount: value.toString(),
            nonce: latest.nonce.toString(),
            bytes,
            hash: await digest(bytes),
            status: 'unknown',
          }
          await savePending(submitted, true)
          const result = await api.broadcast(bytes)
          submitted = { ...submitted, status: result.status, result }
          await savePending(submitted)
        } catch (error) {
          if (
            submitted &&
            error instanceof ApiError &&
            error.status >= 400 &&
            error.status < 500
          ) {
            await savePending({
              ...submitted,
              status: 'rejected',
              result: {
                hash: submitted.hash,
                status: 'rejected',
                log: error.message,
              },
            })
          }
          failure = error
        } finally {
          busy = false
          if (current(id)) {
            await route()
            if (failure) notice(message(failure))
          }
        }
      })
    } catch (error) {
      if (current(id)) notice(message(error))
    }
  }
  await history(owner, id, signal)
}

function searchForm(): string {
  return `<form class="search-form" id="search-form"><label class="sr-only" for="search-kind">Искать по</label><select id="search-kind"><option value="blocks">Высота блока</option><option value="tx">Хеш транзакции</option><option value="address">Адрес</option></select><label class="sr-only" for="search">Поиск</label><input id="search" placeholder="Найдите блок, транзакцию или адрес" required autocomplete="off"><button type="submit" class="button primary">Найти <span>↗</span></button></form>`
}

function bindSearch(): void {
  document.querySelector<HTMLFormElement>('#search-form')!.onsubmit = (
    event,
  ) => {
    event.preventDefault()
    try {
      const kind =
        document.querySelector<HTMLSelectElement>('#search-kind')!.value
      const value = document
        .querySelector<HTMLInputElement>('#search')!
        .value.trim()
      const normalized =
        kind === 'blocks' ? integer(value, 1n).toString() : address(value)
      location.hash = `#/${kind}/${normalized}`
    } catch (error) {
      notice(message(error))
    }
  }
}

function blocksTable(items: Block[]): string {
  return `<div class="table-scroll"><table><thead><tr><th>Блок</th><th>Время</th><th>Транзакции</th><th>Хеш блока</th></tr></thead><tbody>${items.map((block) => `<tr><td>${link(`blocks/${block.height}`, `#${block.height}`, 'block-link')}</td><td>${h(time(block.time))}</td><td><span class="count">${block.transactions.length}</span></td><td>${link(`blocks/${block.height}`, short(block.hash), 'mono small')}</td></tr>`).join('')}</tbody></table></div>`
}

async function blocksPage(id: number, signal: AbortSignal): Promise<void> {
  const status = await api.status(signal)
  if (!current(id)) return
  page().innerHTML =
    heading(
      'ДАННЫЕ СЕТИ',
      'Обозреватель',
      'Каждый блок и каждый перевод — в одном месте.',
      button('↻ Обновить', 'refresh-blocks'),
    ) +
    `${searchForm()}<div class="stats-grid"><div class="card stat"><p>Последний блок</p><strong>#${amount(status.height)}</strong><span>Подтверждённая высота</span></div><div class="card stat"><p>Валидаторы</p><strong>4 <span class="live-dot"></span></strong><span>Локальный тестнет</span></div><div class="card stat"><p>Состояние сети</p><strong class="status-text">${status.catching_up ? 'Синхронизация' : 'В сети'}</strong><span>${h(status.chain_id)}</span></div></div><section class="card"><div class="section-heading"><div><p class="eyebrow">ЦЕПОЧКА БЛОКОВ</p><h2>Последние блоки</h2></div><span class="chip">CometBFT</span></div><div id="block-list"><p class="loading">Загружаем блоки…</p></div><div class="pagination"><span class="subtle small" id="snapshot"></span>${button('Показать ещё', 'more-blocks')}</div></section>`
  bindSearch()
  action('refresh-blocks', route)
  let items: Block[] = []
  let cursor = ''
  const load = async () => {
    const result = await api.blocks(cursor, signal)
    if (!current(id)) return
    items = [...items, ...result.items]
    cursor = result.next_cursor
    document.querySelector('#block-list')!.innerHTML = items.length
      ? blocksTable(items)
      : '<div class="empty">Блоков пока нет.</div>'
    document.querySelector('#snapshot')!.textContent =
      `Снимок на высоте ${amount(result.snapshot_height)}`
    document.querySelector<HTMLButtonElement>('#more-blocks')!.hidden = !cursor
  }
  action('more-blocks', load)
  await load()
}

function details(rows: [string, string][]): string {
  return `<dl class="details">${rows.map(([label, value]) => `<div><dt>${h(label)}</dt><dd>${value}</dd></div>`).join('')}</dl>`
}

async function blockPage(
  height: string,
  id: number,
  signal: AbortSignal,
): Promise<void> {
  const block = await api.block(integer(height, 1n), signal)
  if (!current(id)) return
  page().innerHTML =
    heading(
      'ОБОЗРЕВАТЕЛЬ / БЛОК',
      `Блок #${block.height}`,
      'Подтверждённый блок и результаты его транзакций.',
      link('blocks', '← Все блоки', 'button secondary'),
    ) +
    `<section class="card">${details([
      ['Время', h(time(block.time))],
      ['Хеш блока', `<code class="hash">${block.hash}</code>`],
      ['Хеш состояния', `<code class="hash">${block.app_hash}</code>`],
      ['Валидатор', `<code class="hash">${h(block.proposer)}</code>`],
      ['Транзакции', String(block.transactions.length)],
    ])}</section><section class="card"><div class="section-heading"><h2>Транзакции блока</h2></div>${txTable(block.transactions)}</section>`
}

async function transactionPage(
  hash: string,
  id: number,
  signal: AbortSignal,
): Promise<void> {
  const tx = await api.transaction(hash, signal)
  if (!current(id)) return
  page().innerHTML =
    heading(
      'ОБОЗРЕВАТЕЛЬ / ТРАНЗАКЦИЯ',
      'Детали перевода',
      'Подпись, участники и результат исполнения.',
      button('↻ Проверить снова', 'refresh-tx'),
    ) +
    `<section class="card"><div class="section-heading"><h2>Транзакция</h2><span class="chip ${tx.code ? 'bad' : ''}">${tx.code ? `Ошибка ${tx.code}` : 'Подтверждено'}</span></div>${details(
      [
        ['Хеш', `<code class="hash">${tx.hash}</code>`],
        ['Сумма', tx.amount === undefined ? '—' : `${amount(tx.amount)} ед.`],
        [
          'Отправитель',
          tx.sender
            ? link(`address/${tx.sender}`, tx.sender, 'mono hash')
            : '—',
        ],
        [
          'Получатель',
          tx.recipient
            ? link(`address/${tx.recipient}`, tx.recipient, 'mono hash')
            : '—',
        ],
        ['Блок', link(`blocks/${tx.height}`, `#${tx.height}`)],
        ['Позиция в блоке', String(tx.index)],
        ['Nonce', tx.nonce?.toString() ?? '—'],
        [
          'Результат',
          h(
            tx.code === 0
              ? 'Перевод выполнен'
              : (executionErrors[tx.code] ?? tx.log),
          ),
        ],
      ],
    )}</section>`
  action('refresh-tx', route)
}

function addressSummary(account: Account): string {
  return `<section class="card"><div class="account-address mono hash">${account.address}</div><div class="stats-grid address-stats"><div><p class="subtle">Подтверждённый баланс</p><strong>${amount(account.balance)} <small>ед.</small></strong></div><div><p class="subtle">Следующий nonce</p><strong>${account.nonce}</strong></div><div><p class="subtle">Высота состояния</p><strong>#${account.height}</strong></div></div></section>`
}

async function addressPage(
  owner: string,
  id: number,
  signal: AbortSignal,
): Promise<void> {
  const account = await api.account(owner, signal)
  if (!current(id)) return
  page().innerHTML =
    heading(
      'ОБОЗРЕВАТЕЛЬ / АДРЕС',
      'Счёт в сети',
      'Баланс и подтверждённые входящие и исходящие переводы.',
      button('↻ Обновить', 'refresh-account'),
    ) +
    addressSummary(account) +
    historySection()
  action('refresh-account', route)
  await history(account.address, id, signal)
}

async function route(): Promise<void> {
  controller.abort()
  controller = new AbortController()
  const id = ++view
  const signal = controller.signal
  document.querySelector('#notice')!.innerHTML = ''
  const [kind = 'wallet', value] = location.hash.replace(/^#\/?/, '').split('/')
  document
    .querySelectorAll<HTMLAnchorElement>('[data-nav]')
    .forEach((item) =>
      item.classList.toggle(
        'active',
        item.dataset.nav === (kind === 'wallet' ? 'wallet' : 'blocks'),
      ),
    )
  page().innerHTML = '<div class="card loading">Загружаем данные…</div>'
  void network()
  try {
    if (kind === 'wallet' || kind === '') await walletPage(id, signal)
    else if (kind === 'blocks' && !value) await blocksPage(id, signal)
    else if (kind === 'blocks' && value) await blockPage(value, id, signal)
    else if (kind === 'tx' && value) await transactionPage(value, id, signal)
    else if (kind === 'address' && value) await addressPage(value, id, signal)
    else throw new Error('Страница не найдена.')
  } catch (error) {
    if (!current(id) || signal.aborted) return
    page().innerHTML =
      heading(
        'НЕ УДАЛОСЬ ОТКРЫТЬ СТРАНИЦУ',
        'Попробуем ещё раз',
        message(error),
      ) +
      `<section class="card empty">${button('Повторить запрос', 'retry-page')}${link('blocks', 'Открыть обозреватель', 'text-button')}</section>`
    action('retry-page', route)
  }
}

window.addEventListener('hashchange', () => {
  void route()
})
void route()
setInterval(() => {
  if (!document.hidden) void network()
}, 15000)
