# -*- coding: utf-8 -*-
"""学神科技 B 站视频 → 音频 → ASR 转写 → transcripts/*.json
用法: python3 collect.py [--limit N] [--only bvid,bvid]
"""
import argparse, json, os, subprocess, sys, time, urllib.request
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import bili

HERE = os.path.dirname(os.path.abspath(__file__))
AUDIO = os.path.join(HERE, "audio"); OUT = os.path.join(HERE, "transcripts")
MK = os.environ.get("MEDIAKIT_CLI", "mediakit-cli")
os.makedirs(AUDIO, exist_ok=True); os.makedirs(OUT, exist_ok=True)

def dl_audio(bvid, cid, dst):
    d = bili.get(f"https://api.bilibili.com/x/player/playurl?bvid={bvid}&cid={cid}&fnval=16&qn=64")
    if d.get("code") != 0: raise RuntimeError("playurl " + str(d.get("code")))
    dash = d["data"]["dash"]
    au = sorted(dash["audio"], key=lambda a: a["bandwidth"])[0]
    req = urllib.request.Request(au["baseUrl"], headers={"User-Agent": bili.UA, "Referer": "https://www.bilibili.com/video/" + bvid})
    with urllib.request.urlopen(req, timeout=60) as r, open(dst, "wb") as f:
        while True:
            b = r.read(1 << 18)
            if not b: break
            f.write(b)
    return dst

def asr(path):
    # 提交
    p = subprocess.run([MK, "video", "asr-subtitles", "--audio-url", path, "--language", "cmn-Hans-CN"], capture_output=True, text=True, timeout=1800)
    out = p.stdout.strip()
    try: j = json.loads(out)
    except Exception: raise RuntimeError("asr submit: " + (out or p.stderr)[:300])
    tid = j.get("task_id") or (j.get("result") or {}).get("task_id")
    if not tid: return j
    for _ in range(240):
        q = subprocess.run([MK, "shared", "query-task", "--task-id", tid], capture_output=True, text=True, timeout=60)
        try: r = json.loads(q.stdout.strip())
        except Exception: time.sleep(5); continue
        st = (r.get("status") or r.get("task_status") or "").lower()
        if st in ("success", "succeeded", "done", "completed", "finished"): return r
        if st in ("failed", "error", "cancelled"): raise RuntimeError("asr failed: " + str(r)[:300])
        time.sleep(5)
    raise RuntimeError("asr timeout")

def main():
    ap = argparse.ArgumentParser(); ap.add_argument("--limit", type=int, default=0); ap.add_argument("--only", default=""); ap.add_argument("--list", default="")
    a = ap.parse_args()
    vs = json.load(open(os.path.join(HERE, "xueshen_videos.json")))
    if a.list: vs = json.load(open(a.list))
    if a.only: vs = [v for v in vs if v["bvid"] in a.only.split(",")]
    done = 0
    for v in vs:
        bvid = v["bvid"]
        of = os.path.join(OUT, bvid + ".json")
        if os.path.exists(of): continue
        if a.limit and done >= a.limit: break
        pages = (bili.get("https://api.bilibili.com/x/player/pagelist?bvid=" + bvid).get("data") or [])
        parts = []
        for i, pg in enumerate(pages):
            au = os.path.join(AUDIO, f"{bvid}_p{i}.m4a")
            try:
                if not os.path.exists(au) or os.path.getsize(au) < 5000: dl_audio(bvid, pg["cid"], au)
                r = asr(au)
                text = extract_text(r)
                parts.append({"part": i, "title": pg.get("part"), "text": text})
            except Exception as e:
                parts.append({"part": i, "title": pg.get("part"), "error": str(e)[:200]})
            finally:
                try: os.remove(au)
                except OSError: pass
            time.sleep(1.5)
        json.dump({"bvid": bvid, "title": v["title"], "desc": v.get("desc", ""), "length": v["length"], "parts": parts}, open(of, "w"), ensure_ascii=False)
        done += 1
        print("done", bvid, v["title"][:30], sum(len(x.get("text","")) for x in parts), "chars", flush=True)

def extract_text(r):
    # 递归找最长字符串/字幕文本字段
    texts = []
    def walk(o):
        if isinstance(o, dict):
            for k, val in o.items():
                if k in ("subtitle_text", "text", "content") and isinstance(val, str) and len(val) > 0: texts.append(val)
                else: walk(val)
        elif isinstance(o, list):
            for x in o: walk(x)
    walk(r)
    if texts: return "\n".join(texts)
    return json.dumps(r, ensure_ascii=False)[:20000]

if __name__ == "__main__":
    main()
