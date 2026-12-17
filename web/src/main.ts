import './style.css'
import { Api } from './api.ts'
import { addressPage, blockPage, blocksPage, transactionPage } from './explorer.ts'
import { action, amount, button, heading, link, message, notice, page } from './view.ts'
import { walletPage } from './wallet-page.ts'
import { stakingPage } from './staking-page.ts'
import { topologyPage } from './topology-page.ts'

const api = new Api()
const root = document.querySelector<HTMLDivElement>('#app')!
let controller = new AbortController()

root.innerHTML = `<aside class="sidebar">
  <a class="brand" href="#/wallet" aria-label="BananaChain — кошелёк"><img class="brand-mark" src="/monkey.svg" alt="" width="44" height="44"><span>Banana<span class="brand-chain">Chain</span></span></a>
  <p class="sidebar-label">ВАША СЕТЬ</p>
  <nav aria-label="Главная навигация"><a href="#/wallet" data-nav="wallet"><span>▣</span> Кошелёк</a><a href="#/staking" data-nav="staking"><span>◈</span> Стейкинг</a><a href="#/blocks" data-nav="blocks"><span>▦</span> Обозреватель</a><a href="#/network" data-nav="network"><span>⋈</span> Сеть</a></nav>
  <div class="sidebar-bottom"><span class="network-dot"></span><span id="network-label">Подключение к сети</span><small id="network-height">BananaChain</small></div>
</aside>
<div class="workspace"><header class="topbar"><span class="eyebrow">BANANACHAIN <span class="topbar-divider">/</span> ВАШ КОШЕЛЁК В СЕТИ</span><span class="network-badge">MonkeyMoney</span></header><main><div id="notice" aria-live="polite"></div><div id="page"></div></main><footer>BananaChain<span>MonkeyMoney · переводы без комиссии</span></footer></div>`

let updatingNetwork = false

async function network(): Promise<void> {
  if (updatingNetwork) return
  updatingNetwork = true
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
  } finally {
    updatingNetwork = false
  }
}

async function route(failure?: unknown): Promise<void> {
  controller.abort()
  controller = new AbortController()
  const signal = controller.signal
  document.querySelector('#notice')!.innerHTML = ''
  if (failure) notice(message(failure))
  const [kind, value, extra] = location.hash.replace(/^#\/?/, '').split('/')
  const isWallet = kind === '' || kind === 'wallet'
  const activeNav = isWallet ? 'wallet' : kind === 'staking' || kind === 'network' ? kind : 'blocks'
  document
    .querySelectorAll<HTMLAnchorElement>('[data-nav]')
    .forEach((item) =>
      item.classList.toggle(
        'active',
        item.dataset.nav === activeNav,
      ),
    )
  page().innerHTML = '<div class="card loading">Загружаем данные…</div>'
  void network()
  try {
    if (extra !== undefined) throw new Error('Страница не найдена.')
    if (isWallet && !value) await walletPage(api, signal, route)
    else if (kind === 'staking' && !value) await stakingPage(api, signal, route)
    else if (kind === 'network' && !value) topologyPage(api, signal)
    else if (kind === 'blocks' && !value) await blocksPage(api, signal, route)
    else if (kind === 'blocks' && value) await blockPage(value, api, signal)
    else if (kind === 'tx' && value) await transactionPage(value, api, signal, route)
    else if (kind === 'address' && value) await addressPage(value, api, signal, route)
    else throw new Error('Страница не найдена.')
  } catch (error) {
    if (signal.aborted) return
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
