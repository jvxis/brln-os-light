"""Exercise the opt-in Bob panel using one freshly mined, fictitious deposit."""
import importlib.util
import time
from decimal import Decimal
from pathlib import Path
from control import btc, checked_lab, ln, mine, wait_info

spec = importlib.util.spec_from_file_location('verify_los', '/opt/los-regtest/verify-los.py')
api_module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(api_module)


def eventually(read, condition):
    for _ in range(60):
        value = read()
        if condition(value):
            return value
        time.sleep(1)
    raise RuntimeError('Native or panel state did not converge')


def verify():
    checked_lab()
    api = api_module.LabAPI('bob', 8543)
    route = '/api/onchain/pqsb'
    api.call(route, expected=401)
    api.login()
    receiver = ln('bob', 'newaddress', 'p2wkh')['address']
    source_tx = btc('sendtoaddress', receiver, '0.001', wallet=True)
    mine(6)
    coins = lambda: api.call('/api/onchain/utxos')['items']
    coin = next(u for u in eventually(coins, lambda rows: any(u['txid'] == source_tx for u in rows))
                if u['txid'] == source_tx)
    source = {'source': coin['outpoint']}
    api.call(route + '/prepare', {'source': '../invalid'}, expected=400)
    lease = {'outpoints': [source['source']]}
    api.call('/api/onchain/utxos/lock', lease)
    try:
        api.call(route + '/prepare', source, expected=409)
    finally:
        api.call('/api/onchain/utxos/unlock', lease)
    vault = api.call(route + '/prepare', source)
    assert api.call(route + '/prepare', source) == vault
    api.call('/api/onchain/utxos/lock', lease)
    try:
        api.call(route + '/prepare', source, expected=409)
    finally:
        api.call('/api/onchain/utxos/unlock', lease)
    payload = dict(address=vault['address'], amount_sat=0, sweep_all=True, sat_per_vbyte=2,
                   outpoints=[source['source']])
    preview = api.call('/api/wallet/send/preview', payload)
    assert preview['enough_funds']
    api.call('/api/wallet/send', payload, expected=428)
    txid = api.financial('/api/wallet/send', payload)['txid']
    mine(1)
    read = lambda: next(v for v in api.call(route) if v['source'] == source['source'])
    current = eventually(read, lambda v: v.get('confirmations', 0) > 0)
    assert current['txid'] == txid and current['amount_sat'] < 100000
    tx = btc('getrawtransaction', txid, 'true')
    assert len(tx['vin']) == len(tx['vout']) == 1
    assert f"{tx['vin'][0]['txid']}:{tx['vin'][0]['vout']}" == source['source']
    assert tx['vout'][0]['scriptPubKey']['type'] == 'witness_v0_scripthash'
    api.call(route + '/return', source, expected=428)
    payload = {**source, 'confirm_password': Path('/etc/los-regtest/bob/ui-password').read_text().strip()}
    receipt = api.call(route + '/return', payload)['return_txid']
    assert api.call(route + '/return', payload)['return_txid'] == receipt
    mine(1)
    eventually(read, lambda v: v.get('returned'))
    result = btc('getrawtransaction', receipt, 'true')
    assert len(result['vin']) == len(result['vout']) == 1 and result['vin'][0]['txid'] == txid
    assert result['vout'][0]['scriptPubKey']['address'] == vault['return_address']
    returned = int(Decimal(str(result['vout'][0]['value'])) * 100000000)
    assert returned == current['amount_sat'] - vault['return_fee_sat']
    wait_info('bob')
    print(f"Deposit {txid}, {current['amount_sat']} sats. Restored return {receipt}, {returned} sats.")


if __name__ == '__main__':
    verify()
