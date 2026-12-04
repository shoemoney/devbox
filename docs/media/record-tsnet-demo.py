#!/usr/bin/env python3
"""Local-only demo session for asciinema; never enrolls a Tailscale node.

Build devbox and devbox-hub into a temporary bin directory, put it on PATH,
then run from the repository root:
  asciinema rec -q --cols 100 --rows 28 -e TERM \
    -c 'python3 docs/media/record-tsnet-demo.py' docs/media/tsnet-walkthrough.cast
  npx --yes svg-term-cli@2.1.1 --in docs/media/tsnet-walkthrough.cast \
    --out docs/media/tsnet-walkthrough.svg --window
"""
import json
import os
from pathlib import Path
import shutil
import socket
import subprocess
import tempfile
import time


def scene(title):
    print('\033[2J\033[H' + title + '\n', flush=True)


def command(display, args, env=None):
    print('$ ' + display, flush=True)
    result = subprocess.run(args, env=env, check=False)
    if result.returncode:
        raise RuntimeError(f"demo command failed: {display}")
    time.sleep(1)


def rpc(proc, request):
    proc.stdin.write(json.dumps(request) + '\n')
    proc.stdin.flush()
    return json.loads(proc.stdout.readline())


root = Path(tempfile.mkdtemp(prefix='dbdemo-'))
processes = []
try:
    os.chdir(root)
    a = dict(os.environ, XDG_CONFIG_HOME=str(root / 'config-a'))
    b = dict(os.environ, XDG_CONFIG_HOME=str(root / 'config-b'))
    scene('devbox: local proof, no tailnet enrollment')
    command('devbox mcp --help', ['devbox', 'mcp', '--help'], a)
    time.sleep(4)

    scene('Loopback hub + two isolated client configurations')
    with socket.socket() as reserve:
        reserve.bind(('127.0.0.1', 0))
        port = reserve.getsockname()[1]
    hubargs = ['devbox-hub', 'serve', '--data', 'hub-data', '--listen', f'127.0.0.1:{port}']
    print('$ ' + ' '.join(hubargs), flush=True)
    hub = subprocess.Popen(hubargs, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
    processes.append(hub)
    line = hub.stdout.readline()
    print(line, end='', flush=True)
    endpoint = 'http://' + line.split('listening on ')[1].split(' ')[0]
    print('HUB=' + endpoint, flush=True)
    for name, env in [('A', a), ('B', b)]:
        token = subprocess.check_output(['devbox-hub', 'token', '--data', 'hub-data'], text=True).strip()
        command(f'XDG_CONFIG_HOME=config-{name.lower()} devbox join "$HUB" "$(devbox-hub token --data hub-data)"',
                ['devbox', 'join', endpoint, token], env)
    time.sleep(3)

    scene('Publish one real file, then mount on both clients')
    (root / 'box-a').mkdir()
    command("printf 'hello from client A\\n' > box-a/hello.txt", ['sh', '-c', "printf 'hello from client A\\n' > box-a/hello.txt"])
    command('XDG_CONFIG_HOME=config-a devbox publish box-a demo', ['devbox', 'publish', 'box-a', 'demo'], a)
    command('XDG_CONFIG_HOME=config-a devbox mount demo box-a', ['devbox', 'mount', 'demo', 'box-a'], a)
    command('XDG_CONFIG_HOME=config-b devbox mount demo box-b', ['devbox', 'mount', 'demo', 'box-b'], b)
    command('cmp box-a/hello.txt box-b/hello.txt', ['cmp', 'box-a/hello.txt', 'box-b/hello.txt'])
    command('cat box-b/hello.txt', ['cat', 'box-b/hello.txt'])
    time.sleep(3)

    scene('Live sync: change A, verify the bytes at B')
    for name, env in [('a', a), ('b', b)]:
        daemon = subprocess.Popen(['devbox', 'start'], env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
        processes.append(daemon)
        print(f'$ XDG_CONFIG_HOME=config-{name} devbox start  # background for demo', flush=True)
        print(daemon.stdout.readline(), end='', flush=True)
    command("printf 'live edit from A\\n' >> box-a/hello.txt", ['sh', '-c', "printf 'live edit from A\\n' >> box-a/hello.txt"])
    deadline = time.monotonic() + 12
    while (root / 'box-b/hello.txt').read_bytes() != (root / 'box-a/hello.txt').read_bytes():
        if time.monotonic() > deadline:
            raise RuntimeError('live sync did not converge')
        time.sleep(0.1)
    command('cmp box-a/hello.txt box-b/hello.txt', ['cmp', 'box-a/hello.txt', 'box-b/hello.txt'])
    command('cat box-b/hello.txt', ['cat', 'box-b/hello.txt'])
    time.sleep(3)

    scene('Real MCP discovery over stdio')
    print('$ devbox mcp  # MCP client sends initialize, then tools/list', flush=True)
    mcp = subprocess.Popen(['devbox', 'mcp'], env=a, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
    processes.append(mcp)
    reply = rpc(mcp, {'jsonrpc': '2.0', 'id': 1, 'method': 'initialize', 'params': {'protocolVersion': '2025-03-26', 'capabilities': {}, 'clientInfo': {'name': 'local-demo', 'version': '1'}}})
    assert 'result' in reply, reply
    mcp.stdin.write(json.dumps({'jsonrpc': '2.0', 'method': 'notifications/initialized'}) + '\n')
    mcp.stdin.flush()
    reply = rpc(mcp, {'jsonrpc': '2.0', 'id': 2, 'method': 'tools/list', 'params': {}})
    names = sorted(t['name'] for t in reply['result']['tools'])
    assert len(names) == 5, names
    print('\n'.join(names), flush=True)
    print('\nVerified: matching file bytes, live sync, five inspection tools.', flush=True)
    print('Next: replay this demo, follow the walkthrough, or close the player.', flush=True)
    time.sleep(6)
    print('Demo complete. All local demo processes are being stopped.', flush=True)
finally:
    for proc in reversed(processes):
        if proc.poll() is None:
            proc.terminate()
            try:
                proc.wait(timeout=12)
            except subprocess.TimeoutExpired:
                proc.kill()
                proc.wait()
    shutil.rmtree(root)
