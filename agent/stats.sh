#!/bin/bash
# 每日经营巡检：调用 /open/stats 与 /open/admin/order，输出 JSON 供汇总
# 用法：BRIDGE_BASE=... SECRETS_DIR=./secrets bash agent/stats.sh
HERE="$(cd "$(dirname "$0")" && pwd)"
S="${SECRETS_DIR:-$HERE/../secrets}"
B="${BRIDGE_BASE:-https://ep-01c2dehf1bxys5cscn1swy7evs.ep.tianacloud.com}"
TOK=$(cat "$S/gw.token"); RK=$(cat "$S/report.key")
echo "=== STATS ==="
curl -s -m 40 "$B/open/stats?k=$RK" -H "Authorization: Bearer $TOK"
echo; echo "=== PENDING_ORDERS ==="
curl -s -m 40 "$B/open/admin/order?action=list&k=$RK" -H "Authorization: Bearer $TOK" | python3 -c "
import sys,json
try:
    d=json.load(sys.stdin); 
    for o in d.get('orders',[]):
        if o['status']=='pending': print(json.dumps(o,ensure_ascii=False))
    print('pending_total', sum(1 for o in d.get('orders',[]) if o['status']=='pending'))
except Exception as e: print('parse error', e)"
