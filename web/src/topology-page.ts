import { ApiError, type Api, type Topology, type TopologyNodeState } from './api.ts'
import { amount, h, link, message, page, short } from './view.ts'

const steps = [
  { name: 'Предложение', detail: 'Выбранный валидатор предлагает блок, остальные узлы проверяют его.' },
  { name: 'Prevote', detail: 'Валидаторы предварительно голосуют за блок или за отсутствие подходящего блока.' },
  { name: 'Precommit', detail: 'После кворума prevote валидаторы подтверждают свой выбор. Для финализации нужен кворум precommit за один блок.' },
  { name: 'Запись блока', detail: 'Узел записывает подтверждённый блок и состояние, затем переходит к следующей высоте.' },
]
const clock = new Intl.DateTimeFormat('ru-RU', { hour: '2-digit', minute: '2-digit', second: '2-digit' })

function code(value: string): string {
  return `<code title="${h(value)}">${h(short(value))}</code>`
}

function voteRow(label: string, power: bigint, quorum: bigint): string {
  const percent = power >= quorum ? 100 : Number((power * 1000n) / quorum) / 10
  return `<div class="vote-meter">
    <label><span>${label}</span><strong>${amount(power)} / ${amount(quorum)}</strong>
      <progress value="${percent}" max="100" aria-label="${label}: ${amount(power)} из ${amount(quorum)}"></progress>
    </label>
  </div>`
}

function nodeDetails(name: string, state: TopologyNodeState | null, snapshot: Topology): string {
  if (!state) return `<h2>${h(name)}</h2><p class="subtle">RPC узла недоступен. Данные появятся после восстановления связи.</p>`
  const peers = snapshot.links.flatMap(({ from, to }) => from === name ? [to] : to === name ? [from] : [])
  let tip = state.height
  for (const node of snapshot.nodes) {
    if (node.state?.network_id === state.network_id && node.state.height > tip) tip = node.state.height
  }
  const proposer = snapshot.nodes.find((node) =>
    node.state?.network_id === state.network_id && node.state.validator_id === state.proposer,
  )
  const status = state.catching_up ? 'Догоняет сеть' : state.height < tip ? 'Отстаёт по высоте' : 'RPC доступен'
  const phase = steps[state.step - 1]
  return `<header class="engine-heading"><div><h2>${h(name)}</h2><p class="subtle">${status}</p></div>
    <span class="chip">${state.voting_power > 0n ? 'Валидатор' : 'Наблюдатель'}</span></header>
    <dl class="engine-values">
      <div><dt>Подтверждённый блок</dt><dd>${state.height > 0n ? link(`blocks/${state.height}`, `#${amount(state.height)}`, 'engine-block') : 'Genesis'}</dd></div>
      <div><dt>Отставание от наблюдаемой вершины</dt><dd>${amount(tip - state.height)} бл.</dd></div>
      <div><dt>Высота голосования</dt><dd>#${amount(state.consensus_height)}</dd></div>
      <div><dt>Раунд</dt><dd>${amount(BigInt(state.round))}</dd></div>
      <div><dt>Предлагающий валидатор</dt><dd>${proposer ? h(proposer.name) : code(state.proposer)}</dd></div>
      <div><dt>Вес голоса узла</dt><dd>${amount(state.voting_power)}</dd></div>
    </dl>
    <ol class="engine-steps" aria-label="Шаги консенсуса">${steps.map(({ name: step }, i) =>
      `<li${i + 1 === state.step ? ' aria-current="step"' : ''}>${step}</li>`,
    ).join('')}</ol>
    <p class="subtle">${phase?.detail ?? 'Узел сообщил неизвестный шаг консенсуса.'}</p>
    <section class="engine-votes">
      <h3>Голоса за предложение</h3>
      <p class="subtle">Кворум ${amount(state.quorum)} из ${amount(state.total_power)} единиц веса.</p>
      ${state.proposal ? `<p class="subtle engine-proposal">Блок ${code(state.proposal)}</p>
        ${voteRow('Prevote', state.prevote_power, state.quorum)}
        ${voteRow('Precommit', state.precommit_power, state.quorum)}`
      : '<p class="subtle engine-proposal">Узел пока не видит предложения для этого раунда.</p>'}
    </section>
    <dl class="engine-values engine-identity">
      <div><dt>Связи на карте</dt><dd>${peers.length ? h(peers.join(', ')) : 'Нет'} · всего пиров ${state.active_peers.length}</dd></div>
      <div><dt>Peer ID</dt><dd>${code(state.peer_id)}</dd></div>
      <div><dt>ID вершины</dt><dd>${code(state.tip_id)}</dd></div>
      <div><dt>Хеш состояния (AppHash)</dt><dd>${code(state.app_hash)}</dd></div>
    </dl>`
}

export function topologyPage(api: Api, signal: AbortSignal): void {
  const container = page()
  container.innerHTML = `<div class="page-heading">
    <div><h1>Сеть</h1><p class="subtle">Состояние узлов и ход консенсуса PoS.</p></div>
  </div>
  <div class="topology-layout">
    <section class="card topology-map">
      <header class="engine-heading"><div><h2>Карта узлов</h2><p id="topology-summary" class="subtle">Загружаем снимок…</p></div></header>
      <div class="topology-plot">
        <canvas id="topology-links" aria-hidden="true"></canvas>
        <div id="topology-nodes" class="topology-nodes" role="group" aria-label="Узлы сети"></div>
      </div>
      <p class="subtle">Линия появляется, когда обе стороны видят соединение. Выберите узел, чтобы посмотреть его состояние.</p>
      <p id="topology-time" class="subtle topology-time"></p>
      <p id="topology-error" class="topology-error" role="status" hidden></p>
    </section>
    <section id="topology-details" class="card topology-engine" aria-label="Консенсус выбранного узла">
      <p class="subtle">Ожидаем данные от узлов.</p>
    </section>
  </div>`
  const canvas = container.querySelector<HTMLCanvasElement>('#topology-links')!
  const nodes = container.querySelector<HTMLDivElement>('#topology-nodes')!
  const detail = container.querySelector<HTMLElement>('#topology-details')!
  const summary = container.querySelector<HTMLElement>('#topology-summary')!
  const observed = container.querySelector<HTMLElement>('#topology-time')!
  const feedback = container.querySelector<HTMLElement>('#topology-error')!
  const buttons = new Map<string, HTMLButtonElement>()
  let snapshot: Topology | undefined
  let selected = ''
  let timer = 0
  let lastDetail = ''

  function drawLinks(): void {
    const context = canvas.getContext('2d')
    if (!context || !snapshot || signal.aborted) return
    const bounds = canvas.getBoundingClientRect()
    const scale = window.devicePixelRatio || 1
    canvas.width = Math.round(bounds.width * scale)
    canvas.height = Math.round(bounds.height * scale)
    context.scale(scale, scale)
    const centers = new Map([...buttons].map(([name, button]) => {
      const rect = button.getBoundingClientRect()
      return [name, { x: rect.left - bounds.left + rect.width / 2, y: rect.top - bounds.top + rect.height / 2 }]
    }))
    for (const { from, to } of snapshot.links) {
      const a = centers.get(from)
      const b = centers.get(to)
      if (!a || !b) continue
      const highlight = selected === from || selected === to
      context.strokeStyle = highlight ? '#9c7613' : '#b9ae91'
      context.lineWidth = highlight ? 2.5 : 1.5
      context.beginPath()
      context.moveTo(a.x, a.y)
      context.lineTo(b.x, b.y)
      context.stroke()
    }
  }

  function showSelection(): void {
    const node = snapshot?.nodes.find(({ name }) => name === selected)
    if (!snapshot || !node) return
    for (const [name, button] of buttons) button.setAttribute('aria-pressed', String(name === selected))
    const markup = nodeDetails(node.name, node.state, snapshot)
    if (lastDetail !== markup) {
      const blockFocused = document.activeElement === detail.querySelector('.engine-block')
      detail.innerHTML = markup
      if (blockFocused) (detail.querySelector('.engine-block') as HTMLElement | null)?.focus({ preventScroll: true })
      lastDetail = markup
    }
    drawLinks()
  }

  function render(next: Topology): void {
    snapshot = next
    if (!next.nodes.some(({ name }) => name === selected)) selected = next.nodes[0]?.name ?? ''
    const names = next.nodes.map(({ name }) => name)
    if (JSON.stringify(names) !== JSON.stringify([...buttons.keys()])) {
      buttons.clear()
      nodes.replaceChildren()
      for (const name of names) {
        const button = document.createElement('button')
        button.type = 'button'
        button.className = 'topology-node'
        button.innerHTML = `<strong>${h(name)}</strong><span></span>`
        button.onclick = () => { selected = name; showSelection() }
        buttons.set(name, button)
        nodes.append(button)
      }
      nodes.classList.toggle('many-nodes', names.length > 4)
    }
    for (const { name, state } of next.nodes) {
      const button = buttons.get(name)!
      button.dataset.state = state ? state.catching_up ? 'sync' : 'up' : 'down'
      const label = button.querySelector('span')!
      const text = state ? `${state.catching_up ? 'Синхронизация' : 'Блок'} #${amount(state.height)}` : 'RPC недоступен'
      if (label.textContent !== text) label.textContent = text
    }
    summary.textContent = `Доступно узлов ${next.nodes.filter(({ state }) => state).length} из ${next.nodes.length} · Связей ${next.links.length}`
    observed.textContent = `Последний снимок в ${clock.format(new Date())}`
    showSelection()
  }

  async function refresh(): Promise<void> {
    let poll = true
    try {
      const next = await api.topology(signal)
      if (signal.aborted) return
      render(next)
      feedback.hidden = true
    } catch (error) {
      if (signal.aborted) return
      poll = !(error instanceof ApiError && error.code === 'topology_unavailable')
      feedback.textContent = poll
        ? (snapshot ? 'Не удалось обновить карту. Показан последний снимок.' : message(error))
        : 'Карта сети доступна для тестнета PoS.'
      feedback.hidden = false
      if (!snapshot) summary.textContent = 'Снимок недоступен'
    }
    if (poll && !signal.aborted) timer = window.setTimeout(() => { void refresh() }, 1000)
  }

  const resize = new ResizeObserver(drawLinks)
  resize.observe(nodes)
  signal.addEventListener('abort', () => { window.clearTimeout(timer); resize.disconnect() }, { once: true })
  void refresh()
}
