#!/usr/bin/env python3
"""Build the optional Hub signer's embedded assets from the pinned upstream checkout.

Example: python3 scripts/build-pqsb-runtime.py /path/to/PQSB amd64
Cross builds: provide CXX, STRIP, RUSTC and Cargo's target linker/cc-rs variables.
Use Rust 1.85.1, GNU C++ 13 and static glibc development packages for the target.
"""
import argparse
import gzip
import io
from pathlib import Path
import os
import subprocess
import tarfile
import tempfile
import zipfile

REV = '4fac166eaac22ac97fdf49d3242f35451c57f1d9'
APP = 'pqai-btc-everything/implementation-app'
ASSETS = Path(__file__).resolve().parents[1] / 'lightningos-light/tools/pqsb/assets'


def run(cmd, **kwargs):
    subprocess.run(cmd, check=True, **kwargs)


def build(checkout, arch):
    target = {'amd64': 'x86_64', 'arm64': 'aarch64'}[arch] + '-unknown-linux-gnu'
    with tempfile.TemporaryDirectory() as tmp:
        work = Path(tmp)
        # Only Git objects from the pinned commit are used, never worktree binaries.
        snapshot = subprocess.check_output(['git', '-C', checkout, 'archive', REV, 'LICENSE', APP])
        with tarfile.open(fileobj=io.BytesIO(snapshot)) as archive:
            archive.extractall(work, filter='data')
        src = work / APP
        ASSETS.mkdir(exist_ok=True)
        with zipfile.ZipFile(ASSETS / 'engine.zip', 'w') as z:
            for path in [work / 'LICENSE', *sorted((src / 'qsb2').glob('*.py'))]:
                name = 'LICENSE' if path.name == 'LICENSE' else 'qsb2/' + path.name
                z.writestr(zipfile.ZipInfo(name), path.read_bytes(), compress_type=zipfile.ZIP_DEFLATED)
        solver = [os.getenv('CXX','g++'), '-static','-s','-O2','-std=gnu++17','-x','c++','-DQSB_HOST_BUILD','-pthread']
        extra = ['-DQSB_X86_SHA','-msha','-msse4.1'] if arch=='amd64' else ['-DQSB_ARM_SHA','-march=armv8-a+crypto']
        fast = 'search_shani_cpu' if arch=='amd64' else 'search_armsha_cpu'
        for name, flags in [('search_cpu', []), (fast,extra)]:
            run(solver + flags + ['-o',work/name,'search.cu'], cwd=src/'solver')
        env = dict(os.environ, RUSTFLAGS='-C target-feature=+crt-static', CARGO_TARGET_DIR=str(work/'build'))
        run([os.getenv('CARGO','cargo'),'build','--locked','--release','--target',target],cwd=src/'verifier',env=env)
        run([os.getenv('STRIP','strip'),'-o',work/'qsb_verify',work/'build'/target/'release/qsb_verify'])
        with (ASSETS/f'linux-{arch}.tgz').open('wb') as f, gzip.GzipFile(filename='',fileobj=f,mode='wb',mtime=0) as gz, tarfile.open(fileobj=gz,mode='w|') as tar:
            for name in ['search_cpu',fast,'qsb_verify']:
                info=tarfile.TarInfo(name)
                info.size=(work/name).stat().st_size
                info.mode=0o755
                with (work/name).open('rb') as binary:
                    tar.addfile(info,binary)


if __name__=='__main__':
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument('checkout',type=Path)
    parser.add_argument('arch',choices=['amd64','arm64'])
    options=parser.parse_args()
    build(options.checkout,options.arch)
