import { expect, test } from '@playwright/test'

test('network map follows node availability and shows the selected round and quorum', async ({ page }) => {
  const hash = 'ab'.repeat(32)
  const names = ['node0', 'node1', 'node2', 'node3']
  let stopped = false
  let catchingUp = false
  let unavailable = false
  await page.route('**/api/v1/status', (route) => route.fulfill({
    json: { chain_id: 'testnet', height: '12', earliest_height: '1', catching_up: false },
  }))
  await page.route('**/api/v1/topology', (route) => {
    if (unavailable) return route.fulfill({ status: 503, json: { error: { code: 'upstream_unavailable', message: 'offline' } } })
    const active = names.filter((name) => !stopped || name !== 'node0')
    return route.fulfill({ json: {
      nodes: names.map((name) => ({
        name,
        state: active.includes(name) ? {
          network_id: hash, peer_id: `peer-${name}`, active_peers: active.filter((other) => other !== name).map((other) => `peer-${other}`),
          height: name === 'node0' && catchingUp ? '10' : '12', tip_id: hash, app_hash: hash,
          catching_up: name === 'node0' && catchingUp, consensus_height: name === 'node0' && catchingUp ? '11' : '13',
          round: 3, step: 3, validator_id: name.at(-1)!.repeat(40), voting_power: '1000',
          total_power: '4000', quorum: '2667', proposer: '1'.repeat(40),
          proposal: hash, prevote_power: '3000', precommit_power: '2000',
        } : null,
      })),
      links: active.flatMap((from, i) => active.slice(i + 1).map((to) => ({ from, to }))),
    } })
  })
  await page.goto('/#/network')
  await expect(page.getByRole('heading', { name: 'Карта узлов' })).toBeVisible()
  await expect(page.getByText('Доступно узлов 4 из 4 · Связей 6')).toBeVisible()
  const detail = page.getByRole('region', { name: 'Консенсус выбранного узла' })
  await page.getByRole('button', { name: /node0/ }).click()
  await expect(detail.getByRole('heading', { name: 'node0' })).toBeVisible()
  await expect(detail.locator('[aria-current="step"]')).toHaveText('Precommit')
  await expect(detail.getByText(/Кворум 2\s667 из 4\s000/)).toBeVisible()
  await expect(detail.getByRole('progressbar', { name: /^Precommit/ })).toBeVisible()

  unavailable = true
  await expect(page.getByText('Не удалось обновить карту. Показан последний снимок.')).toBeVisible()
  await expect(page.getByText('Доступно узлов 4 из 4 · Связей 6')).toBeVisible()
  unavailable = false
  stopped = true
  await expect(page.getByText('Доступно узлов 3 из 4 · Связей 3')).toBeVisible()
  await expect(detail.getByText(/RPC узла недоступен/)).toBeVisible()
  catchingUp = true
  stopped = false
  await expect(page.getByText('Доступно узлов 4 из 4 · Связей 6')).toBeVisible()
  await expect(detail.getByText('Догоняет сеть')).toBeVisible()
  await expect(detail.getByText('2 бл.')).toBeVisible()
})
