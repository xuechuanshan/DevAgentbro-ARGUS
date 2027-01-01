# -*- coding: utf-8 -*-
"""教师模型客户端（OpenAI 兼容）。

默认指向 DeepSeek V4.1 Flash 1214 免费车道（opencode.ai inference，OpenAI 兼容）。
也可在 teacher.json 里改成任意 Tiana 代理函数 / DeepSeek 官方接口：
{"base":"https://.../v1","key":"...","model":"deepseek-v4.1-flash-free"}
"""
import json, os, time, urllib.error, urllib.request

HERE = os.path.dirname(os.path.abspath(__file__))
DEFAULTS = {"base": "https://opencode.ai/inference/openai/v1", "key": "public", "model": "deepseek-v4.1-flash-free"}

class TeacherUnavailable(RuntimeError):
    pass

def config():
    c = dict(DEFAULTS)
    p = os.path.join(HERE, "teacher.json")
    if os.path.exists(p):
        c.update(json.load(open(p, encoding="utf-8")))
    for k, env in (("base", "TEACHER_BASE"), ("key", "TEACHER_KEY"), ("model", "TEACHER_MODEL")):
        if os.environ.get(env): c[k] = os.environ[env]
    return c

def chat(messages, max_tokens=1800, temperature=0.3, timeout=120, retries=3):
    c = config()
    url = c["base"].rstrip("/") + "/chat/completions"
    body = json.dumps({"model": c["model"], "messages": messages, "temperature": temperature, "max_tokens": max_tokens}, ensure_ascii=False).encode("utf-8")
    last = None
    for i in range(retries):
        req = urllib.request.Request(url, data=body, headers={"Content-Type": "application/json", "Authorization": "Bearer " + c["key"]})
        try:
            with urllib.request.urlopen(req, timeout=timeout) as r:
                d = json.loads(r.read().decode("utf-8"))
            if "error" in d:
                msg = json.dumps(d["error"], ensure_ascii=False)[:300]
                if "FreeUsageLimit" in msg or "rate" in msg.lower() or "quota" in msg.lower():
                    raise TeacherUnavailable(msg)
                raise RuntimeError(msg)
            return d["choices"][0]["message"]["content"]
        except TeacherUnavailable:
            raise
        except urllib.error.HTTPError as e:
            txt = e.read().decode("utf-8", "ignore")[:300]
            if "FreeUsageLimit" in txt:
                raise TeacherUnavailable(txt)
            last = f"HTTP {e.code}: {txt}"
        except Exception as e:
            last = str(e)
        time.sleep(3 + 3 * i)
    raise RuntimeError("teacher call failed: " + str(last))

if __name__ == "__main__":
    import sys
    print(chat([{"role": "user", "content": sys.argv[1] if len(sys.argv) > 1 else "你好"}]))
