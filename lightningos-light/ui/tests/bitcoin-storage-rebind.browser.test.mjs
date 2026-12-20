// App Store rendered in a browser with a local API fixture; no node access.
import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { mkdtemp, readFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { createServer } from 'vite'
import react from '@vitejs/plugin-react'

const fixture = `<!doctype html><div id="root"></div><script type="module">
import React from 'react';
import {createRoot} from 'react-dom/client';
import i18n from '/src/i18n';
import AppStore from '/src/pages/AppStore';
window.i18n = i18n;
window.installs = [];
window.fetch = async (input, options = {}) => {
  const path = String(input).split('?')[0];
  let data = {}, status = 200;
  if (path === '/api/apps') data = [{id:'bitcoincore', name:'Bitcoin Core', installed:false, status:'not_installed'}];
  if (path === '/api/bitcoin/source') data = {source:'remote'};
  if (path === '/api/bitcoin-local/status') data = {source:'none'};
  if (path === '/api/apps/storage-targets') data = {targets:[
    {mount:'/mnt/ssd', suggested_path:'/mnt/ssd/lightningos/bitcoin', eligible:true, fs_type:'ext4', available_kib:100000000},
  ]};
  if (path === '/api/apps/bitcoincore/install' && options.method === 'POST') {
    const payload = JSON.parse(options.body);
    window.installs.push(payload);
    if (!payload.confirm_storage_rebind && !window.acceptSameDisk) {
      status = 409;
      data = {code:'bitcoin_storage_target_mismatch', error:'different disk'};
    } else data = {ok:true};
  }
  return new Response(JSON.stringify(data), {status, headers:{'Content-Type':'application/json'}});
};
createRoot(document.getElementById('root')).render(React.createElement(AppStore));
</script>`

const server = await createServer({
  root: process.env.LOS_TEST_UI_ROOT || process.cwd(),
  configFile: false,
  plugins: [{ name: 'storage-fixture', configureServer(s) {
    s.middlewares.use(async (req, res, next) => {
      if (req.url !== '/fixture') return next()
      res.setHeader('Content-Type', 'text/html')
      res.end(await s.transformIndexHtml('/fixture', fixture))
    })
  } }, react()],
  server: { host: '127.0.0.1', port: 0 },
  logLevel: 'error',
})
const profile = await mkdtemp(join(tmpdir(), 'los-bitcoin-storage-test-'))
const pause = (ms) => new Promise((resolve) => setTimeout(resolve, ms))
let browser, ws
try {
  await server.listen()
  browser = spawn(process.env.LOS_EDGE_PATH || 'C:/Program Files (x86)/Microsoft/Edge/Application/msedge.exe',
    ['--headless=new','--disable-gpu','--no-first-run','--remote-debugging-port=0','--user-data-dir='+profile],
    {stdio:'ignore', windowsHide:true})
  let port
  for (let i = 0; i < 100; i++) {
    try { port = (await readFile(join(profile, 'DevToolsActivePort'), 'utf8')).trim().split('\n')[0]; break }
    catch { await pause(100) }
  }
  assert(port, 'browser did not start')
  const target = await (await fetch('http://127.0.0.1:'+port+'/json/new?about:blank', {method:'PUT'})).json()
  ws = new WebSocket(target.webSocketDebuggerUrl)
  await new Promise((resolve, reject) => {
    ws.addEventListener('open', resolve, {once:true})
    ws.addEventListener('error', reject, {once:true})
  })
  let id = 0
  const pending = new Map()
  ws.addEventListener('message', ({data}) => {
    const result = JSON.parse(data)
    const request = pending.get(result.id)
    if (request) {
      pending.delete(result.id)
      result.error ? request.reject(Error(result.error.message)) : request.resolve(result.result)
    }
  })
  const call = (method, params) => new Promise((resolve, reject) => {
    pending.set(++id, {resolve, reject})
    ws.send(JSON.stringify({id, method, params}))
  })
  const evaluate = async (expression) => {
    const reply = await call('Runtime.evaluate', {expression, awaitPromise:true, returnByValue:true})
    if (reply.exceptionDetails) throw Error(reply.exceptionDetails.exception?.description || reply.exceptionDetails.text)
    return reply.result.value
  }
  const wait = async (condition) => {
    for (let i = 0; i < 100; i++) {
      if (await evaluate(condition)) return
      await pause(100)
    }
    throw Error('Timed out: '+condition)
  }
  const click = (key) => evaluate(`[...document.querySelectorAll('button')].filter(b=>b.textContent.trim()===i18n.t('${key}')).at(-1).click()`)
  for (const language of ['en', 'pt-BR']) {
    await call('Page.navigate', {url:'http://127.0.0.1:'+server.httpServer.address().port+'/fixture'})
    await wait("!!window.i18n && !!document.querySelector('h3')")
    await evaluate(`i18n.changeLanguage('${language}')`)
    await click('appStore.install')
    await wait("document.body.textContent.includes(i18n.t('appStore.bitcoinCoreInstallTitle'))")
    await evaluate("[...document.querySelectorAll('input[type=checkbox]')].find(i=>i.closest('label').textContent.includes(i18n.t('appStore.bitcoinCoreUseStorageMount'))).click()")
    await wait("document.querySelector('#bitcoin-core-storage-mount')?.value === '/mnt/ssd'")
    await click('appStore.install')
    await wait("!!document.querySelector('#bitcoin-storage-rebind')")
    assert(await evaluate("document.querySelector('[role=dialog]').textContent.includes('/mnt/ssd/lightningos/bitcoin')"))
    assert(await evaluate("document.querySelector('[role=dialog]').textContent.includes(i18n.t('appStore.bitcoinStorageRebindWarning'))"))
    await click('common.cancel')
    await wait("!document.querySelector('#bitcoin-storage-rebind')")
    assert.deepEqual(await evaluate('window.installs'), [{storage_mount:'/mnt/ssd'}])
    await click('appStore.install')
    await wait("!!document.querySelector('#bitcoin-storage-rebind')")
    await click('appStore.bitcoinStorageRebindConfirm')
    await wait('window.installs.length === 3')
    assert.deepEqual((await evaluate('window.installs')).at(-1), {storage_mount:'/mnt/ssd', confirm_storage_rebind:true})
    await wait("!!document.querySelector('h3')")
    await evaluate('window.acceptSameDisk = true')
    await click('appStore.install')
    await wait("document.body.textContent.includes(i18n.t('appStore.bitcoinCoreInstallTitle'))")
    await click('appStore.install')
    await wait('window.installs.length === 4')
    assert.deepEqual((await evaluate('window.installs')).at(-1), {data_dir:'/data/bitcoin'})
    assert.equal(await evaluate("!!document.querySelector('#bitcoin-storage-rebind')"), false)
  }
  console.log('PASS: Bitcoin disk change preview, cancellation, explicit confirmation, and normal install (EN/PT-BR)')
} finally {
  ws?.close()
  browser?.kill()
  await server.close()
}
