#!/usr/bin/env python3
"""switchmode.py — curl-free variant switch for fake_openai.py (the
sandboxed capture host has no curl). Usage: python3 switchmode.py 0|1|2
"""

import json
import sys
import urllib.request

mode = int(sys.argv[1]) if len(sys.argv) > 1 else 0
req = urllib.request.Request(
    "http://127.0.0.1:18085/mode",
    data=json.dumps({"mode": mode}).encode(),
    headers={"Content-Type": "application/json"},
)
print(urllib.request.urlopen(req).read().decode())
