#!/usr/bin/env python3
"""Seal a one-use PQSB vault before its funding transaction can be published."""
import argparse
import fcntl
import hashlib
import json
import os
from pathlib import Path
import re
import secrets
import stat
import subprocess
import sys
import tempfile

ENGINE = Path(os.environ.get('LOS_PQSB_ENGINE', '/opt/lightningos-pqsb/engine/pqai-btc-everything/implementation-app'))
sys.path.insert(0, str(ENGINE))
from qsb2 import check, p2wsh_pins
from qsb2.tx import Input, Tx, parse_tx, p2wsh_address, script_of_address

STATE = Path('/var/lib/lightningos/pqsb-mainnet')
CONFIG = Path('/etc/lightningos/pqsb-mainnet.json')
SOURCE = re.compile(r'[a-f0-9]{64}:(0|[1-9][0-9]{0,9})')


def sync_write(path, data):
    with tempfile.NamedTemporaryFile(dir=path.parent, delete=False) as tmp:
        tmp.write(data)
        tmp.flush()
        os.fsync(tmp.fileno())
    os.replace(tmp.name, path)
    fd = os.open(path.parent, os.O_DIRECTORY)
    try:
        os.fsync(fd)
    finally:
        os.close(fd)


def read_protected_config():
    metadata = CONFIG.lstat()
    if not stat.S_ISREG(metadata.st_mode) or metadata.st_uid or metadata.st_mode & 0o022:
        raise ValueError('configuration must be root-controlled')
    cfg = json.loads(CONFIG.read_bytes())
    if not re.fullmatch(r'age1[0-9a-z]{58}', cfg['recipient']):
        raise ValueError('invalid age recovery recipient')
    return cfg


def public(record):
    fields = ('source', 'address', 'return_address', 'return_fee_sat', 'amount_sat',
              'funding_fee_sat', 'sat_per_vbyte', 'funding_txid', 'recovery_txid')
    return {key: record[key] for key in fields}


def engine(*args):
    subprocess.run([sys.executable, '-m', 'qsb2', 'p2wsh', *map(str, args)], cwd=ENGINE,
                   stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, check=True)


def validate_recovery(record):
    network = record['network']
    if network not in ('main', 'regtest') or record['version'] != 1:
        raise ValueError('unsupported recovery packet')
    fund = parse_tx(bytes.fromhex(record['funding_hex']))
    refund = parse_tx(bytes.fromhex(record['return_hex']))
    if len(fund.inputs) != 1 or len(fund.outputs) != 1 or len(refund.inputs) != 1 or len(refund.outputs) != 1:
        raise ValueError('unexpected transaction shape')
    lock = p2wsh_pins.from_json(record['lock'])
    address = p2wsh_address(network, lock.script)
    coin = fund.inputs[0]
    if (address != record['address'] or record['lock']['network'] != network
            or f'{coin.txid}:{coin.vout}' != record['source'] or fund.txid() != record['funding_txid']
            or fund.outputs[0] != (record['amount_sat'], script_of_address(address, network))
            or refund.inputs[0].txid != fund.txid() or refund.inputs[0].vout != 0
            or refund.txid() != record['recovery_txid'] or record['return_fee_sat'] <= 0
            or refund.outputs[0] != (record['amount_sat'] - record['return_fee_sat'],
                                     script_of_address(record['return_address'], network))):
        raise ValueError('recovery packet does not match transactions')
    if check.consensus(record['return_hex'], record['funding_hex'], 0) is not True:
        raise ValueError('recovery witness rejected')


def seal(req, recipient, folder, network, wrapped_identity=None):
    check.require_verifier()
    txid, vout = req['source'].split(':')
    # Only native witness inputs: the source signature will not change the txid.
    funding = Tx(2, 0)
    funding.inputs.append(Input(txid, int(vout), sequence=0xffffffff))
    # Keep the upstream signer's plaintext working files off persistent storage.
    with tempfile.TemporaryDirectory(prefix='los-pqsb-', dir='/dev/shm') as scratch:
        key = Path(scratch) / 'LOCK.json'
        engine('new', key, '--level', 80, '--network', network)
        lock = json.loads(key.read_bytes())
        verified_lock = p2wsh_pins.from_json(lock)
        address = p2wsh_address(network, verified_lock.script)
        if 'return_rate' in req:
            req['return_fee_sat'] = req['return_rate'] * verified_lock.spend_vsize(script_of_address(req['return_address'], network))
        amount = req['amount_sat']
        funding.outputs.append((amount, script_of_address(address, network)))
        funding_hex = funding.serialize().hex()
        fundfile = Path(scratch) / 'FUND.hex'
        fundfile.write_text(funding_hex)
        engine('spend', key, '--outpoint', funding.txid() + ':0', '--amount', amount,
               '--to', req['return_address'], '--fee', req['return_fee_sat'], '--funding', fundfile)
        signed = key.with_suffix('.spend.hex').read_text().strip()
        record = dict(req, version=1, network=network, address=address, funding_txid=funding.txid(),
                      funding_hex=funding_hex, recovery_txid=parse_tx(bytes.fromhex(signed)).txid(),
                      return_hex=signed, lock=json.loads(key.read_bytes()), proof=secrets.token_hex(24))
        validate_recovery(record)
        encrypt = [os.environ['LOS_PQSB_MANAGER'], 'pqsb-encrypt', recipient] if wrapped_identity else ['/usr/bin/age', '-r', recipient]
        ciphertext = subprocess.run(encrypt, input=json.dumps(record).encode(),
                                    stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, check=True).stdout
        # The external packet contains the private lock and the exact signed return.
        # Normal node operations retain only the pre-signed return and public receipt.
        if wrapped_identity:
            import base64
            packet = {'format': 'los-pqsb-1', 'identity': wrapped_identity,
                      'archive': base64.b64encode(ciphertext).decode()}
            sync_write(folder / 'recovery.json', json.dumps(packet).encode())
        else:
            sync_write(folder / 'recovery.age', ciphertext)
        local = public(record) | {k: record[k] for k in ('funding_hex', 'return_hex', 'network')}
        if wrapped_identity:
            local['backup_format'] = 'los-pqsb-1'
        local['proof_hash'] = hashlib.sha256(record['proof'].encode()).hexdigest()
        index = folder.parent / 'addresses'
        index.mkdir(mode=0o700, exist_ok=True)
        sync_write(index / address, record['source'].encode())
        sync_write(folder / 'vault.json', json.dumps(local).encode())


def main():
    os.umask(0o077)
    parser = argparse.ArgumentParser()
    parser.add_argument('action', choices=['prepare', 'inspect', 'recover', 'selftest'])
    parser.add_argument('--archive', type=Path)
    parser.add_argument('--identity', type=Path)
    parser.add_argument('--output', type=Path)
    args = parser.parse_args()
    if args.action == 'selftest':
        check.require_verifier()
        return
    if args.action != 'prepare':
        if not args.archive or not args.identity:
            parser.error('recovery requires --archive and --identity')
        raw = subprocess.run(['/usr/bin/age', '-d', '-i', str(args.identity), str(args.archive)],
                             stdout=subprocess.PIPE, check=True).stdout
        record = json.loads(raw)
        validate_recovery(record)
        print(json.dumps(public(record) | {'network':record['network'], 'backup_proof':record['proof']}))
        if args.action == 'recover':
            if not args.output:
                parser.error('supply a new --output path for the signed return')
            with args.output.open('x') as out:
                out.write(record['return_hex'] + '\n')
        return
    req = json.load(sys.stdin)
    if not SOURCE.fullmatch(req['source']):
        raise ValueError('invalid outpoint')
    cfg = req.pop('managed_setup') if os.environ.get('LOS_PQSB_MANAGER') else read_protected_config()
    network = cfg.get('network', 'main')
    if network != 'main' and not (network == 'regtest' and
            Path('/etc/los-regtest/LAB_ONLY').read_text().strip() == 'LOS_REGTEST_ONLY'):
        raise ValueError('wrong network')
    rate = req['sat_per_vbyte']
    if (not 1 <= rate <= 1000 or not 1 <= req['return_fee_sat'] <= req['amount_sat'] // 5
            or req['amount_sat'] - req['return_fee_sat'] < 546):
        raise ValueError('invalid amounts')
    folder = STATE / req['source'].replace(':', '-')
    folder.mkdir(mode=0o700, parents=True, exist_ok=True)
    with (folder / 'signer.lock').open('a') as guard:
        fcntl.flock(guard, fcntl.LOCK_EX)
        if not (folder / 'vault.json').exists():
            seal(req, cfg['recipient'], folder, network, cfg.get('identity'))


if __name__ == '__main__':
    main()
