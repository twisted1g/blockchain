import type { Account, Api, Block } from './api.ts'
import { address, integer } from './crypto.ts'
import { history, historySection, txTable } from './history.ts'
import { executionErrors } from './transfers.ts'
import { action, amount, coin, button, h, heading, link, message, notice, page, short, time } from './view.ts'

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

export async function blocksPage(api: Api, signal: AbortSignal, refresh: () => Promise<void>): Promise<void> {
  const status = await api.status(signal)
  if (signal.aborted) return
  page().innerHTML =
    heading(
      'ДАННЫЕ СЕТИ',
      'Обозреватель',
      'Каждый блок и каждый перевод — в одном месте.',
      button('↻ Обновить', 'refresh-blocks'),
    ) +
    `${searchForm()}<div class="stats-grid"><div class="card stat"><p>Последний блок</p><strong>#${amount(status.height)}</strong><span>Подтверждённая высота</span></div><div class="card stat"><p>Начало истории</p><strong>#${amount(status.earliest_height)}</strong><span>Первый доступный блок</span></div><div class="card stat"><p>Состояние сети</p><strong class="status-text">${status.catching_up ? 'Синхронизация' : 'В сети'}</strong><span>${h(status.chain_id)}</span></div></div><section class="card"><div class="section-heading"><div><p class="eyebrow">ЦЕПОЧКА БЛОКОВ</p><h2>Последние блоки</h2></div><span class="chip">История сети</span></div><div id="block-list"><p class="loading">Загружаем блоки…</p></div><div class="pagination"><span class="subtle small" id="snapshot"></span>${button('Показать ещё', 'more-blocks')}</div></section>`
  bindSearch()
  action('refresh-blocks', refresh)
  let items: Block[] = []
  let cursor = ''
  const more = document.querySelector<HTMLButtonElement>('#more-blocks')!
  more.hidden = true
  const load = async () => {
    const result = await api.blocks(cursor, signal)
    if (signal.aborted) return
    items = [...items, ...result.items]
    cursor = result.next_cursor
    document.querySelector('#block-list')!.innerHTML = items.length
      ? blocksTable(items)
      : '<div class="empty">Блоков пока нет.</div>'
    document.querySelector('#snapshot')!.textContent =
      `Снимок на высоте ${amount(result.snapshot_height)}`
    more.hidden = !cursor
  }
  action('more-blocks', load)
  await load()
}

function details(rows: [string, string][]): string {
  return `<dl class="details">${rows.map(([label, value]) => `<div><dt>${h(label)}</dt><dd>${value}</dd></div>`).join('')}</dl>`
}

export async function blockPage(
  height: string,
  api: Api,
  signal: AbortSignal,
): Promise<void> {
  const block = await api.block(integer(height, 1n), signal)
  if (signal.aborted) return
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

export async function transactionPage(
  hash: string,
  api: Api,
  signal: AbortSignal,
  refresh: () => Promise<void>,
): Promise<void> {
  const tx = await api.transaction(hash, signal)
  if (signal.aborted) return
  page().innerHTML =
    heading(
      'ОБОЗРЕВАТЕЛЬ / ТРАНЗАКЦИЯ',
      tx.kind ? 'Детали стейкинга' : 'Детали перевода',
      'Подпись, участники и результат исполнения.',
      button('↻ Проверить снова', 'refresh-tx'),
    ) +
    `<section class="card"><div class="section-heading"><h2>Транзакция</h2><span class="chip ${tx.code ? 'bad' : ''}">${tx.code ? `Ошибка ${tx.code}` : 'Подтверждено'}</span></div>${details(
      [
        ...(tx.kind ? [['Операция', tx.kind === 'bond' ? 'Внести стейк' : 'Вывести стейк'], ['Валидатор', `<code class="hash">${h(tx.validator_id)}</code>`]] as [string, string][] : []),
        ['Хеш', `<code class="hash">${tx.hash}</code>`],
        ['Сумма', tx.amount === undefined ? '—' : `${amount(tx.amount)} ${coin}`],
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
              ? (tx.kind ? 'Операция включена в блок. Изменение стейка и возврат средств применяются через 2 блока.' : 'Перевод выполнен')
              : (executionErrors[tx.code] ?? tx.log),
          ),
        ],
      ],
    )}</section>`
  action('refresh-tx', refresh)
}

function addressSummary(account: Account): string {
  return `<section class="card"><div class="account-address mono hash">${account.address}</div><div class="stats-grid address-stats"><div><p class="subtle">Подтверждённый баланс</p><strong>${amount(account.balance)} ${coin}</strong></div><div><p class="subtle">Следующий nonce</p><strong>${account.nonce}</strong></div><div><p class="subtle">Высота состояния</p><strong>#${account.height}</strong></div></div></section>`
}

export async function addressPage(
  owner: string,
  api: Api,
  signal: AbortSignal,
  refresh: () => Promise<void>,
): Promise<void> {
  const account = await api.account(owner, signal)
  if (signal.aborted) return
  page().innerHTML =
    heading(
      'ОБОЗРЕВАТЕЛЬ / АДРЕС',
      'Счёт в сети',
      'Баланс и подтверждённые входящие и исходящие переводы.',
      button('↻ Обновить', 'refresh-account'),
    ) +
    addressSummary(account) +
    historySection()
  action('refresh-account', refresh)
  await history(account.address, api, signal)
}
