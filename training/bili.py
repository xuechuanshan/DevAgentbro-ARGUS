# -*- coding: utf-8 -*-
"""B站「学神科技」(mid=360229124) 视频清单 + 字幕/音频抓取辅助"""
import hashlib, json, os, sys, time, urllib.parse, urllib.request, http.cookiejar

MID = 360229124
UA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0 Safari/537.36"
CJ = http.cookiejar.MozillaCookieJar("/tmp/bili.cookie")
try: CJ.load(ignore_discard=True, ignore_expires=True)
except Exception: pass
OP = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(CJ))

def get(url, ref="https://www.bilibili.com/", tries=4):
    for i in range(tries):
        req = urllib.request.Request(url, headers={"User-Agent": UA, "Referer": ref, "Accept": "application/json,text/plain,*/*"})
        try:
            with OP.open(req, timeout=20) as r:
                d = json.loads(r.read().decode("utf-8"))
            if d.get("code") in (-799, -412, -509):
                time.sleep(5 + 5*i); continue
            return d
        except Exception as e:
            time.sleep(3 + 2*i)
    return {"code": -1}

MIXIN = [46,47,18,2,53,8,23,32,15,50,10,31,58,3,45,35,27,43,5,49,33,9,42,19,29,28,14,39,12,38,41,13,37,48,7,16,24,55,40,61,26,17,0,1,60,51,30,4,22,25,54,21,56,59,6,63,57,62,11,36,20,34,44,52]
def wbi_img():
    nav = get("https://api.bilibili.com/x/web-interface/nav")
    w = nav["data"]["wbi_img"]
    ik = w["img_url"].rsplit("/",1)[1].split(".")[0]; sk = w["sub_url"].rsplit("/",1)[1].split(".")[0]
    return "".join((ik+sk)[i] for i in MIXIN)[:32]
def sign(params, mk):
    params = dict(params); params["wts"] = int(time.time())
    q = urllib.parse.urlencode(sorted(params.items()))
    params["w_rid"] = hashlib.md5((q+mk).encode()).hexdigest()
    return urllib.parse.urlencode(sorted(params.items()))

def list_videos(max_pages=30):
    out=[]; seen=set()
    for pn in range(1, max_pages+1):
        mk = wbi_img()
        q = sign({"mid": MID, "ps": 50, "pn": pn, "order": "pubdate", "platform": "web", "web_location": "1550101",
                  "dm_img_list": "[]", "dm_img_str": "V2ViR0wgMS4wIChPcGVuR0wgRVMgMi4wIENocm9taXVtKQ",
                  "dm_cover_img_str": "QU5HTEUgKEludGVsLCBJbnRlbChSKSBVSEQgR3JhcGhpY3MgNjMwKUdvb2dsZSBJbmMuIChJbnRlbCkgT3BlbkdsIEVuZ2luZQ",
                  "dm_img_inter": '{"ds":[],"wh":[0,0,0],"of":[0,0,0]}'}, mk)
        d = {}
        for attempt in range(5):
            d = get("https://api.bilibili.com/x/space/wbi/arc/search?"+q, ref=f"https://space.bilibili.com/{MID}/video")
            if d.get("code") == 0: break
            print("page", pn, "retry", attempt, d.get("code"), file=sys.stderr)
            time.sleep(6 + 4*attempt); mk = wbi_img()
            q = sign({"mid": MID, "ps": 50, "pn": pn, "order": "pubdate", "platform": "web", "web_location": "1550101",
                  "dm_img_list": "[]", "dm_img_str": "V2ViR0wgMS4wIChPcGVuR0wgRVMgMi4wIENocm9taXVtKQ",
                  "dm_cover_img_str": "QU5HTEUgKEludGVsLCBJbnRlbChSKSBVSEQgR3JhcGhpY3MgNjMwKUdvb2dsZSBJbmMuIChJbnRlbCkgT3BlbkdsIEVuZ2luZQ",
                  "dm_img_inter": '{"ds":[],"wh":[0,0,0],"of":[0,0,0]}'}, mk)
        if d.get("code") != 0:
            print("page", pn, "err", d, file=sys.stderr); break
        vl = d["data"]["list"]["vlist"]
        if not vl: break
        for v in vl:
            if v["bvid"] in seen: continue
            seen.add(v["bvid"])
            out.append({"bvid": v["bvid"], "aid": v["aid"], "title": v["title"], "created": v["created"], "length": v["length"], "desc": v.get("description",""), "play": v.get("play")})
        print("page", pn, "got", len(vl), "total", d["data"]["page"]["count"], file=sys.stderr)
        json.dump(out, open(os.path.join(os.path.dirname(os.path.abspath(__file__)), "xueshen_videos.json"), "w"), ensure_ascii=False, indent=1)
        if len(out) >= d["data"]["page"]["count"]: break
        time.sleep(4)
    return out

if __name__ == "__main__":
    out = list_videos()
    p = os.path.join(os.path.dirname(os.path.abspath(__file__)), "xueshen_videos.json")
    json.dump(out, open(p, "w"), ensure_ascii=False, indent=1)
    print("saved", len(out), "->", p)
