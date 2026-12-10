#!/usr/bin/env python3
"""Linux-only companion to perf-budget.sh; standard library, isolated child PIDs.

Runtime counts/profile ports come from test-only launchers (two observer
 goroutines plus transient request goroutines). CPU/RSS/FDs come from /proc.
Context switches summed across live threads are a wakeup proxy, NOT exact
wakeups: /proc does not expose a process wakeup counter. Profiles add overhead.
"""
import argparse
import concurrent.futures
import hashlib
import json
import os
from pathlib import Path
import shutil
import signal
import socket
import subprocess
import tempfile
import threading
import time
import urllib.request

ROOT = Path(__file__).resolve().parent.parent
parser = argparse.ArgumentParser(description=__doc__)
parser.add_argument('--no-wakeups', action='store_true', help='disable optional privileged BPF scheduler wakeup counting')
parser.add_argument('--quick', action='store_true', help='reduced fixtures, ~2-minute warm smoke')
parser.add_argument('--max-rss-mib', type=int, default=16000, help='stop this run if measured daemons exceed this combined RSS (default 16000 MiB)')
parser.add_argument('--output', type=Path, default=None, help='new evidence directory (must not exist; default: private mkdtemp under /var/tmp)')
args = parser.parse_args()
if args.output is None:
    OUT = Path(tempfile.mkdtemp(prefix='devbox-perf-' + time.strftime('%Y%m%d-%H%M%S') + '-', dir='/var/tmp'))
else:
    OUT = args.output.absolute()
    try:
        OUT.parent.mkdir(parents=True, exist_ok=True)
        os.mkdir(OUT, 0o700)  # atomic: fails if the path already exists
    except FileExistsError:
        parser.error('output directory already exists. Options: [1 default] choose a new --output; [2] omit --output for a private temp directory; [Ctrl-C] exit.')
TMP = Path(tempfile.mkdtemp(prefix='dbperf-', dir='/var/tmp'))
PROCS = []
LOGS = []
ROWS = []
STOP = threading.Event()
LOCK = threading.Lock()
ACTIVE = {}
SAMPLES = []
WAKES = {}
TRACE_READY = threading.Event()
TRACE_PROCESS = None
PHASE = "setup"
HZ = os.sysconf('SC_CLK_TCK')
QUICK = args.quick
IDLE = 8 if QUICK else 300
COUNT = 1000 if QUICK else 50000
SIZE = 4096 if QUICK else 65536
BULK = 16 * 1024**2 if QUICK else 2 * 1024**3
EDITS = 100 if QUICK else 2000
BURST = 5 if QUICK else 60


def run(argv, env=None, timeout=1800):
    p = subprocess.Popen([str(x) for x in argv], env=env, cwd=ROOT, text=True,  # nosemgrep: python.lang.security.audit.dangerous-subprocess-use-audit -- argv list, no shell, args built by this script
                         stdout=subprocess.PIPE, stderr=subprocess.STDOUT, start_new_session=True)
    p.required = False
    PROCS.append(p)
    try:
        output, _ = p.communicate(timeout=timeout)
    except BaseException:
        os.killpg(p.pid, signal.SIGKILL)
        p.wait()
        raise
    if p.returncode:
        raise RuntimeError(f'{argv[0]} {argv[1]} failed ({p.returncode}): {output[-6000:]}')
    return output



def port():
    with socket.socket() as s:
        s.bind(('127.0.0.1', 0))
        return s.getsockname()[1]


LOOPBACK = urllib.request.build_opener(urllib.request.ProxyHandler({}))


def fetch(url, timeout=5):
    # All requests are to 127.0.0.1: never route them through a proxy.
    with LOOPBACK.open(url, timeout=timeout) as r:
        return r.read()


def wait_for(fn, label, timeout=1800):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        try:
            value = fn()
            if value:
                return value
        except (OSError, ValueError, KeyError):
            pass
        for p in PROCS:
            if p.poll() is not None and getattr(p, 'required', False):
                raise RuntimeError(f'{label}: {p.args} exited {p.returncode}')
        time.sleep(.2 if QUICK else 1)
    raise RuntimeError(f'timeout waiting for {label}')


def spawn(argv, name, env=None, probe=False):
    log = open(OUT / (name + '.log'), 'ab')
    LOGS.append(log)
    p = subprocess.Popen([str(x) for x in argv], env=env, cwd=ROOT, stdout=log, stderr=log, start_new_session=True)  # nosemgrep: python.lang.security.audit.dangerous-subprocess-use-audit -- argv list, no shell, args built by this script
    p.required = True
    p.probe = None
    PROCS.append(p)
    if probe:
        p.probe = int(env['PERF_RUNTIME_ADDR'].split(':')[1])
    return p


def stop(p):
    p.required = False
    if p.poll() is None:
        try:
            os.killpg(p.pid, signal.SIGTERM)
        except PermissionError:
            subprocess.run(['sudo', '-n', 'kill', '-TERM', '--', '-' + str(p.pid)], check=True)
        try:
            p.wait(15)
        except subprocess.TimeoutExpired:
            try:
                os.killpg(p.pid, signal.SIGKILL)
            except PermissionError:
                subprocess.run(['sudo', '-n', 'kill', '-KILL', '--', '-' + str(p.pid)], check=True)
            p.wait()


def cleanup():
    signal.signal(signal.SIGTERM, signal.SIG_IGN)
    signal.signal(signal.SIGINT, signal.SIG_IGN)
    STOP.set()
    for p in reversed(PROCS):
        stop(p)
    for log in LOGS:
        log.close()
    shutil.rmtree(TMP)


def sample(p, runtime_probe=False, probe_errors=False):
    stat = Path(f'/proc/{p.pid}/stat').read_text().split(') ', 1)[1].split()
    status = Path(f'/proc/{p.pid}/status').read_text().splitlines()
    rss = next(int(x.split()[1]) for x in status if x.startswith('VmRSS:'))
    peak = next(int(x.split()[1]) for x in status if x.startswith('VmHWM:'))
    fds = list(Path(f'/proc/{p.pid}/fd').iterdir())
    watches = 0
    for fd in fds:
        try:
            if 'inotify' in os.readlink(fd):
                watches += Path(f'/proc/{p.pid}/fdinfo/{fd.name}').read_text().count('inotify wd:')
        except OSError:
            pass
    switches = {}
    for task in Path(f'/proc/{p.pid}/task').iterdir():
        try:
            lines = (task / 'status').read_text().splitlines()
            switches[task.name] = sum(int(x.split()[1]) for x in lines if x.startswith(('voluntary_ctxt_switches:', 'nonvoluntary_ctxt_switches:')))
        except OSError:
            pass
    d = dict(t=time.monotonic(), pid=p.pid, rss_kib=rss, hwm_kib=peak,
             cpu_s=(int(stat[11]) + int(stat[12])) / HZ, fds=len(fds), watches=watches, switches=switches)
    return probe(p, d, runtime_probe, probe_errors)


def probe(p, d, runtime_probe, tolerate):
    if runtime_probe and p.probe:
        try:
            d.update(json.loads(fetch(f'http://127.0.0.1:{p.probe}/perf/runtime')))
        except (OSError, ValueError):
            if not tolerate:
                raise
            d['probe_error'] = True
    return d


def start_wakeup_trace():
    global TRACE_PROCESS
    if args.no_wakeups or not shutil.which('bpftrace'):
        return False
    prefix = [] if os.geteuid() == 0 else ['sudo', '-n']
    program = ('BEGIN { printf("PERF_WAKE_READY\\n"); } '
               'rawtracepoint:sched_wakeup { $task = (struct task_struct *)arg0; '
               'if ($task->group_leader->real_parent->tgid == ' + str(os.getpid()) + ') '
               '{ @wakes[$task->tgid] = count(); } } '
               'interval:s:1 { print(@wakes); clear(@wakes); }')
    err = open(OUT / 'wakeups-stderr.log', 'w')
    LOGS.append(err)
    p = subprocess.Popen(prefix + ['bpftrace', '-q', '-B', 'line', '-f', 'json', '-e', program],  # nosemgrep: python.lang.security.audit.dangerous-subprocess-use-audit -- argv list, no shell, args built by this script
                         stdout=subprocess.PIPE, stderr=err, text=True, start_new_session=True)
    p.required = False
    PROCS.append(p)
    TRACE_PROCESS = p
    def read():
        with open(OUT / 'wakeups.jsonl', 'w') as raw:
            for line in p.stdout:
                try:
                    item = json.loads(line)
                    if item.get('type') == 'printf' and 'PERF_WAKE_READY' in item.get('data', ''):
                        TRACE_READY.set()
                    counts = item.get('data', {}).get('@wakes', {}) if item.get('type') == 'map' else {}
                    if counts:
                        now = time.monotonic()
                        with LOCK:
                            for pid, count in counts.items():
                                WAKES[int(pid)] = WAKES.get(int(pid), 0) + count
                            raw.write(json.dumps(dict(t=now, scenario=PHASE, counts=counts)) + '\n')
                        raw.flush()
                except (ValueError, AttributeError):
                    pass
    threading.Thread(target=read, daemon=True).start()
    if not TRACE_READY.wait(15):
        stop(p)
        return False
    return True


def sampler():
    tick = 0
    with open(OUT / 'samples.jsonl', 'w') as raw:
        while not STOP.is_set():
            with LOCK:
                active = dict(ACTIVE)
            total_rss = 0
            for name, p in active.items():
                try:
                    d = sample(p, False)
                    total_rss += d['rss_kib']  # counted before the optional probe
                    d['process'] = name
                    d['scenario'] = PHASE
                    with LOCK:
                        SAMPLES.append(d)
                    probe(p, d, tick % 5 == 0, True)
                    raw.write(json.dumps(d) + '\n')
                    raw.flush()
                except (OSError, ValueError, StopIteration):
                    pass
            if total_rss > args.max_rss_mib * 1024:
                try:
                    (OUT / 'resource-limit.json').write_text(json.dumps(dict(rss_mib=total_rss/1024, limit_mib=args.max_rss_mib)))
                except OSError:
                    pass  # best effort (disk full); the runner must still stop
                finally:
                    os.kill(os.getpid(), signal.SIGTERM)
                return
            tick += 1
            STOP.wait(1)


class ScenarioFailure(RuntimeError):
    pass


def measure(label, action):
    global PHASE
    print('Measuring ' + label, flush=True)
    with LOCK:
        active = dict(ACTIVE)
        PHASE = label
        wake_begin = dict(WAKES)
    begin = {name: sample(p, True) for name, p in active.items()}
    started = time.monotonic()
    error = None
    try:
        action()
    except ScenarioFailure as e:
        error = str(e)
        print('Scenario incomplete: ' + error, flush=True)
    elapsed = time.monotonic() - started
    with LOCK:
        wake_end = dict(WAKES)
    for name, p in active.items():
        end = sample(p, True)
        with LOCK:
            window = [begin[name]] + [s for s in SAMPLES if s['pid'] == p.pid and started <= s['t'] <= end['t']] + [end]
        switches = sum(sum(max(0, s['switches'].get(t, 0) - prev['switches'].get(t, s['switches'].get(t, 0))) for t in s['switches']) for prev, s in zip(window, window[1:]))
        row = dict(scenario=label, process=name, pid=p.pid, started=started, ended=started+elapsed, seconds=round(elapsed, 3),
                   error=error,
                   wakeups_s=round((wake_end.get(p.pid, 0)-wake_begin.get(p.pid, 0))/elapsed, 2) if TRACE_READY.is_set() and TRACE_PROCESS.poll() is None else None,
                   cpu_s=round(end['cpu_s']-begin[name]['cpu_s'], 3),
                   rss_mean_mib=round(sum(s['rss_kib'] for s in window)/len(window)/1024, 2),
                   rss_peak_mib=round(max(s['rss_kib'] for s in window)/1024, 2),
                   rss_end_mib=round(end['rss_kib']/1024, 2),
                   goroutines=end.get('goroutines'), goroutines_peak=max(s.get('goroutines', 0) for s in window),
                   fds=max(s['fds'] for s in window), watches=max(s['watches'] for s in window),
                   context_switches_s=round(switches/elapsed, 2),
                   heap_end_mib=round(end.get('heap_alloc', 0)/1024**2, 2),
                   allocated_mib=round((end.get('total_alloc', 0)-begin[name].get('total_alloc', 0))/1024**2, 2))
        ROWS.append(row)
        print(f"{label:24} {name:7} {elapsed:7.1f}s CPU {row['cpu_s']:7.2f}s RSS mean/peak {row['rss_mean_mib']:8.1f}/{row['rss_peak_mib']:8.1f} MiB G {row['goroutines']:3} FD {row['fds']:3} ctx/s {row['context_switches_s']:7.1f} wake/s {str(row['wakeups_s']):>7}", flush=True)
    (OUT / 'results.json').write_text(json.dumps(ROWS, indent=2) + '\n')
    return error is None


def main():
    meta = dict(quick=QUICK, source=run(['git', 'rev-parse', 'HEAD']).strip(), hostname=socket.gethostname(),
                uname=list(os.uname()), go=run(['go', 'version']).strip(), idle_seconds=IDLE,
                large_files=COUNT, file_bytes=SIZE, bulk_bytes=BULK, edits=EDITS, burst_seconds=BURST,
                loadavg=Path('/proc/loadavg').read_text().strip(),
                notes=['test-only runtime probe adds HTTP listener and observer goroutines',
                       'context switches are a wakeup proxy; exact wakeups not available via proc',
                       'RSS excludes kernel inotify memory and filesystem page cache',
                       '1-second proc samples; runtime counts every 5 seconds and phase endpoints',
                       'GOMAXPROCS=' + os.environ.get('GOMAXPROCS', 'unset')])
    (OUT / 'metadata.json').write_text(json.dumps(meta, indent=2) + '\n')
    print(f'Results: {OUT}; isolated scratch: {TMP}', flush=True)
    meta['bpf_wakeups'] = start_wakeup_trace()
    (OUT / 'metadata.json').write_text(json.dumps(meta, indent=2) + '\n')
    print('Building production CLI binaries and test-only profiling launchers…', flush=True)
    for binary in ['devbox', 'devbox-hub']:
        run(['go', 'build', '-o', TMP / binary, './cmd/' + binary])
        run(['go', 'test', '-c', '-o', TMP / (binary + '-probe'), './cmd/' + binary])
    hub_port, dash_port = port(), port()
    hub_url, dash_url = f'http://127.0.0.1:{hub_port}', f'http://127.0.0.1:{dash_port}'
    hub = None
    viewers = []
    clients = []
    envs = [dict(os.environ, XDG_CONFIG_HOME=str(TMP / f'c{i}')) for i in range(3)]
    trees = [TMP / f'tree{i}' for i in range(3)]
    for tree in trees:
        tree.mkdir()
    worker = threading.Thread(target=sampler, daemon=True)
    worker.start()

    def hub_start(mode):
        nonlocal hub, viewers
        restart_clients = QUICK and any(p.poll() is None for p in clients)
        if restart_clients:
            for i, p in enumerate(clients):
                with LOCK:
                    ACTIVE.pop(f'client{i+1}', None)
                stop(p)
        for v in viewers:
            stop(v)
        viewers = []
        if hub:
            with LOCK:
                ACTIVE.pop('hub', None)
            stop(hub)
        env = dict(os.environ, PERF_RUNTIME_ADDR=f'127.0.0.1:{port()}')
        argv = [TMP / 'devbox-hub-probe', 'serve', '--data', TMP / 'hub', '--listen', f'127.0.0.1:{hub_port}']
        if mode != 'off':
            argv += ['--dashboard', '--dashboard-addr', f'127.0.0.1:{dash_port}']
        began = time.monotonic()
        hub = spawn(argv, 'hub-' + mode, env, True)
        wait_for(lambda: fetch(hub_url + '/readyz'), 'hub readiness', 30)
        ready = time.monotonic()-began
        with LOCK:
            ACTIVE['hub'] = hub
        if restart_clients:
            for i, env in enumerate(envs):
                penv = dict(env, PERF_RUNTIME_ADDR=f'127.0.0.1:{port()}')
                clients[i] = spawn([TMP / 'devbox-probe', 'start'], f'client{i+1}', penv, True)
                with LOCK:
                    ACTIVE[f'client{i+1}'] = clients[i]
        if any(p.poll() is None for p in clients):
            wait_for(lambda: fetch(f'http://127.0.0.1:{hub.probe}/debug/pprof/goroutine?debug=2').count(b'hub.(*Server).handleEvents(') >= 3, 'three reconnected client event streams', 120)
        for n in range(0 if mode == 'off' else int(mode)):
            viewers.append(spawn(['curl', '-fsSN', dash_url + '/api/events'], f'sse-{mode}-{n}'))
        return ready, sample(hub, True)

    clients = []
    hub_start('1')
    for i, env in enumerate(envs):
        (TMP / f'c{i}').mkdir()
        token = run([TMP / 'devbox-hub', 'token', '--data', TMP / 'hub']).strip()
        run([TMP / 'devbox', 'join', hub_url, token], env)
        if i == 0:
            (trees[0] / '.devignore').write_text('node_modules/\n.cache/\n')
            for j in range(99):
                (trees[0] / f'source-{j:03}.txt').write_text(f'export const item{j} = "initial";\n')
            run([TMP / 'devbox', 'publish', trees[0], 'budget'], env)
        run([TMP / 'devbox', 'mount', 'budget', trees[i]], env)
        penv = dict(env, PERF_RUNTIME_ADDR=f'127.0.0.1:{port()}')
        p = spawn([TMP / 'devbox-probe', 'start'], f'client{i+1}', penv, True)
        clients.append(p)
        with LOCK:
            ACTIVE[f'client{i+1}'] = p

    def converged():
        states = [json.loads(run([TMP / 'devbox', 'status', '--json'], e, 10)) for e in envs]
        if any(not s.get('mounts') for s in states):
            return False  # not converged yet
        mounts = [s['mounts'][0] for s in states]
        bases = [m.get('base_snapshot') for m in mounts]
        return all(s.get('live') for s in states) and all(m.get('last_sync_unix', 0) and not m.get('last_err') for m in mounts) and bases[0] and len(set(bases)) == 1

    def settle(expected=None, timeout=1800):
        # Require receiver content first; equal old snapshots alone are insufficient.
        if expected:
            path, size, digest = expected
            def received():
                for tree in trees:
                    p = tree / path
                    if not p.exists() or p.stat().st_size != size:
                        return False
                    if digest and hashlib.sha256(p.read_bytes()).hexdigest() != digest:
                        return False
                return True
            wait_for(received, 'receiver contents ' + path, timeout)
        wait_for(converged, 'matching live snapshots', timeout)
        time.sleep(1 if QUICK else 3)

    settle()
    for mode in ['1', 'off']:
        hub_start(mode)
        settle()
        measure('small-idle-dash' + mode, lambda: time.sleep(IDLE))
    hub_start('1')
    pool = concurrent.futures.ThreadPoolExecutor(max_workers=4)
    profiles = []

    def profile(name, p):
        seconds = 5 if QUICK else 30
        def capture():
            data = fetch(f'http://127.0.0.1:{p.probe}/debug/pprof/profile?seconds={seconds}', seconds + 10)
            (OUT / (name + '-cpu.pprof')).write_bytes(data)
        profiles.append(pool.submit(capture))

    def large():
        profile('hub-large', hub)
        profile('client-large', clients[0])
        profile('receiver-large', clients[1])
        for j in range(COUNT):
            # 2,500 source directories plus deliberately ignored nested deps.
            rel = Path('packages') / f'app{j//1000:02}' / 'src' / f'module{(j//20)%50:02}' / f'file{j:05}.ts'
            p = trees[0] / rel
            p.parent.mkdir(parents=True, exist_ok=True)
            block = (f'export const value{j} = "' + ('x' * 200) + '";\n').encode()
            p.write_bytes((block * (SIZE//len(block)+1))[:SIZE])
        for j in range(50 if QUICK else 500):
            p = trees[0] / 'packages' / f'app{j%50:02}' / 'node_modules' / f'dep{j:04}' / 'index.js'
            p.parent.mkdir(parents=True, exist_ok=True)
            p.write_bytes(b'ignored dependency\n' * 100)
        marker = trees[0] / 'large-ready.txt'
        marker.write_text('large tree complete\n')
        settle(('large-ready.txt', marker.stat().st_size, hashlib.sha256(marker.read_bytes()).hexdigest()))
        # A completion marker may arrive before the whole manifest. Check counts.
        wait_for(lambda: all(sum(1 for _ in t.glob('packages/**/file*.ts')) == COUNT for t in trees), 'all large-tree files')
        for p in profiles:
            p.result()
        for name, proc in [('hub-large', hub), ('client-large', clients[0]), ('receiver-large', clients[1])]:
            (OUT / (name + '-heap.pprof')).write_bytes(fetch(f'http://127.0.0.1:{proc.probe}/debug/pprof/heap'))
            (OUT / (name + '-allocs.pprof')).write_bytes(fetch(f'http://127.0.0.1:{proc.probe}/debug/pprof/allocs'))
    measure('large-initial-sync', large)
    for mode in ['1', 'off']:
        hub_start(mode)
        settle()
        measure('large-idle-dash' + mode, lambda: time.sleep(IDLE))
    for mode in ['off', '0', '1', '5']:
        hub_start(mode)
        settle()
        def burst():
            began = time.monotonic()
            for j in range(EDITS):
                target = began + BURST*j/EDITS
                time.sleep(max(0, target-time.monotonic()))
                p = trees[0] / f'source-{j%99:03}.txt'
                p.write_text(f'export const item{j%99} = "edit {j:05} mode {mode}";\n')
            marker = trees[0] / 'burst-ready.txt'
            marker.write_text('completed mode ' + mode + '\n')
            settle(('burst-ready.txt', marker.stat().st_size, hashlib.sha256(marker.read_bytes()).hexdigest()))
        measure('burst-dash' + mode, burst)
    hub_start('1')
    settle()
    def bulk():
        profile('hub-bulk', hub)
        profile('client-bulk', clients[0])
        profile('receiver-bulk', clients[1])
        # Incompressible unique blocks avoid a misleading repeated-zero/dedup test.
        with open(trees[0] / 'bulk.bin', 'wb') as f:
            remaining = BULK
            while remaining:
                n = min(1024**2, remaining)
                f.write(os.urandom(n))
                remaining -= n
        with open(trees[0] / 'bulk.bin', 'rb') as source:
            expected = hashlib.file_digest(source, 'sha256').hexdigest()
        # Stream hash (avoid observer allocating 2 GiB).
        def received():
            # A fixed control-message size rejection cannot heal on retry. Save
            # its measured cost and continue to restart/benchmark deliverables.
            for env in envs:
                state = json.loads(run([TMP / 'devbox', 'status', '--json'], env, 10))
                for mount in state.get('mounts', []):
                    error = mount.get('last_err', '')
                    if '413' in error or 'request body too large' in error:
                        raise ScenarioFailure('bulk rejected: ' + error)
            for t in trees:
                p = t / 'bulk.bin'
                if not p.exists() or p.stat().st_size != BULK:
                    return False
                with open(p, 'rb') as f:
                    if hashlib.file_digest(f, 'sha256').hexdigest() != expected:
                        return False
            return True
        failure = None
        try:
            wait_for(received, 'bulk checksums', 1800)
            settle()
        except ScenarioFailure as e:
            failure = e
        for p in profiles:
            p.result()
        for name, proc in [('hub-bulk', hub), ('client-bulk', clients[0]), ('receiver-bulk', clients[1])]:
            for typ in ['heap', 'allocs']:
                (OUT / (name + '-' + typ + '.pprof')).write_bytes(fetch(f'http://127.0.0.1:{proc.probe}/debug/pprof/{typ}'))
        if failure:
            raise failure
    measure('bulk-dash1', bulk)
    # Stop clients to isolate startup cost from reconnect and queued work.
    for i, p in enumerate(clients):
        with LOCK:
            ACTIVE.pop(f'client{i+1}', None)
        stop(p)
    for mode in ['off', '1']:
        ready, first = hub_start(mode)
        measure('restart-dash' + mode, lambda: time.sleep(2))
        (OUT / ('restart-' + mode + '.json')).write_text(json.dumps(dict(ready_seconds=ready, ready_sample=first, final_sample=sample(hub, True)), indent=2))
    pool.shutdown()
    STOP.set()
    worker.join(10)
    print('Running watcher and paired blob benchmarks…', flush=True)
    (OUT / 'watch-bench.txt').write_text(run(['go', 'test', './internal/watch', '-run', '^$', '-bench', '^BenchmarkWatchBudget$', '-benchmem', '-benchtime=1x', '-count=3'], dict(os.environ, PERF_WATCH_ROOT=str(trees[0]))))
    result = run(['go', 'test', './internal/hub', '-run', '^$', '-bench', '^BenchmarkBlobBudget$', '-benchmem', '-benchtime=' + ('100ms' if QUICK else '1s'), '-count=' + ('1' if QUICK else '5')])
    (OUT / 'blob-bench.txt').write_text(result)
    for p in OUT.glob('*.pprof'):
        typ = 'alloc_space' if '-allocs' in p.name else 'inuse_space' if '-heap' in p.name else 'cpu'
        (OUT / (p.name + '.txt')).write_text(run(['go', 'tool', 'pprof', '-top', '-sample_index=' + typ, '-nodecount=20', p]))
    outcome = 'unverified' if any(row.get('error') for row in ROWS) else 'verified'
    print(f'Completed; evidence: {OUT}\nOptions: [1 default] inspect results.json and profiles; [2] rerun without --quick for full measurements; [Ctrl-C] exit.\n{outcome}', flush=True)
    return 0 if outcome == 'verified' else 2


if __name__ == '__main__':
    def interrupted(signum, frame):
        raise KeyboardInterrupt()
    signal.signal(signal.SIGTERM, interrupted)
    try:
        code = main()
    except (Exception, KeyboardInterrupt) as e:
        print(f'Measurement stopped: {e}\nEvidence retained: {OUT}\nOptions: [1 default] inspect logs and rerun; [2] use --quick; [Ctrl-C] exit.\nblocked', flush=True)
        raise SystemExit(130 if isinstance(e, KeyboardInterrupt) else 1)
    finally:
        cleanup()
    raise SystemExit(code)
