#!/usr/bin/env python3
"""Focused quality checks via real MCP transport.

Credentials are inherited from the environment, never printed or persisted.
Use an isolated candidate binary with a live account. By default this only
reads; --write-probes creates distinctly named objects, exercises updates and
batch add/remove, then archives only the IDs created by this run.
Explicit --space SPACE_ID:TYPE_KEY entries select the different live models.
"""
import argparse
import json
import os
import subprocess
import shlex
import time
import uuid


class Client:
    def __init__(self, binary):
        self.p = subprocess.Popen(shlex.split(binary), stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                                  stderr=subprocess.PIPE, text=True)
        self.seq = 0
        self.rpc('initialize', {'protocolVersion': '2025-11-25', 'capabilities': {},
                               'clientInfo': {'name': 'quality-probe', 'version': '1'}})

    def rpc(self, method, params):
        self.seq += 1
        self.p.stdin.write(json.dumps({'jsonrpc': '2.0', 'id': self.seq,
                                      'method': method, 'params': params}) + '\n')
        self.p.stdin.flush()
        line = self.p.stdout.readline()
        if not line:
            raise RuntimeError('MCP process stopped')
        result = json.loads(line)
        if 'error' in result:
            raise RuntimeError(result['error'])
        return result['result']

    def call(self, tool, **args):
        r = self.rpc('tools/call', {'name': tool, 'arguments': args})
        if r.get('isError'):
            raise RuntimeError(r.get('structuredContent', r['content']))
        return r.get('structuredContent') or json.loads(r['content'][0]['text'])

    def close(self):
        self.p.stdin.close()
        self.p.wait(timeout=10)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--binary', required=True)
    parser.add_argument('--space', action='append', required=True,
                        help='SPACE_ID:TYPE_KEY, repeat for different structures')
    parser.add_argument('--write-probes', action='store_true')
    parser.add_argument('--repair-default-probe', action='store_true',
                        help='Candidate-only policy must default description to quality repair default')
    args = parser.parse_args()
    c = Client(args.binary)
    created = []
    results = []
    run_id = uuid.uuid4().hex[:10]
    try:
        for selection in args.space:
            space, typ = selection.rsplit(':', 1)
            title = f'LIVETEST quality {run_id} {len(results)}'
            plan = c.call('quality-plan', space_id=space,
                          data={'type_key': typ, 'name': title})
            report = {'type_key': typ, 'plan_status': plan['status'],
                      'template_selected': bool(plan['quality'].get('template_id')),
                      'clarification_codes': [x['code'] for x in plan['quality'].get('clarifications', [])]}
            audit = c.call('quality-audit', space_id=space, limit=3)
            assert audit['mode'] == 'dry_run' and audit['repaired_count'] == 0
            report['audit_count'] = audit['count']
            report['audit_errors'] = audit['error_count']
            if audit['error_count']:
                report['audit_failures'] = [x for x in audit['objects'] if x.get('error') or x.get('view_error')]
            if args.write_probes and plan['status'] == 'ready':
                created_response = c.call('create-objects-compact-many', space_id=space,
                                          items=[{'type_key': typ, 'name': title, **({'properties': [{'key': 'description', 'text': ''}]} if args.repair_default_probe else {})}], include_properties=True)
                item = created_response['objects'][0]
                if item.get('object_id'):
                    created.append((space, item['object_id']))
                assert item.get('created'), item
                report['create_verified'] = item['quality']['verification']['verified']
                if not report['create_verified']:
                    report['create_failure'] = item['quality']['verification']
                    raise AssertionError(report['create_failure'])
                object_id = item['object_id']
                if args.repair_default_probe:
                    dry = c.call('quality-audit', space_id=space, object_ids=[object_id])
                    assert dry['repaired_count'] == 0 and dry['objects'][0]['proposed_properties'], dry
                    fixed = c.call('quality-audit', space_id=space, object_ids=[object_id], mode='repair')
                    assert fixed['repaired_count'] == 1 and fixed['error_count'] == 0, fixed
                    checked = c.call('get-object-compact', space_id=space, object_id=object_id,
                                     property_keys=['description'])
                    assert checked['object']['properties']['description']['value'] == 'quality repair default', checked
                    report['repair_fill_verified'] = True
                duplicate = c.call('quality-plan', space_id=space,
                                   data={'type_key': typ, 'name': title})
                assert any(x['code'] == 'duplicate' for x in duplicate['quality'].get('clarifications', [])), duplicate
                report['duplicate_detected'] = True
                updated = c.call('update-object-compact', space_id=space,
                                 object_id=object_id, name=title + ' updated')
                assert updated['updated'], updated
                report['update_verified'] = updated['quality']['verification']['verified']
                modified = c.call('objects-modify-property', space_id=space,
                                  object_ids=[object_id], operations=[{
                                      'property_key': 'description', 'set': 'quality probe'}])
                assert modified['updated'], modified
                report['native_bulk_verified'] = modified['updated']
                batch = c.call('update-objects-compact-many', space_id=space,
                               items=[{'object_id': object_id, 'name': title + ' updated'}])
                assert batch['ok_count'] == 1 and batch['error_count'] == 0, batch
                report['batch_update_verified'] = True
                repair = c.call('quality-audit', space_id=space,
                                object_ids=[object_id], mode='repair')
                assert repair['error_count'] == 0, repair
                report['repair_noop'] = repair['repaired_count'] == 0
                readback = c.call('get-object-compact', space_id=space, object_id=object_id)
                assert readback['object']['name'] == title + ' updated'
            results.append(report)
    finally:
        cleanup_errors = []
        for space, object_id in reversed(created):
            try:
                c.call('delete-object', space_id=space, object_id=object_id)
                for attempt in range(10):
                    state = c.call('get-object-compact', space_id=space, object_id=object_id)
                    if state['object'].get('archived'):
                        break
                    time.sleep(0.3)
                else:
                    raise RuntimeError('archive not visible after bounded readback')
            except Exception as exc:
                cleanup_errors.append({'object_id': object_id, 'error': str(exc)})
        c.close()
        print(json.dumps({'results': results, 'created_count': len(created),
                          'cleanup_errors': cleanup_errors}, indent=2))
        if cleanup_errors:
            raise RuntimeError('test object cleanup incomplete')


if __name__ == '__main__':
    main()
