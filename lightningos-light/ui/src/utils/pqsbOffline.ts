import { openRecovery } from './pqsbBackup'

const pt = navigator.language.startsWith('pt')
document.documentElement.lang = pt ? 'pt-BR' : 'en'
const title = pt ? 'Recuperar cofre PQSB' : 'Recover PQSB vault'
document.title = title
document.querySelector('h1')!.textContent = title
const form = document.querySelector('form')!
const file = form.querySelector('input[type=file]') as HTMLInputElement
const password = form.querySelector('input[type=password]') as HTMLInputElement
const button = form.querySelector('button')!
form.querySelector('label[for=file]')!.textContent = pt ? 'Arquivo do cofre' : 'Vault file'
form.querySelector('label[for=password]')!.textContent = pt ? 'Senha de recuperação' : 'Recovery password'
button.textContent = pt ? 'Extrair devolução assinada' : 'Extract signed return'
const output = document.querySelector('output')!
form.onsubmit = async event => {
  event.preventDefault()
  if (!file.files?.[0]) return
  button.disabled = true
  output.textContent = ''
  try {
    const receipt = await openRecovery(file.files[0], password.value)
    const blob = new Blob([receipt.return_hex + '\n'], {type:'text/plain'})
    const url = URL.createObjectURL(blob)
    const link = document.createElement('a')
    link.download = 'pqsb-return.hex'
    link.href = url
    link.click()
    window.setTimeout(()=>URL.revokeObjectURL(url),3000)
    const sats = (receipt.amount_sat - receipt.return_fee_sat).toLocaleString()
    output.textContent = (pt ? 'Devolução assinada' : 'Signed return') +
      ' · ' + receipt.network + ' · ' + sats + ' sats · ' + receipt.return_address +
      ' · TXID ' + receipt.recovery_txid
  } catch {output.textContent = pt ? 'Confira o arquivo e a senha.' : 'Check the file and password.'}
  finally {password.value='';button.disabled=false}
}
