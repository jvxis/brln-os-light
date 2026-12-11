"""Private, one-shot PQSB signer for the disposable lab. stdout contains only public metadata."""
import fcntl
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
from decimal import Decimal
from pathlib import Path

from control import NODES, btc, checked_lab, ln, wait_info

ENGINE = Path('/opt/los-regtest/pqsb-0562/pqai-btc-everything/implementation-app')
sys.path.insert(0, str(ENGINE))
from qsb2 import p2wsh_pins
from qsb2.tx import p2wsh_address

RETURN_FEE = 2200
SOURCE = re.compile(r'[0-9a-f]{64}:(?:0|[1-9][0-9]{0,9})')


def verified_address(keyfile):
    data = json.loads(keyfile.read_bytes())
    if data['network'] != 'regtest' or data['lock'] != 'p2wsh-pins':
        raise ValueError('unexpected vault')
    return p2wsh_address('regtest', p2wsh_pins.from_json(data).script)


def run_engine(*args):
    subprocess.run([sys.executable, '-m', 'qsb2', 'p2wsh', *map(str, args)],
                   cwd=ENGINE, check=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                   timeout=90)


def replace_file(path, data):
    with tempfile.NamedTemporaryFile(dir=path.parent, delete=False) as tmp:
        tmp.write(data)
        tmp.flush()
        os.fsync(tmp.fileno())
    os.replace(tmp.name, path)
    fd = os.open(path.parent, os.O_RDONLY)
    try:
        os.fsync(fd)
    finally:
        os.close(fd)


def check_source(node, source):
    coin = next((u for u in ln(node, 'listunspent')['utxos'] if u['outpoint'] == source), None)
    if not coin or int(coin['confirmations']) < 1 or int(coin['amount_sat']) < 5000:
        raise ValueError('confirmed spendable source required')


def prepare(node, source, folder, backup):
    if not backup.exists():
        with tempfile.TemporaryDirectory(dir=folder) as tmp:
            key = Path(tmp) / 'lock.json'
            run_engine('new', key, '--level', '64', '--network', 'regtest')
            replace_file(backup, key.read_bytes())
    address = verified_address(backup)
    record = {'source': source, 'address': address,
              'return_address': ln(node, 'newaddress', 'p2wkh')['address'], 'return_fee_sat': RETURN_FEE}
    replace_file(folder / 'record.json', json.dumps(record).encode())
    return record


def state(record, transactions):
    # Recover the funding receipt from native LND even if the panel closed during broadcast.
    for tx in transactions:
        inputs = tx.get('previous_outpoints', [])
        outputs = tx.get('output_details', [])
        if len(inputs) != 1 or inputs[0]['outpoint'] != record['source'] or len(outputs) != 1:
            continue
        out = outputs[0]
        if out['address'] == record['address'] and int(tx['num_confirmations']) >= 0:
            return {**record, 'txid': tx['tx_hash'], 'vout': int(out['output_index']),
                    'amount_sat': int(out['amount']), 'confirmations': int(tx['num_confirmations'])}
    return dict(record)


def return_coins(folder, backup, info, scratch):
    signed = folder / 'signed.hex'
    txid, vout = info['txid'], info['vout']
    if not info.get('confirmations'):
        raise ValueError('confirmed deposit and matching backup required')
    if not signed.exists():
        if not btc('gettxout', txid, vout):
            raise ValueError('deposit already spent')
        # Restore into a fresh signing directory from the verified backup.
        # Never disclose any witness until its exact bytes are durably saved.
        with tempfile.TemporaryDirectory(dir=scratch) as tmp:
            lock = Path(tmp) / 'lock.json'
            shutil.copyfile(backup, lock)
            fund = Path(tmp) / 'fund.hex'
            fund.write_text(btc('getrawtransaction', txid))
            run_engine('spend', lock, '--funding', fund, '--outpoint', f'{txid}:{vout}',
                       '--amount', info['amount_sat'], '--to', info['return_address'], '--fee', RETURN_FEE)
            raw = lock.with_suffix('.spend.hex').read_text().strip()
            verdict = btc('testmempoolaccept', json.dumps([raw]))[0]
            if not verdict['allowed']:
                raise ValueError('native validation failed')
            replace_file(signed, raw.encode())
    raw = signed.read_text()
    decoded = btc('decoderawtransaction', raw)
    inputs, outputs = decoded['vin'], decoded['vout']
    if (len(inputs) != 1 or len(outputs) != 1 or inputs[0]['txid'] != txid
            or inputs[0]['vout'] != vout or outputs[0]['scriptPubKey'].get('address') != info['return_address']
            or Decimal(str(outputs[0]['value'])) * 100000000 != info['amount_sat'] - RETURN_FEE):
        raise ValueError('signed return differs from the vault record')
    spend_id = decoded['txid']
    try:
        btc('getrawtransaction', spend_id)
    except RuntimeError:
        if btc('sendrawtransaction', raw) != spend_id:
            raise RuntimeError('unexpected broadcast receipt')
    return spend_id


def main(node, action, source=''):
    os.umask(0o077)
    if node not in NODES or action not in ('list', 'prepare', 'return'):
        raise ValueError('invalid request')
    checked_lab()
    wait_info(node)
    scratch = Path('/var/lib/lightningos/pqsb')
    root = Path('/var/lib/los-regtest/pqsb-backups') / node
    scratch.mkdir(mode=0o700, exist_ok=True)
    with (root / '.lock').open('a') as guard:
        fcntl.flock(guard, fcntl.LOCK_EX)
        transactions = ln(node, 'listchaintxns')['transactions']
        if action == 'list':
            items = []
            for file in sorted(root.glob('*/record.json')):
                info = state(json.loads(file.read_bytes()), transactions)
                signed = file.parent / 'signed.hex'
                if signed.exists():
                    info['return_txid'] = btc('decoderawtransaction', signed.read_text())['txid']
                    match = next((t for t in transactions if t['tx_hash'] == info['return_txid']), None)
                    info['return_seen'] = bool(match and int(match['num_confirmations']) >= 0)
                    info['returned'] = bool(match and int(match['num_confirmations']) > 0)
                items.append(info)
            return items
        if not SOURCE.fullmatch(source):
            raise ValueError('invalid source')
        folder = root / source.replace(':', '-')
        backup = root / (folder.name + '.json')
        if action == 'prepare':
            check_source(node, source)
            folder.mkdir(mode=0o700, exist_ok=True)
        file = folder / 'record.json'
        if not file.exists() and action == 'prepare':
            prepare(node, source, folder, backup)
        info = state(json.loads(file.read_bytes()), transactions)
        if verified_address(backup) != info['address']:
            raise ValueError('backup does not match deposit address')
        if action == 'return':
            info['return_txid'] = return_coins(folder, backup, info, scratch)
        return info


if __name__ == '__main__':
    try:
        print(json.dumps(main(*sys.argv[1:])))
    except Exception:
        sys.exit('PQSB laboratory operation failed')
