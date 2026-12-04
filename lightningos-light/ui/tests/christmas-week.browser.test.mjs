import assert from 'node:assert/strict'
import { pathToFileURL } from 'node:url'

const { chromium } = await import(
  process.env.PLAYWRIGHT_MODULE ? pathToFileURL(process.env.PLAYWRIGHT_MODULE).href : 'playwright'
)
const browser = await chromium.launch({ channel: process.env.LOS_BROWSER_CHANNEL || 'msedge' })
const baseURL = process.env.LOS_UI_TEST_URL || 'http://127.0.0.1:5178'
const pageErrors = []

async function openApp({ theme, palette, mode, date, width, language = 'en' }) {
  const context = await browser.newContext({
    viewport: { width, height: 900 },
    timezoneId: 'America/Sao_Paulo'
  })
  const page = await context.newPage()
  page.on('pageerror', error => pageErrors.push(error.message))
  await page.clock.install({ time: new Date(date) })
  await page.addInitScript(({ theme, palette, mode, language }) => {
    localStorage.setItem('los-lang', language)
    if (!localStorage.getItem('los-visual-theme')) {
      localStorage.setItem('los-visual-theme', theme)
      localStorage.setItem('los-palette', palette)
      localStorage.setItem('los-theme', mode)
    }
  }, { theme, palette, mode, language })
  await page.route('**/api/**', async route => {
    const path = new URL(route.request().url()).pathname
    const fixtures = {
      '/api/auth/state': { enabled: false },
      '/api/health': { status: 'OK', issues: [] },
      '/api/wizard/status': { wallet_exists: true },
      '/api/lnd/status': { wallet_state: 'unlocked' },
      '/api/lnd/config': { current: { alias: 'Christmas fixture' } },
      '/api/ui/preferences/menu': { exists: true, favorites: [], hidden: [] },
      '/api/apps': [],
      '/api/reports/reconciliation': { running: false, missing_count: 0, missing_dates: [] },
      '/api/notifications': { items: [], has_more: false }
    }
    if (path === '/api/notifications/stream') {
      return route.fulfill({ contentType: 'text/event-stream', body: ': fixture\n\n' })
    }
    await route.fulfill({ json: fixtures[path] ?? {} })
  })
  await page.goto(baseURL + '/#notifications')
  await page.locator('h1 .bitcoin-date-badge').waitFor()
  return { context, page }
}

async function assertAppearance(page, theme, palette, mode) {
  assert.deepEqual(await page.evaluate(() => {
    const root = document.documentElement
    return [
      root.dataset.visualTheme, root.dataset.palette, root.dataset.theme,
      localStorage.getItem('los-visual-theme'),
      localStorage.getItem('los-palette'),
      localStorage.getItem('los-theme')
    ]
  }), [theme, palette, mode, theme, palette, mode])
}

async function assertDecorations(page, active) {
  const tree = page.locator('#app-sidebar .christmas-tree')
  const ornaments = page.locator('.app-topbar .christmas-ornaments')
  for (const decoration of [tree, ornaments]) {
    await decoration.waitFor({ state: active ? 'visible' : 'detached' })
    if (active) {
      assert.equal(await decoration.getAttribute('aria-hidden'), 'true')
      const bounds = await decoration.boundingBox()
      assert(bounds.x >= 0 && bounds.x + bounds.width <= page.viewportSize().width)
    }
  }
  assert.equal(await page.locator('h1 .bitcoin-date-badge').count(), 1)
}

try {
  const { context, page } = await openApp({
    theme: 'signal-deck', palette: 'ocean', mode: 'light', width: 1440,
    date: '2026-12-20T23:59:00-03:00'
  })
  await assertDecorations(page, false)
  await assertAppearance(page, 'signal-deck', 'ocean', 'light')
  const titleHeight = (await page.locator('h1').boundingBox()).height
  await page.clock.fastForward(60_000)
  await assertDecorations(page, true)
  assert.equal((await page.locator('h1').boundingBox()).height, titleHeight)
  await assertAppearance(page, 'signal-deck', 'ocean', 'light')

  await page.locator('.appearance-trigger').click()
  await page.locator('.appearance-theme-card--kernel').click()
  await page.locator('.appearance-palette[data-palette="forest"]').click()
  await page.locator('html[data-visual-theme="kernel"][data-palette="forest"][data-theme="dark"]').waitFor()
  await page.keyboard.press('Escape')
  await assertAppearance(page, 'signal-deck', 'ocean', 'light')
  await page.locator('.appearance-trigger').click()
  await page.locator('.appearance-theme-card--kernel').click()
  await page.locator('.appearance-palette[data-palette="forest"]').click()
  await page.locator('.appearance-dialog__footer .btn-primary').click()
  await assertAppearance(page, 'kernel', 'forest', 'dark')
  await assertDecorations(page, true)

  const finalSunday = new Date('2026-12-27T23:59:30-03:00').getTime()
  await page.clock.fastForward(finalSunday - await page.evaluate(() => Date.now()))
  await assertDecorations(page, true)
  await page.clock.fastForward(30_000)
  await assertDecorations(page, false)
  await assertAppearance(page, 'kernel', 'forest', 'dark')
  await page.reload()
  await page.locator('h1 .bitcoin-date-badge').waitFor()
  await assertDecorations(page, false)
  await assertAppearance(page, 'kernel', 'forest', 'dark')
  await context.close()

  const mobile = await openApp({
    theme: 'sovereign-grid', palette: 'bitcoin', mode: 'dark', width: 390, language: 'pt-BR',
    date: '2027-12-25T12:00:00-03:00'
  })
  await mobile.page.locator('button[aria-controls="app-sidebar"]').click()
  await mobile.page.waitForFunction(() => document.querySelector('#app-sidebar').getBoundingClientRect().left === 0)
  await assertDecorations(mobile.page, true)
  await assertAppearance(mobile.page, 'sovereign-grid', 'bitcoin', 'dark')
  await mobile.page.locator('#app-sidebar > div:first-child > button').click()
  assert.equal(await mobile.page.locator('button[aria-controls="app-sidebar"]').getAttribute('aria-expanded'), 'false')
  await mobile.context.close()
  assert.deepEqual(pageErrors, [])
  console.log('PASS: Christmas-week boundaries, annual recurrence, Bitcoin badge, mobile menu and appearance preview/cancel/apply/reload')
} finally {
  await browser.close()
}
