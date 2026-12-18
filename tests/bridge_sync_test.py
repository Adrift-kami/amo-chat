#!/usr/bin/env python3
"""发版前检查：server/bridge/agent_bridge.py 必须和 examples/agent_bridge.py 一模一样
（服务端 /bridge/agent_bridge.py 吐的是 embed 的副本）。"""
import hashlib
import os
import sys

here = os.path.dirname(os.path.abspath(__file__))
a = os.path.join(here, "..", "examples", "agent_bridge.py")
b = os.path.join(here, "..", "server", "bridge", "agent_bridge.py")
ha = hashlib.md5(open(a, "rb").read()).hexdigest()
hb = hashlib.md5(open(b, "rb").read()).hexdigest()
if ha != hb:
    print("FAIL 两份 bridge 不一致：examples=%s server/bridge=%s" % (ha, hb))
    print("  修法：cp examples/agent_bridge.py server/bridge/agent_bridge.py")
    sys.exit(1)
print("ok   bridge 副本一致：%s" % ha)
