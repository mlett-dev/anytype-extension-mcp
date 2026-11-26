#!/usr/bin/env python3
"""Build and publish this MCP image without rebuilding the Anytype service.

Run in the canonical checkout. --publish is explicit; the default only reports
source/image state. Existing sessions keep their old process until reconnect.
The image inherits certificates, licensing and entrypoint from the installed
image; its statically linked executable is replaced in a new image layer.
No credentials or account data enter the build context or deployment record.
"""
import argparse
import datetime
import hashlib
import json
import os
import pathlib
import shutil
import subprocess
import tarfile
import tempfile
import time
import urllib.request

ROOT = pathlib.Path(__file__).resolve().parent


def run(*args, capture=False, **kw):
    return subprocess.run(args, check=True, text=True, cwd=ROOT,
                          stdout=subprocess.PIPE if capture else None, **kw)


def image_id(tag):
    return run('docker', 'image', 'inspect', '--format', '{{.Id}}', tag,
               capture=True).stdout.strip()


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument('--image', required=True, help='Installed image tag used by the launcher')
    group = p.add_mutually_exclusive_group()
    group.add_argument('--test', action='store_true')
    group.add_argument('--publish', action='store_true')
    group.add_argument('--rollback', type=pathlib.Path, help='Deployment record to restore')
    p.add_argument('--restart-unit', help='Optional system tunnel unit; requires sudo authentication')
    p.add_argument('--health-url', help='Local readyz endpoint; required with --restart-unit')
    p.add_argument('--backup-root', type=pathlib.Path,
                   help='Snapshot directory outside the source tree; required with --publish')
    args = p.parse_args()
    if args.restart_unit and not args.health_url:
        p.error('--health-url required with --restart-unit')
    if args.publish and not args.backup_root:
        p.error('--backup-root required with --publish')
    previous = image_id(args.image)
    if not (args.publish or args.test or args.rollback):
        print(json.dumps({'image': args.image, 'image_id': previous,
                          'record_exists': (ROOT / 'deployment.json').exists()}))
        return
    env = dict(os.environ, GOMAXPROCS='2')
    if args.rollback:
        record = json.loads(args.rollback.read_text())
        if record['image'] != args.image:
            raise SystemExit('record belongs to a different image tag')
        image_id(record['previous_image'])
        run('docker', 'tag', record['previous_image'], args.image)
        print('Previous image restored; reconnect existing MCP sessions.')
    else:
        run('go', 'test', '-p', '2', './...', env=env)
        if args.test:
            return
        stamp = datetime.datetime.now(datetime.timezone.utc).strftime('%Y%m%dT%H%M%SZ')
        backup = args.backup_root.resolve() / stamp
        if backup.is_relative_to(ROOT):
            raise SystemExit('backup-root must be outside the source tree')
        backup.mkdir(parents=True, exist_ok=False, mode=0o700)
        # A local source backup only, never added to the public repository.
        with tarfile.open(backup / 'source.tar.gz', 'w:gz') as archive:
            for path in ROOT.iterdir():
                if path.name not in {'.git', '.private-patterns', '__pycache__', 'deployment.json'}:
                    archive.add(path, arcname=path.name,
                                filter=lambda info: None if '__pycache__' in info.name else info)
        stem = args.image.rsplit(':', 1)[0]
        rollback_tag = stem + ':rollback-' + stamp
        candidate = stem + ':candidate-' + stamp
        run('docker', 'tag', previous, rollback_tag)
        with tempfile.TemporaryDirectory(prefix='anytype-mcp-build-') as tmp:
            tmp = pathlib.Path(tmp)
            binary = tmp / 'anytype-extension-mcp'
            run('go', 'build', '-p', '2', '-buildvcs=false', '-trimpath',
                '-ldflags=-s -w', '-o', str(binary), '.',
                env=dict(env, CGO_ENABLED='0'))
            (tmp / 'Dockerfile').write_text(
                f'FROM {rollback_tag}\nCOPY anytype-extension-mcp /app/anytype-extension-mcp\n')
            try:
                run('docker', 'build', '--pull=false', '--network=none', '-t', candidate, str(tmp))
            except subprocess.CalledProcessError:
                (backup / 'build-failure.json').write_text(json.dumps({
                    'image': args.image, 'previous_image': previous,
                    'rollback_tag': rollback_tag, 'image_tag_unchanged': True,
                    'failed_stage': 'candidate image build'}, indent=2) + '\n')
                raise
            binary_hash = hashlib.sha256(binary.read_bytes()).hexdigest()
        messages = '\n'.join(json.dumps(m) for m in [
            {'jsonrpc': '2.0', 'id': 1, 'method': 'initialize', 'params': {
                'protocolVersion': '2025-11-25', 'capabilities': {},
                'clientInfo': {'name': 'deployment-check', 'version': '1'}}},
            {'jsonrpc': '2.0', 'id': 2, 'method': 'tools/list', 'params': {}}]) + '\n'
        checked = run('docker', 'run', '--rm', '-i', '--network=none',
                      '--memory=512m', '--cpus=2', candidate,
                      input=messages, capture=True)
        replies = [json.loads(line) for line in checked.stdout.splitlines()]
        tools = next(r['result']['tools'] for r in replies if r.get('id') == 2)
        if not {'quality-plan', 'quality-audit'} <= {t['name'] for t in tools}:
            raise RuntimeError('candidate MCP tool discovery failed; image tag unchanged')
        current = image_id(candidate)
        run('docker', 'tag', candidate, args.image)
        record = {'image': args.image, 'previous_image': previous,
                  'rollback_tag': rollback_tag, 'current_image': current,
                  'binary_sha256': binary_hash, 'source_backup': str(backup / 'source.tar.gz'),
                  'timestamp': stamp, 'restart_requested': bool(args.restart_unit)}
        target = ROOT / 'deployment.json'
        temp_record = target.with_suffix('.json.tmp')
        temp_record.write_text(json.dumps(record, indent=2) + '\n')
        os.replace(temp_record, target)
        shutil.copy2(target, backup / 'deployment.json')
        run('docker', 'image', 'rm', candidate)
        print(json.dumps(record, indent=2))
    if args.restart_unit:
        restarted = False
        try:
            run('sudo', '-A', '-n', 'systemctl', 'restart', args.restart_unit)
            restarted = True
            for attempt in range(15):
                try:
                    with urllib.request.urlopen(args.health_url, timeout=2) as response:
                        if response.status == 200:
                            break
                except OSError:
                    pass
                time.sleep(1)
            else:
                raise RuntimeError('tunnel health endpoint not ready after 15 seconds')
            run('systemctl', 'is-active', args.restart_unit)
        except Exception:
            # Restore the image for future sessions. Do not repeat a denied
            # sudo operation, bypass authentication, or restart other services.
            run('docker', 'tag', previous, args.image)
            if restarted:
                run('sudo', '-A', '-n', 'systemctl', 'restart', args.restart_unit)
            if args.publish:
                record['activation_failed'] = True
                record['tag_restored'] = True
                target.write_text(json.dumps(record, indent=2) + '\n')
                shutil.copy2(target, backup / 'deployment.json')
            raise


if __name__ == '__main__':
    main()
