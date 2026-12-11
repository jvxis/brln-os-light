"""Exercise the production custody adapter only on the disposable Charlie panel."""
import argparse
import json
from pathlib import Path
import runpy
import subprocess
import tempfile
import time
from urllib.parse import quote

from control import btc, checked_lab, ln, mine


def wait_for(fn, seconds=60):
    for _ in range(seconds):
        value = fn()
        if value:
            return value
        time.sleep(1)
    raise RuntimeError('native state did not converge')


def verify(identity, source):
    checked_lab()
    api = runpy.run_path('/opt/los-regtest/verify-los.py')['LabAPI']('charlie', 8643)
    route = '/api/onchain/pqsb-custody'
    api.call(route, expected=401)
    api.login()
    pw = Path('/etc/los-regtest/charlie/ui-password').read_text().strip()
    if not source:
        fid = btc('sendtoaddress', (addr := ln('charlie','newaddress','p2wkh')['address']), '0.001', wallet=True)
        mine(2)
        src_tx = btc('getrawtransaction', fid, 'true')
        source = next(f"{fid}:{v['n']}" for v in src_tx['vout'] if v['scriptPubKey'].get('address') == addr)
        wait_for(lambda: any(u['outpoint']==source for u in api.call('/api/onchain/utxos')['items']))
        prepare = dict(source=source, sat_per_vbyte=2, return_sat_per_vbyte=2)
        api.call(route+'/prepare', prepare, expected=428)
        lease = {'outpoints': [source]}
        api.call('/api/onchain/utxos/lock', lease)
        try:
            api.call(route+'/prepare', dict(prepare, confirm_password=pw), expected=409)
        finally:
            api.call('/api/onchain/utxos/unlock', lease)
        api.call(route+'/prepare', dict(prepare, confirm_password=pw), expected=202)
    def record():
        try:
            state = api.call(route)
        except RuntimeError as error:
            if 'HTTP 503;' in str(error):
                return None  # LND may briefly lag a newly mined block.
            if 'HTTP 401;' in str(error):
                api.login()
                return None
            raise
        if state['failed'] == source:
            raise RuntimeError('signer failed')
        return next((v for v in state['vaults'] if v['source']==source), None)
    v=wait_for(record, 7200)
    path = route+'/'+quote(source,safe='')
    request=dict(address=v['address'],outpoints=[source],sat_per_vbyte=v['sat_per_vbyte'],amount_sat=0,sweep_all=True,label='pqsb-v1:'+source)
    api.call(path+'/verify',{'proof':'0'*48},expected=400)
    if not v['verified']:
        api.call('/api/financial/intents', dict(path='/api/wallet/send',method='POST',payload=request), expected=400)
    with tempfile.TemporaryDirectory() as tmp:
        archive=Path(tmp)/'external.age'
        with api.client.open(api.base+path+'/backup') as response:
            archive.write_bytes(response.read())
        assert archive.read_bytes().startswith(b'age-encryption.org/v1\n')
        broken = Path(tmp)/'truncated.age'
        broken.write_bytes(archive.read_bytes()[:-16])
        bad = subprocess.run(['age','-d','-i',str(identity),str(broken)],stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL)
        assert bad.returncode != 0
        recovered=Path(tmp)/'return.hex'
        out=subprocess.check_output(['python3','/opt/lightningos-pqsb/vault.py','recover','--archive',str(archive),'--identity',str(identity),'--output',str(recovered)])
        receipt=json.loads(out)
        assert receipt['network']=='regtest' and receipt['source']==source
        api.call(path+'/verify',{'proof':receipt['backup_proof']})
        api.call('/api/wallet/send',request,expected=428)
        txid=v['funding_txid'] if v['funded'] else api.financial('/api/wallet/send',request)['txid']
        assert txid==receipt['funding_txid']
        mine(1)
        wait_for(lambda: (record() or {}).get('confirmations',0)>0)
        raw=recovered.read_text().strip()
        assert btc('testmempoolaccept',json.dumps([raw]))[0]['allowed']
        api.call(path+'/return',{},expected=428)
        returned=api.call(path+'/return',{'confirm_password':pw})['txid']
        assert returned==receipt['recovery_txid']==btc('decoderawtransaction',raw)['txid']
        assert api.call(path+'/return',{'confirm_password':pw})['txid']==returned
        mine(1)
        wait_for(lambda: (record() or {}).get('returned'))
        print('Confirmed fixed funding',txid,'and independently recovered return',returned)


if __name__=='__main__':
    parser=argparse.ArgumentParser()
    parser.add_argument('--identity',type=Path,required=True)
    parser.add_argument('--source',help='resume an already prepared test fixture')
    args=parser.parse_args()
    verify(args.identity,args.source)
