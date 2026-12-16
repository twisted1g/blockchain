import { ApiError } from './api.ts'

export const coin = '<span class="coin" title="MonkeyMoney"><img src="/banana-coin.svg" alt="" width="24" height="24"><span class="sr-only">MonkeyMoney</span></span>'

const numberFormat = new Intl.NumberFormat('ru-RU')
const dateFormat = new Intl.DateTimeFormat('ru-RU', {
  day: 'numeric',
  month: 'short',
  hour: '2-digit',
  minute: '2-digit',
})

export function h(value: unknown): string {
  return String(value ?? '').replace(
    /[&<>"']/g,
    (c) =>
      ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' })[
        c
      ]!,
  )
}

export function short(value: string): string {
  return value.length > 22 ? `${value.slice(0, 10)}…${value.slice(-8)}` : value
}
export function amount(value: bigint): string {
  return numberFormat.format(value)
}
export function time(value: string): string {
  return dateFormat.format(new Date(value))
}
export function link(path: string, label: unknown, className = ''): string {
  return `<a class="${className}" href="#/${h(path)}">${h(label)}</a>`
}
export function button(
  label: string,
  id: string,
  className = 'button secondary',
): string {
  return `<button type="button" class="${className}" id="${id}">${label}</button>`
}
export function page(): HTMLElement {
  return document.querySelector('#page')!
}
export function message(error: unknown): string {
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

export function notice(value: string, kind = 'error'): void {
  const target = document.querySelector('#notice')!
  target.innerHTML = `<div class="notice ${kind}" role="${kind === 'error' ? 'alert' : 'status'}">${h(value)}</div>`
}

export function action(id: string, run: () => Promise<void>): void {
  const target = document.getElementById(id) as HTMLButtonElement | null
  if (!target) return
  target.onclick = async () => {
    target.disabled = true
    document.querySelector('#notice')!.innerHTML = ''
    try {
      await run()
    } catch (error) {
      if (target.isConnected) notice(message(error))
    } finally {
      if (target.isConnected) target.disabled = false
    }
  }
}


export function heading(
  kicker: string,
  title: string,
  description: string,
  extra = '',
): string {
  return `<div class="page-heading"><div><p class="eyebrow">${h(kicker)}</p><h1>${h(title)}</h1><p class="subtle">${h(description)}</p></div>${extra}</div>`
}
