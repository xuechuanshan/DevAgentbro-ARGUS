#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""云主机取答代理：长轮询 Tiana 函数 /open/bridge/pull → 云主机 Ollama devagentbro:latest → /open/bridge/done"""
import json, os, sys, time, urllib.request

BASE = os.environ.get("BRIDGE_BASE", "https://ep-01c2dehf1bxys5cscn1swy7evs.ep.tianacloud.com").rstrip("/")
OLLAMA = os.environ.get("OLLAMA_BASE", "http://127.0.0.1:11434")
MODEL = os.environ.get("BRIDGE_MODEL", "devagentbro:ds41")
NUM_CTX = int(os.environ.get("BRIDGE_NUM_CTX", "8192"))
NUM_PREDICT = int(os.environ.get("BRIDGE_NUM_PREDICT", "700"))
HERE = os.path.dirname(os.path.abspath(__file__))
KEY = open(os.path.join(HERE, "secrets/bridge.key"), encoding="utf-8").read().strip()
GW = open(os.path.join(HERE, "secrets/gw.token"), encoding="utf-8").read().strip()

SYSTEM_EXTRA = (
    "你是 DevAgentbro（ARGUS 安全助手），用简体中文直接回答用户的问题。"
    "回答要具体、可执行：先给结论，再分点说明原因和做法；"
    "如果上下文里有参考资料，优先依据资料并标明出处，不要出现『基于知识库检索到的权威资料』这类套话。"
)

def log(msg):
    sys.stderr.write("[vm-agent %s] %s\n" % (time.strftime("%H:%M:%S"), msg)); sys.stderr.flush()

def to_ollama_messages(messages, keep_model_system=False):
    # keep_model_system=True：不注入通用系统提示，让模型自带的 Modelfile SYSTEM（含训练语料摘要）生效
    if keep_model_system:
        out = []
        for m in messages or []:
            role = m.get("role") or "user"
            c = m.get("content")
            if isinstance(c, list):
                c = "".join(p.get("text","") for p in c if isinstance(p, dict))
            if role == "system":
                continue
            if role not in ("user","assistant"): role = "user"
            out.append({"role": role, "content": str(c or "")})
        return out
    out, has_sys = [], False
    for m in messages or []:
        role = m.get("role") or "user"
        c = m.get("content")
        if isinstance(c, list):
            c = "".join(p.get("text","") for p in c if isinstance(p, dict))
        c = str(c or "")
        if role == "system":
            has_sys = True; c = SYSTEM_EXTRA + "\n\n" + c
        if role not in ("system","user","assistant"): role = "user"
        out.append({"role": role, "content": c})
    if not has_sys: out.insert(0, {"role":"system","content":SYSTEM_EXTRA})
    return out

def post_json(url, obj, timeout, headers=None):
    data = json.dumps(obj, ensure_ascii=False).encode("utf-8")
    h = {"Content-Type":"application/json"}
    if headers: h.update(headers)
    req = urllib.request.Request(url, data=data, headers=h, method="POST")
    with urllib.request.urlopen(req, timeout=timeout) as r:
        return json.loads(r.read().decode("utf-8") or "{}")

def bh():
    return {"X-Bridge-Key": KEY, "Authorization": "Bearer " + GW}

def answer(job):
    body = job.get("body") or ""
    try: payload = json.loads(body) if isinstance(body, str) else body
    except Exception: payload = {"messages":[{"role":"user","content":str(body)}]}
    # 产品 → 云端 Ollama 模型映射（eigenflux 变体共用同一底座 GGUF，只是系统提示不同）
    OLLAMA_MODELS = {"expert-eigenflux": "devagentbro:eigenflux", "eigenflux": "devagentbro:eigenflux", "devagentbro-trained": "devagentbro:ds41", "devagentbro-ds41": "devagentbro:ds41"}
    req_model = str(payload.get("model") or "").strip()
    use_model = OLLAMA_MODELS.get(req_model, MODEL)
    msgs = to_ollama_messages(payload.get("messages"), keep_model_system=(use_model.startswith("devagentbro:") and use_model not in ("devagentbro:latest",)))
    opts = {"num_ctx": NUM_CTX, "num_predict": int(payload.get("max_tokens") or NUM_PREDICT), "temperature": 0.3}
    t0 = time.time()
    d = post_json(OLLAMA + "/api/chat", {"model":use_model,"messages":msgs,"stream":False,"options":opts,"keep_alive":-1}, timeout=280)
    text = ((d.get("message") or {}).get("content") or "").strip()
    log("job %s [%s] -> %d chars in %.1fs" % (job.get("id"), use_model, len(text), time.time()-t0))
    return text

def main():
    log("agent start base=%s model=%s" % (BASE, MODEL))
    # 预热：先让模型常驻内存
    try:
        post_json(OLLAMA + "/api/generate", {"model":MODEL,"prompt":"hi","stream":False,"keep_alive":-1,"options":{"num_predict":1}}, timeout=280)
        log("model warmed")
    except Exception as e:
        log("warm failed: %s" % e)
    while True:
        try:
            r = post_json(BASE + "/open/bridge/pull", {}, timeout=45, headers=bh())
        except Exception as e:
            log("pull failed: %s; retry 3s" % e); time.sleep(3); continue
        job = r.get("job")
        if not job: continue
        jid = job.get("id")
        try:
            text = answer(job)
            post_json(BASE + "/open/bridge/done", {"id":jid,"answer":text}, timeout=30, headers=bh())
        except Exception as e:
            log("job %s failed: %s" % (jid, e))
            try: post_json(BASE + "/open/bridge/done", {"id":jid,"error":str(e)[:200]}, timeout=20, headers=bh())
            except Exception: pass

if __name__ == "__main__":
    main()
