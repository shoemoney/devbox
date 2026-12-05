#!/usr/bin/env python3
"""Mirror verified Forgejo release payloads to GitHub; preserve versioned tags.

Push source main/version tags to both hosts first. Requires authenticated gh.
The source origin must push to both hosts; only the moving latest tag is replaced.
"""
import argparse
from concurrent.futures import ThreadPoolExecutor
import hashlib
import json
from pathlib import Path
import re
import subprocess
from urllib.request import Request, urlopen


def run(args, **kwargs):
    return subprocess.check_output(args, text=True, **kwargs).strip()


def api(path, method='GET', body=None):
    cmd = ['gh', 'api', path, '--method', method]
    if body is not None:
        cmd += ['--input', '-']
    result = run(cmd, input=json.dumps(body) if body is not None else None)
    return json.loads(result) if result else None


def fetch(url):
    with urlopen(Request(url, headers={'User-Agent': 'devbox-release-sync'}), timeout=120) as response:
        return response.read()


def digest(path):
    with path.open('rb') as stream:
        return hashlib.file_digest(stream, 'sha256').hexdigest()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--repo', default='shoemoney/devbox')
    parser.add_argument('--source', default='https://git.shoemoney.ai/api/v1/repos/shoemoney/devbox-dist')
    parser.add_argument('--cache', type=Path, default=Path('/var/tmp/devbox-release-sync'))
    parser.add_argument('--tag', action='append', help='only mirror this tag (repeatable)')
    args = parser.parse_args()
    root = f'repos/{args.repo}'
    releases = json.loads(fetch(args.source + '/releases?limit=100'))
    newest = max((r['tag_name'] for r in releases if re.fullmatch(r'v\d+\.\d+\.\d+', r['tag_name']) and not r['draft']), key=lambda t: tuple(map(int, t[1:].split('.'))))
    destination = {r['tag_name']: r for r in api(root + '/releases?per_page=100')}
    releases = [r for r in releases if not r['draft'] and (not args.tag or r['tag_name'] in args.tag)]
    # Publish the current stable version before replacing moving latest.
    if len(releases) > 1 and releases[0]['tag_name'] == 'latest':
        releases[0], releases[1] = releases[1], releases[0]
    results = []
    for source in releases:
        tag = source['tag_name']
        assert re.fullmatch(r'latest|v\d+\.\d+\.\d+', tag), tag
        assets = {a['name']: a for a in source['assets']}
        assert all(Path(name).name == name and re.fullmatch(r'[\w.\-]+', name) for name in assets)
        manifest = fetch(assets['SHA256SUMS']['browser_download_url'])
        hashes = {line.split(maxsplit=1)[1].strip().lstrip('*'): line.split()[0]
                  for line in manifest.decode().splitlines() if line.strip()}
        assert set(hashes) == set(assets) - {'SHA256SUMS'}, f'{tag}: incomplete checksum manifest'
        hashes['SHA256SUMS'] = hashlib.sha256(manifest).hexdigest()
        existing = destination.get(tag)

        def verified(release):
            found = {a['name']: a for a in release['assets']}
            if set(found) != set(assets):
                return False
            for name, asset in found.items():
                sha = asset.get('digest')
                if sha is None:
                    sha = 'sha256:' + hashlib.sha256(fetch(asset['browser_download_url'])).hexdigest()
                if sha != 'sha256:' + hashes[name] or asset['size'] != assets[name]['size']:
                    return False
            return True

        if existing and not existing['draft'] and verified(existing):
            print(f'{tag}: existing {len(assets)} payloads verified', flush=True)
            results.append({'tag': tag, 'assets': len(assets), 'verified': True})
            continue
        if existing and not existing['draft'] and tag != 'latest':
            raise RuntimeError(f'{tag}: existing immutable release differs; no assets changed')
        cache = args.cache / tag
        cache.mkdir(parents=True, exist_ok=True)

        def download(name):
            path = cache / name
            if not path.exists() or digest(path) != hashes[name]:
                temporary = path.with_name(path.name + '.part')
                with urlopen(assets[name]['browser_download_url'], timeout=120) as response, temporary.open('wb') as out:
                    while chunk := response.read(1024 * 1024):
                        out.write(chunk)
                assert digest(temporary) == hashes[name], f'{tag}/{name}: downloaded checksum differs'
                temporary.replace(path)
            return path

        with ThreadPoolExecutor(max_workers=3) as pool:
            paths = list(pool.map(download, assets))
        if tag == 'latest':
            match = re.search(r'built from source\s+`([0-9a-f]{40})`', source['body'], re.I)
            assert match, 'latest release lacks source provenance'
            commit = match.group(1)
            staging = 'latest-sync-' + commit[:12]
            draft = destination.get(staging)
        else:
            staging = tag
            draft = existing
            # The authoritative annotated source tag must already be mirrored.
            api(root + '/git/ref/tags/' + tag)
            commit = run(['git', 'rev-parse', tag + '^{}'])
        if not draft:
            draft = api(root + '/releases', 'POST', {'tag_name': staging, 'target_commitish': commit,
                        'name': source['name'], 'body': source['body'], 'draft': True,
                        'prerelease': tag == 'latest' or source.get('prerelease', False)})
        assert draft['draft'], 'staging release unexpectedly published'
        present = {a['name']: a for a in draft['assets']}

        def upload(path):
            if path.name in present:
                assert present[path.name].get('digest') == 'sha256:' + hashes[path.name], 'staged asset differs'
                return
            run(['gh', 'release', 'upload', staging, str(path), '--repo', args.repo])

        with ThreadPoolExecutor(max_workers=3) as pool:
            list(pool.map(upload, paths))
        refreshed = api(root + '/releases/' + str(draft['id']))
        assert verified(refreshed), f'{tag}: uploaded payload verification failed; draft preserved'
        if tag == 'latest':
            if existing:
                api(root + '/releases/' + str(existing['id']), 'DELETE')
            run(['git', 'tag', '-f', 'latest', commit])
            run(['git', 'push', 'origin', '+refs/tags/latest'])
        published = api(root + '/releases/' + str(draft['id']), 'PATCH', {'tag_name': tag, 'draft': False, 'make_latest': 'true' if tag == newest else 'false'})
        assert not published['draft'] and verified(published)
        print(f'{tag}: published {len(assets)} verified payloads', flush=True)
        results.append({'tag': tag, 'assets': len(assets), 'verified': True})
    args.cache.mkdir(parents=True, exist_ok=True)
    (args.cache / 'summary.json').write_text(json.dumps(results, indent=2) + '\n')
    print('Verified all selected releases. Next: inspect summary (recommended), select a tag to recheck, or exit.', flush=True)


if __name__ == '__main__':
    main()
