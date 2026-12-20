import assert from 'node:assert/strict'
import { after, test } from 'node:test'
import { createElement } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { createServer } from 'vite'

const server = await createServer({
  optimizeDeps: { noDiscovery: true },
  server: { middlewareMode: true, hmr: false },
})
after(() => server.close())
const { default: Grid } = await server.ssrLoadModule('/src/components/dashboard/CoreHealthGrid.tsx')
const { default: i18n } = await server.ssrLoadModule('/src/i18n/index.ts')

const pub = { active: true, capacity_sat: 1000000, local_balance_sat: 600000, remote_balance_sat: 390000 }
const priv = { private: true, active: false, capacity_sat: 250000, local_balance_sat: 80000, remote_balance_sat: 160000 }

function render(channels) {
  return renderToStaticMarkup(createElement(Grid, {
    lnd: { wallet_state: 'unlocked' }, lndPeers: [], lndChannels: channels,
    bitcoin: null, system: null, postgres: null, disks: [],
  })).replace(/<[^>]+>/g, ' ').replace(/\s+/g, ' ')
}

test('no capacity rows without private channels', () => {
  for (const channels of [[], [pub], [{ ...pub, private: false }]]) {
    assert.doesNotMatch(render(channels), /Public capacity|Private capacity/)
  }
})

test('splits open capacity including inactive channels and keeps total liquidity', () => {
  const text = render([pub, priv])
  assert.ok(text.includes('Public capacity 1,000,000 sats'))
  assert.ok(text.includes('Private capacity (1 channel) 250,000 sats'))
  assert.ok(text.includes('680,000 sats outbound / 550,000 sats inbound'))
})

test('private-only node shows zero public capacity and localized plural', async t => {
  t.after(() => i18n.changeLanguage('en'))
  await i18n.changeLanguage('pt-BR')
  const text = render([priv, { ...priv, active: true }])
  assert.ok(text.includes('Capacidade pública 0 sats'))
  assert.ok(text.includes('Capacidade privada (2 canais) 500.000 sats'))
})
