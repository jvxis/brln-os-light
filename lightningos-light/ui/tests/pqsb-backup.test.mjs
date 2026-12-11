import assert from 'node:assert/strict'
import test from 'node:test'
import { Encrypter } from 'age-encryption'
import { recoverySetup, openRecovery } from '../src/utils/pqsbBackup.ts'

test('password backup unlocks only its authenticated archive', async () => {
  const password = 'local recovery fixture password'
  const setup = await recoverySetup(password)
  assert.match(setup.recipient, /^age1pq1/)
  const record = { version:1, source:'input', funding_txid:'funding', return_address:'wallet', proof:'ab'.repeat(24), return_hex:'abcd' }
  const encryption = new Encrypter()
  encryption.addRecipient(setup.recipient)
  const archive = Buffer.from(await encryption.encrypt(JSON.stringify(record)))
  const file = () => new File([JSON.stringify({ format:'los-pqsb-1', identity:setup.identity, archive:archive.toString('base64') })], 'vault.json')
  assert.deepEqual(await openRecovery(file(),password),record)
  await assert.rejects(openRecovery(file(),'wrong password'))
  archive[archive.length - 1] ^= 1
  await assert.rejects(openRecovery(file(),password))
})
