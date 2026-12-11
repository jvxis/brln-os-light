import { Decrypter, Encrypter, generateHybridIdentity, identityToRecipient } from 'age-encryption'

const encode = (value: Uint8Array) => btoa(Array.from(value, byte => String.fromCharCode(byte)).join(''))
const decode = (value: string) => Uint8Array.from(atob(value), ch => ch.charCodeAt(0))

export async function recoverySetup(password: string) {
  const privateKey = await generateHybridIdentity()
  const recipient = await identityToRecipient(privateKey)
  const wrapper = new Encrypter()
  wrapper.setPassphrase(password)
  wrapper.setScryptWorkFactor(17)
  const encrypted = await wrapper.encrypt(privateKey)
  return { recipient, identity: encode(encrypted) }
}

export async function openRecovery(file: File, password: string) {
  if (file.size > 1024 * 1024) throw new Error('Invalid recovery file')
  const packet = JSON.parse(await file.text())
  if (packet.format !== 'los-pqsb-1' || typeof packet.identity !== 'string' || typeof packet.archive !== 'string') {
    throw new Error('Invalid recovery file')
  }
  const envelope = decode(packet.identity)
  if (!/^age-encryption\.org\/v1\n-> scrypt [A-Za-z0-9+/]+ 17\n/.test(new TextDecoder().decode(envelope.subarray(0, 128)))) {
    throw new Error('Invalid recovery identity')
  }
  const wrapper = new Decrypter()
  wrapper.addPassphrase(password)
  const privateKey = await wrapper.decrypt(envelope, 'text')
  const archive = new Decrypter()
  archive.addIdentity(privateKey)
  const receipt = JSON.parse(await archive.decrypt(decode(packet.archive), 'text'))
  if (receipt.version !== 1 || !/^[0-9a-f]{48}$/.test(receipt.proof) || !/^(?:[0-9a-f]{2})+$/.test(receipt.return_hex)) {
    throw new Error('Invalid recovery receipt')
  }
  return receipt as {
    source: string
    funding_txid: string
    return_address: string
    recovery_txid: string
    amount_sat: number
    return_fee_sat: number
    network: string
    proof: string
    return_hex: string
  }
}
