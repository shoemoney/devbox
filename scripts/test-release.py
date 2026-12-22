#!/usr/bin/env python3
"""Exercise publication against a local Forgejo stub, without building or publishing."""
import hashlib
import http.server
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import threading
import textwrap
import unittest

SCRIPT = Path(__file__).with_name('release.sh').resolve()


class ReleaseTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        (self.root / 'scripts').mkdir()
        shutil.copy(SCRIPT, self.root / 'scripts/release.sh')
        for name in ('install.sh', 'install.ps1'):
            (self.root / name).write_text('installer\n')
        for args in (['init', '-q'], ['add', '.'], ['-c', 'user.name=Test', '-c', 'user.email=test@example.invalid', '-c', 'commit.gpgsign=false', 'commit', '-qm', 'fixture']):
            subprocess.run(['git', *args], cwd=self.root, check=True, capture_output=True)
        self.sha = subprocess.check_output(['git', 'rev-parse', 'HEAD'], cwd=self.root, text=True).strip()
        dist = self.root / 'dist'
        dist.mkdir()
        lines = []
        for binary in ('devbox', 'devbox-hub', 'devbox-mcpd-plugin'):
            for target in ('linux_amd64', 'linux_arm64', 'linux_arm', 'darwin_arm64', 'darwin_amd64', 'windows_amd64.exe'):
                name = f'{binary}_v2.3.0_{target}'
                data = name.encode()
                (dist / name).write_bytes(data)
                lines.append(f'{hashlib.sha256(data).hexdigest()}  {name}\n')
        (dist / 'SHA256SUMS').write_text(''.join(lines))
        (dist / 'BUILD_INFO').write_text(f'{self.sha}\nv2.3.0\n')
        self.calls = []
        self.assets = []
        self.existing = False
        self.fail_upload = False
        self.lookup_code = None
        fixture = self

        class Handler(http.server.BaseHTTPRequestHandler):
            def log_message(self, *_):
                pass

            def handle_request(self):
                body = self.rfile.read(int(self.headers.get('Content-Length', 0)))
                fixture.calls.append((self.command, self.path, body))
                code, result = 200, {}
                if '/releases/tags/' in self.path:
                    code = fixture.lookup_code or (200 if fixture.existing else 404)
                    result = {'id': 7}
                elif '/assets?' in self.path:
                    code = 400 if fixture.fail_upload else 200
                    if not fixture.fail_upload:
                        fixture.assets.append(self.path.split('name=')[1])
                elif self.command == 'POST':
                    result = {'id': 8}
                elif self.command == 'GET':
                    result = {'assets': fixture.assets}
                self.send_response(code)
                self.send_header('Content-Type', 'application/json')
                self.end_headers()
                self.wfile.write(json.dumps(result).encode())

            do_GET = do_POST = do_PATCH = do_DELETE = handle_request

        self.server = http.server.ThreadingHTTPServer(('127.0.0.1', 0), Handler)
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        self.thread.start()
        self.addCleanup(self.server.server_close)
        self.addCleanup(self.server.shutdown)

    def run_release(self, tag):
        env = dict(os.environ, FORGEJO_TOKEN='fixture', DEVBOX_SKIP_BUILD='1',
                   FORGEJO_API=f'http://127.0.0.1:{self.server.server_port}')
        return subprocess.run(['bash', 'scripts/release.sh', tag], cwd=self.root,
                              env=env, capture_output=True, text=True, timeout=20)

    def test_complete_versioned_release(self):
        result = self.run_release('v2.3.0')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(len(self.assets), 22)
        self.assertIn('VERSION', self.assets)
        self.assertEqual((self.root / 'dist/release-assets/VERSION').read_text(), 'v2.3.0\n')
        self.assertIn('  VERSION\n', (self.root / 'dist/release-assets/SHA256SUMS').read_text())
        self.assertIn('devbox-hub_windows_amd64.exe', self.assets)
        self.assertIn('devbox-mcpd-plugin_windows_amd64.exe', self.assets)
        self.assertIn('install.ps1', self.assets)
        creates = [json.loads(body) for method, _, body in self.calls if method == 'POST' and body.startswith(b'{')]
        self.assertTrue(creates[0]['draft'])
        self.assertEqual(self.calls[-1][0], 'PATCH')
        self.assertFalse(json.loads(self.calls[-1][2])['draft'])
        stage = self.root / 'dist/release-assets'
        for line in (stage / 'SHA256SUMS').read_text().splitlines():
            digest, name = line.split()
            self.assertEqual(hashlib.sha256((stage / name).read_bytes()).hexdigest(), digest)
        self.assertEqual(len((stage / 'SHA256SUMS').read_text().splitlines()), 21)

    def test_github_asset_rename_and_checksums(self):
        workflow = SCRIPT.parents[1] / '.github/workflows/release.yml'
        text = workflow.read_text()
        shell = text.split('      - name: De-version asset names (match install.sh)\n        run: |\n', 1)[1].split('      - name: Publish GitHub release', 1)[0]
        result = subprocess.run(['bash', '-euc', textwrap.dedent(shell)], cwd=self.root,
                                capture_output=True, text=True, timeout=10)
        self.assertEqual(result.returncode, 0, result.stderr)
        dist = self.root / 'dist'
        checksums = (dist / 'SHA256SUMS').read_text().splitlines()
        self.assertEqual(len(checksums), 21)
        self.assertEqual((dist / 'VERSION').read_text(), 'v2.3.0\n')
        self.assertIn('dist/VERSION', text.split('gh release create', 1)[1])
        self.assertIn('devbox-mcpd-plugin_windows_amd64.exe', {line.split()[1] for line in checksums})
        for line in checksums:
            digest, name = line.split()
            self.assertEqual(hashlib.sha256((dist / name).read_bytes()).hexdigest(), digest)
        # BUILD_INFO is provenance only and is deliberately excluded from upload.
        self.assertIn('dist/devbox-mcpd-plugin_*', text.split('gh release create', 1)[1])

    def test_latest_keeps_old_release_until_uploads_complete(self):
        self.existing = True
        result = self.run_release('latest')
        self.assertEqual(result.returncode, 0, result.stderr)
        methods = [method for method, _, _ in self.calls]
        delete_index = methods.index('DELETE')
        self.assertGreater(delete_index, max(i for i, (_, path, _) in enumerate(self.calls) if '/assets?' in path))
        self.assertTrue(any(method == 'DELETE' and path.endswith('/tags/latest') for method, path, _ in self.calls))
        self.assertEqual(json.loads(self.calls[-1][2])['tag_name'], 'latest')

    def test_upload_failure_keeps_existing_latest(self):
        self.existing = self.fail_upload = True
        result = self.run_release('latest')
        self.assertNotEqual(result.returncode, 0)
        self.assertFalse(any(method in ('DELETE', 'PATCH') for method, _, _ in self.calls))

    def test_existing_version_is_immutable(self):
        self.existing = True
        self.assertNotEqual(self.run_release('v2.3.0').returncode, 0)
        self.assertEqual([method for method, _, _ in self.calls], ['GET'])

    def test_checked_in_release_notes_are_published(self):
        notes = self.root / 'docs/releases'
        notes.mkdir(parents=True)
        (notes / 'v2.3.0.md').write_text('# Custom release\n\n![Screenshot](https://example.com/demo.png)\n')
        result = self.run_release('v2.3.0')
        self.assertEqual(result.returncode, 0, result.stderr)
        create = next(json.loads(body) for method, _, body in self.calls if method == 'POST' and body.startswith(b'{'))
        self.assertIn('![Screenshot]', create['body'])
        self.assertIn(self.sha, create['body'])

    def test_lookup_failure_does_not_publish(self):
        self.lookup_code = 403
        self.assertNotEqual(self.run_release('latest').returncode, 0)
        self.assertEqual([method for method, _, _ in self.calls], ['GET'])

    def test_corrupt_artifact_never_reaches_api(self):
        (self.root / 'dist/devbox_v2.3.0_linux_amd64').write_bytes(b'corrupt')
        self.assertNotEqual(self.run_release('v2.3.0').returncode, 0)
        self.assertEqual(self.calls, [])

    def test_wrong_source_never_reaches_api(self):
        (self.root / 'dist/BUILD_INFO').write_text('wrong\nv2.3.0\n')
        self.assertNotEqual(self.run_release('v2.3.0').returncode, 0)
        self.assertEqual(self.calls, [])


if __name__ == '__main__':
    unittest.main()
