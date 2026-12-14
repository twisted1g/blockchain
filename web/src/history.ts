import type { Api, Page, Transaction } from './api.ts'
import { action, amount, button, h, link, message, short } from './view.ts'

export function txTable(items: Transaction[], owner?: string): string {
  if (!items.length)
    return '<div class="empty"><span>↔</span><h3>Переводов пока нет</h3><p>Подтверждённые переводы появятся здесь.</p></div>'
  const addressLink = (value?: string) =>
    value ? link(`address/${value}`, short(value), 'mono small') : '—'
  const rows = items.map((tx) => {
    const incoming = owner !== undefined && tx.recipient === owner
    const counterparty = incoming ? tx.sender : tx.recipient
    const direction = incoming ? '↙ Входящий' : '↗ Исходящий'
    const participants = owner
      ? `<span class="direction ${incoming ? 'incoming' : ''}">${direction}</span>${addressLink(counterparty)}`
      : `${addressLink(tx.sender)}<span class="subtle"> → </span>${addressLink(tx.recipient)}`
    const sign = owner ? (incoming ? '+' : '−') : ''
    const value = tx.amount === undefined ? '—' : sign + amount(tx.amount)
    const status = tx.code === 0 ? 'Подтверждено' : `Ошибка ${tx.code}`
    return `<tr>
      <td>${link(`tx/${tx.hash}`, short(tx.hash), 'mono')}<small>${status}</small></td>
      <td>${participants}</td>
      <td class="number ${incoming ? 'positive' : ''}">${value}<small>единиц</small></td>
      <td>${link(`blocks/${tx.height}`, `#${tx.height}`)}</td>
    </tr>`
  })
  return `<div class="table-scroll">
    <table>
      <thead><tr>
        <th>Транзакция</th><th>${owner ? 'Направление / адрес' : 'Отправитель → получатель'}</th>
        <th>Сумма</th><th>Блок</th>
      </tr></thead>
      <tbody>${rows.join('')}</tbody>
    </table>
  </div>`
}

export function historySection(): string {
  return `<section class="card history"><div class="section-heading"><div><p class="eyebrow">АКТИВНОСТЬ</p><h2>История переводов</h2></div>${button('Обновить', 'refresh-history', 'text-button')}</div><div id="history-list"><p class="loading">Загружаем историю…</p></div><div class="pagination"><span class="subtle small" id="snapshot"></span>${button('Показать ещё', 'more-history')}</div></section>`
}

export async function history(
  owner: string,
  api: Api,
  signal: AbortSignal,
): Promise<void> {
  let items: Transaction[] = []
  let cursor = ''
  let request = 0
  const more = document.querySelector<HTMLButtonElement>('#more-history')!
  more.hidden = true
  const load = async (reset = false) => {
    const id = ++request
    more.hidden = true
    let result: Page<Transaction>
    try {
      result = await api.history(owner, reset ? '' : cursor, signal)
    } catch (error) {
      if (!signal.aborted && id === request) {
        more.hidden = !cursor
        throw error
      }
      return
    }
    if (signal.aborted || id !== request) return
    items = reset ? result.items : [...items, ...result.items]
    cursor = result.next_cursor
    document.querySelector('#history-list')!.innerHTML = txTable(items, owner)
    document.querySelector('#snapshot')!.textContent =
      `История до блока ${amount(result.snapshot_height)}`
    more.hidden = !cursor
  }
  action('refresh-history', () => load(true))
  action('more-history', () => load())
  try {
    await load()
  } catch (error) {
    if (!signal.aborted) {
      document.querySelector('#history-list')!.innerHTML =
        `<div class="empty"><p>${h(message(error))}</p></div>`
      more.hidden = true
    }
  }
}
