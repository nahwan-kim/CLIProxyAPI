#!/usr/bin/env python3
"""Lab-only release worker. Never change the shared checkout or push a branch."""
import argparse
import datetime
import fcntl
import hashlib
import http.client
import json
import os
from pathlib import Path
import plistlib
import re
import shlex
import shutil
import signal
import socket
import subprocess as sp
import tempfile
import time

HOME = Path.home()
BIN = HOME / '.local/bin'
ROOT = HOME / '.local/share/9ooniq/cliproxyapi'
STATE = ROOT / 'auto-deploy'
PLIST = HOME / 'Library/LaunchAgents/com.9ooniq.cliproxyapi.plist'
CONFIG = Path('/opt/homebrew/etc/cliproxyapi.conf')
REPO = HOME / 'projects/9ooniq-lab/cliproxyapi'
UPSTREAM = 'router-for-me/CLIProxyAPI'
PENDING = STATE / 'pending.json'
MODELS = ('claude-opus-5-5', 'gpt-6.3-astra')


def require(condition, reason):
    if not condition:
        raise RuntimeError(reason)


def run(*args, cwd=None, data=None, timeout=120):
    # Never include stderr, request bodies or credential values in diagnostics.
    return sp.run(args, cwd=cwd, input=data, stdout=sp.PIPE, stderr=sp.PIPE,
                  timeout=timeout, check=True).stdout.strip()


def atomic(path, data, mode=0o600):
    f = tempfile.NamedTemporaryFile(dir=path.parent, delete=False)
    try:
        with f:
            f.write(data)
            f.flush()
            os.fsync(f.fileno())
        os.chmod(f.name, mode)
        os.replace(f.name, path)
    finally:
        Path(f.name).unlink(missing_ok=True)


def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def version(tag):
    require(re.fullmatch(r'v[0-9]+\.[0-9]+\.[0-9]+', tag), 'unexpected tag')
    return tuple(map(int, tag[1:].split('.')))


def latest():
    release = json.loads(run('curl', '-fsS', '--max-time', '30',
                             f'https://api.github.com/repos/{UPSTREAM}/releases/latest'))
    require(not release['draft'] and not release['prerelease'], 'not stable')
    tag = release['tag_name']
    version(tag)
    return tag


def credentials():
    # Match the named owner key, never an entry selected by list position.
    values = [shlex.split(line.split('=', 1)[1]) for line in
              (HOME / '.config/9ooniq/proxy.env').read_text().splitlines()
              if line.partition('=')[0].strip() in ('export LAB_PROXY_KEY', 'LAB_PROXY_KEY')]
    require(len(values) == 1 and len(values[0]) == 1, 'owner key unavailable')
    key = values[0][0]
    run('/usr/bin/ruby', '-ryaml', '-e', '''
        c = YAML.safe_load(File.read(ARGV.fetch(0))); k = STDIN.read
        server, access, oauth = %w[server access oauth].map { |section| c[section] || {} }
        abort unless [server, access, oauth].all? { |section| section.is_a?(Hash) }
        abort unless server.fetch('host',c['host'])=='127.0.0.1' && server.fetch('port',c['port'])==8317
        keys = access.fetch('api-keys', c['api-keys'])
        abort unless keys.is_a?(Array) && keys.include?(k)
        dir = oauth.fetch('auth-dir', c['auth-dir'])
        abort unless dir.is_a?(String) && File.expand_path(dir)==File.expand_path('~/.cli-proxy-api/auths')
        policy = c.fetch('provider-allowed-api-keys').transform_keys { |p| p.downcase.strip }
        abort unless policy.fetch('claude').include?(k) && policy.fetch('codex',[k]).include?(k)
    ''', CONFIG, data=key.encode())
    return key


def request(port, path, key=None, payload=None):
    connection = http.client.HTTPConnection('127.0.0.1', port, timeout=60)
    headers = {'Content-Type': 'application/json'}
    if key:
        headers['Authorization'] = 'Bearer ' + key
    try:
        connection.request('POST' if payload else 'GET', path,
                           json.dumps(payload) if payload else None, headers)
        response = connection.getresponse()
        return response.status, response.read()
    finally:
        connection.close()


def listener(port, binary, child=None):
    deadline = time.monotonic() + 30
    while True:
        require(child is None or child.poll() is None, 'candidate exited')
        try:
            result = run('/usr/sbin/lsof', '-nP', f'-iTCP:{port}', '-sTCP:LISTEN', '-Fp')
            break
        except sp.CalledProcessError:
            require(time.monotonic() < deadline, 'listener timeout')
            time.sleep(0.5)
    pids = [item[1:] for item in result.splitlines() if item.startswith(b'p')]
    require(len(pids) == 1 and pids[0].isdigit(), 'ambiguous listener')
    require(child is None or int(pids[0]) == child.pid, 'wrong child')
    require(b'n' + os.fsencode(binary.resolve()) in run('/usr/sbin/lsof', '-p', pids[0].decode(),
                                                      '-Fn').splitlines(), 'wrong listener binary')


def smoke(port, key, child=None):
    deadline = time.monotonic() + 45
    while True:
        require(child is None or child.poll() is None, 'candidate exited')
        try:
            status, body = request(port, '/v1/models', key)
            if status == 200 and set(MODELS) <= {m['id'] for m in json.loads(body)['data']}:
                break
        except ConnectionRefusedError:
            pass
        require(time.monotonic() < deadline, 'model registration timeout')
        time.sleep(0.5)
    require(request(port, '/v1/models')[0] == 401, 'authentication check')
    for model in MODELS:
        status, body = request(port, '/v1/responses', key, {
            'model': model, 'input': 'Reply only with OK.', 'stream': True,
            'reasoning': {'effort': 'high'}})
        events = [json.loads(line[5:]) for line in body.splitlines()
                  if line.startswith(b'data:') and line[5:].strip().startswith(b'{')]
        require(status == 200 and any(e.get('type') == 'response.completed' for e in events)
                and any(e.get('type') == 'response.output_text.delta' and e.get('delta') for e in events),
                f'{model} HTTP {status}')
        print(port, model, 'stream completed', flush=True)


def candidate(binary, work, key):
    with socket.socket() as sock:
        sock.bind(('127.0.0.1', 18317))
    conf = work / 'candidate.conf'
    # No production stores, refresh tokens, unrelated providers or management credentials.
    auth = work / 'auths'
    auth.mkdir()
    for path in (HOME / '.cli-proxy-api/auths').glob('*.json'):
        if path.is_symlink() or not path.is_file():
            continue
        try:
            item = json.loads(path.read_bytes())
        except (json.JSONDecodeError, UnicodeDecodeError):
            continue
        if not isinstance(item, dict) or item.get('type') not in ('claude', 'codex') or item.get('disabled'):
            continue
        fields = ('type', 'access_token', 'expired', 'account_id', 'email', 'last_refresh',
                  'plan_type', 'claude_device_ids', 'account_uuid', 'organization_uuid',
                  'organization_name', 'organization_type', 'rate_limit_tier', 'excluded_models',
                  'proxy_url', 'priority', 'model_priority', 'skip_account_profile',
                  'is_setup_token', 'auth_kind', 'scopes', 'scope')
        atomic(auth / path.name, json.dumps({k: item[k] for k in fields if k in item}).encode())
    atomic(conf, json.dumps({
        'host': '127.0.0.1', 'port': 18317, 'auth-dir': str(auth), 'api-keys': [key],
        'kv-store': {'disabled': True}, 'logging-to-file': False, 'save-cooldown-status': False,
        'discovery': {'enabled': False}, 'pprof': {'enable': False},
        'remote-management': {'disable-control-panel': True, 'disable-auto-update-panel': True},
    }).encode())
    try:
        with sp.Popen([binary, '-config', conf, '-local-model'], cwd=work,
                      env={'PATH': os.environ['PATH'], 'HOME': str(work)},
                      stdout=sp.DEVNULL, stderr=sp.DEVNULL) as child:
            try:
                listener(18317, binary, child)
                smoke(18317, key, child)
            finally:
                child.terminate()
                try:
                    child.wait(20)
                except sp.TimeoutExpired:
                    child.kill()
    finally:
        conf.unlink(missing_ok=True)
        shutil.rmtree(auth)


def review_diff(src, prior, upstream, old_tree, tree):
    # Review only files the fork changes; the rest of a release relies on tests and live checks.
    # Use merged trees: the recorded fork commit falls behind upstream after an automatic deploy.
    # Compare before and after the merge so a file upstream renamed or dropped is still included.
    paths = set()
    for before, after in ((prior, old_tree), (upstream, tree)):
        paths.update(run('git', 'diff', '--name-only', '--no-renames', '-z', before, after,
                         cwd=src).decode().split('\0'))
    paths.discard('')
    require(paths, 'fork has no changes')
    return run('git', '--literal-pathspecs', 'diff', '--no-ext-diff', '--no-textconv', '--binary',
               old_tree, tree, '--', *sorted(paths), cwd=src)


def prepare(work, current, tag, verify):
    src = work / 'source'
    run('git', 'clone', '--quiet', '--no-checkout', '--no-local', '--single-branch',
        '--branch', '9ooniq/production', REPO, src)

    def git(*args):
        return run('git', *args, cwd=src).decode()

    head = git('rev-parse', 'HEAD')
    # Keep the deployed tree reproducible across updates to this worker itself.
    fork = current['source']
    require(re.fullmatch(r'[0-9a-f]{40}', fork), 'invalid source revision')
    git('merge-base', '--is-ancestor', fork, head)
    require(not git('diff', '--name-only', fork, head, '--', '.',
                    ':(exclude,literal)scripts/auto-deploy-macos.py'),
            'fork changed since deployment')
    remote = git('ls-remote', 'https://github.com/nahwan-kim/CLIProxyAPI.git',
                 'refs/heads/9ooniq/production').split()[0]
    require(remote == head, 'fork not synchronized')
    git('switch', '--detach', fork)
    base = current['gateway_base']
    git('fetch', '--no-tags', f'https://github.com/{UPSTREAM}.git',
        *[f'refs/tags/{t}:refs/tags/{t}' for t in sorted({base, tag})])
    upstream = git('rev-parse', tag + '^{commit}')
    prior = git('rev-parse', base + '^{commit}')
    if 'upstream' in current:
        require(prior == current['upstream'], 'upstream tag moved')
    else:
        git('merge-base', '--is-ancestor', prior, fork)
    git('merge-base', '--is-ancestor', prior, upstream)
    old_tree = git('merge-tree', '--write-tree', fork, prior)
    require(old_tree == current.get('tree', git('rev-parse', 'HEAD^{tree}')), 'baseline mismatch')
    git('-c', 'core.hooksPath=/dev/null', 'merge', '--no-commit', '--no-ff', upstream)
    tree = git('write-tree')
    require(not git('ls-files', '-u'), 'merge conflict')
    print('merge verified', tree, flush=True)
    def verify_source():
        require(not git('diff', '--name-only', tree) and not git('ls-files', '--others'),
                'unexpected source changes')

    review = 'rehearsal'
    if not verify:
        diff = review_diff(src, prior, upstream, old_tree, tree)
        require(b'GIT binary patch' not in diff, 'binary changes need manual review')
        require(len(diff) <= 200000, 'manual review required')
        print('review bytes', len(diff), flush=True)
        review = 'no upstream change in fork files'
        if diff:
            verdict = run(BIN / 'agy-review', src, cwd=src, data=diff, timeout=1800)
            require(verdict.splitlines()[-1:] == [b'VERDICT: approve'], 'review not approved')
            review = 'approved (fork files only)'
    verify_source()
    run('go', 'test', '-mod=readonly', '-count=1', './sdk/cliproxy/auth',
        './internal/util', './internal/runtime/executor', './internal/thinking',
        './sdk/api/handlers', './internal/config', '-run',
        'ProviderAllowedAPIKeys|Priority|SessionAffinity|SessionBinding|InPlaceByteWritesAreReviewed|ClaudeCode|Claude.*Profile|Claude.*Header|StrictLevels|HandlerPluginExecutorPublishesUsage.*Claude',
        cwd=src, timeout=600)
    name = tag[1:] + '-9ooniq.1'
    binary = work / 'cli-proxy-api'
    date = datetime.datetime.now(datetime.timezone.utc).strftime('%FT%TZ')
    flags = f'-s -w -X main.Version={name} -X main.Commit={tree[:12]} -X main.BuildDate={date}'
    run('go', 'build', '-mod=readonly', '-trimpath', '-ldflags', flags, '-o', binary,
        './cmd/server', cwd=src, timeout=600)
    verify_source()
    return binary, dict(gateway_version=name, gateway_base=tag, source=fork, upstream=upstream,
                        tree=tree, binary_sha256=digest(binary), config_change=False,
                        toolchain=run('go', 'version').decode(), review=review,
                        tests='focused Go tests; authenticated Opus and GPT streams',
                        production='127.0.0.1:8317', rollback='pre-upgrade/' + PLIST.name)


def notify(event, message):
    marker = STATE / (event + '.sent')
    if marker.exists():
        (STATE / (event + '.msg')).unlink(missing_ok=True)
        return
    atomic(STATE / (event + '.msg'), message.encode())
    run(BIN / 'bot-run', '새별', '--id', 'proxy-' + event, '-',
        data=('나환님께 아래 프록시 배포 결과만 알려줘. 추가 작업은 하지 마.\n' + message).encode())
    atomic(marker, b'ok')
    (STATE / (event + '.msg')).unlink(missing_ok=True)


def recover():
    previous = {sig: signal.signal(sig, signal.SIG_IGN) for sig in (signal.SIGTERM, signal.SIGINT)}
    try:
        restore_service()
    finally:
        for sig, handler in previous.items():
            signal.signal(sig, handler)


def restore_service():
    item = json.loads(PENDING.read_bytes())
    release = Path(item['release'])
    backup = release / 'pre-upgrade' / PLIST.name
    require(digest(PLIST) in (item['next'], digest(backup)), 'manual change during deployment')
    atomic(PLIST, backup.read_bytes(), backup.stat().st_mode & 0o777)
    run(BIN / 'cliproxyapi-restart', timeout=240)
    listener(8317, Path(plistlib.loads(backup.read_bytes())['ProgramArguments'][0]))
    require(request(8317, '/v1/models')[0] == 401, 'rollback health')
    PENDING.unlink()


def deploy(binary, info, original, key):
    release = ROOT / 'releases' / info['gateway_version']
    require(PLIST.read_bytes() == original, 'service changed')
    staging = binary.parent / 'staged'
    backup = staging / 'pre-upgrade'
    backup.mkdir(parents=True)
    shutil.copy2(PLIST, backup / PLIST.name)
    service = plistlib.loads(original)
    target = release / binary.name
    shutil.copy2(binary, staging / binary.name)
    require(digest(staging / binary.name) == info['binary_sha256'], 'copy mismatch')
    service['ProgramArguments'][0] = str(target)
    next_file = staging / (PLIST.name + '.next')
    atomic(next_file, plistlib.dumps(service))
    run('plutil', '-lint', next_file)
    atomic(staging / 'manifest.json', json.dumps(info, indent=2).encode())
    require(not release.exists() and PLIST.read_bytes() == original, 'release or service changed')
    staging.rename(release)
    next_file = release / next_file.name
    atomic(PENDING, json.dumps(dict(release=str(release), next=digest(next_file))).encode())
    try:
        atomic(PLIST, next_file.read_bytes(), PLIST.stat().st_mode & 0o777)
        run(BIN / 'cliproxyapi-restart', timeout=240)
        listener(8317, target)
        smoke(8317, key)
        PENDING.unlink()
    except BaseException:
        recover()
        raise


def update(verify):
    if PENDING.exists():
        require(not verify, 'pending recovery')
        recover()
        notify('recovered-' + str(int(time.time())), '중단된 프록시 배포를 이전 버전으로 복구했습니다.')
        return
    if not verify:
        for msg in STATE.glob('*.msg'):
            notify(msg.stem, msg.read_text())
    original = PLIST.read_bytes()
    args = plistlib.loads(original)['ProgramArguments']
    active = Path(args[0])
    require(args[1:] == ['-config', str(CONFIG)] and active.parent.parent == ROOT / 'releases',
            'unexpected service configuration')
    current = json.loads((active.parent / 'manifest.json').read_bytes())
    base = current['gateway_base']
    tag = base if verify else latest()
    print('installed', base, 'target', tag, flush=True)
    if not verify and version(tag) <= version(base):
        return
    if version(tag)[0] != version(base)[0]:
        notify(tag + '-major', f'CLIProxyAPI {tag}는 주 버전 변경이라 수동 검토가 필요합니다.')
        return
    attempt = STATE / (tag + '.attempt')
    if not verify and attempt.exists():
        if not (STATE / (tag + '-failed.sent')).exists():
            notify(tag + '-failed', f'CLIProxyAPI {tag} 자동 배포가 중단돼 수동 확인이 필요합니다.')
        return
    stage = '배포 전 확인'
    try:
        if not verify:
            atomic(attempt, b'started')
        require(digest(active) == current['binary_sha256'], 'production digest')
        listener(8317, active)
        key = credentials()
        config_hash = digest(CONFIG)
        with tempfile.TemporaryDirectory(dir=STATE) as temp:
            work = Path(temp)
            stage = '격리 병합·검토·빌드'
            binary, info = prepare(work, current, tag, verify)
            stage = '후보 서버 검증'
            candidate(binary, work, key)
            if verify:
                print('rehearsal complete; production unchanged')
                return
            require(config_hash == digest(CONFIG) and latest() == tag, 'changed during checks')
            stage = '운영 전환·검증'
            deploy(binary, info, original, key)
    except (Exception, SystemExit, KeyboardInterrupt) as exc:
        detail = type(exc).__name__
        if isinstance(exc, sp.CalledProcessError):
            detail = Path(exc.cmd[0]).name + ' exit ' + str(exc.returncode)
            if exc.cmd[0] == 'git' and 'merge' in exc.cmd:
                detail = 'Git 병합 실패'
        elif isinstance(exc, RuntimeError):
            detail = str(exc)
        if not verify:
            state = '복구 확인 필요' if PENDING.exists() else '기존 버전 유지'
            event = tag + ('-recovery-needed' if PENDING.exists() else '-failed')
            notify(event, f'CLIProxyAPI {tag} 자동 배포 중단: {stage} ({detail}). {state}.')
        raise
    notify(tag + '-success', f'CLIProxyAPI {base} → {tag} 자동 배포 완료. 운영 Opus와 GPT 응답을 확인했습니다.')


def terminate(signum, frame):
    raise SystemExit(128 + signum)


if __name__ == '__main__':
    signal.signal(signal.SIGTERM, terminate)
    os.environ['GOWORK'] = 'off'
    parser = argparse.ArgumentParser()
    parser.add_argument('--verify', action='store_true', help='rebuild the installed release without switching')
    options = parser.parse_args()
    os.umask(0o077)
    STATE.mkdir(exist_ok=True)
    with (STATE / 'lock').open('a') as lock:
        try:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            print('Deployment already running')
            raise SystemExit(0)
        try:
            update(options.verify)
        except Exception as error:
            print('Deployment stopped:', type(error).__name__, flush=True)
            if isinstance(error, sp.CalledProcessError):
                print('command:', Path(error.cmd[0]).name, 'exit:', error.returncode)
            if isinstance(error, RuntimeError):
                print(str(error))
            raise SystemExit(1)
