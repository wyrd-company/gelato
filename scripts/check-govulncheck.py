#!/usr/bin/env python3
"""Fail on reachable govulncheck findings except explicitly dated exceptions."""
import datetime
import json
import subprocess
import sys
from pathlib import Path

exceptions = json.loads((Path(__file__).parent / 'govulncheck-exceptions.json').read_text())
result = subprocess.run(['go', 'run', 'golang.org/x/vuln/cmd/govulncheck@v1.10.0', '-json', './...'], capture_output=True, text=True)
if result.returncode:
    sys.stderr.write(result.stderr)
    sys.exit(result.returncode)

decoder = json.JSONDecoder()
remaining = result.stdout
messages = []
while remaining.strip():
    remaining = remaining.lstrip()
    message, end = decoder.raw_decode(remaining)
    messages.append(message)
    remaining = remaining[end:]
if not any(m.get('config', {}).get('scan_level') == 'symbol' for m in messages) or not any('SBOM' in m for m in messages):
    sys.exit('govulncheck did not complete a symbol scan')
failed = False
seen = set()
for message in messages:
    finding = message.get('finding')
    if not finding:
        continue
    trace = finding['trace'][0]
    if not trace.get('function'):
        continue
    key = (finding['osv'], trace['module'])
    if key in seen:
        continue
    seen.add(key)
    exception = exceptions.get(key[0], {})
    valid = (exception.get('module') == key[1] and exception.get('reason') and
             datetime.date.today() < datetime.date.fromisoformat(exception.get('expires', '0001-01-01')))
    print(f"{'temporarily excepted' if valid else 'FAIL'}: {key[0]} {key[1]} {trace['package']}.{trace['function']}")
    failed |= not valid
sys.exit(1 if failed else 0)
