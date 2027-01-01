# -*- coding: utf-8 -*-
"""学神科技视频转写 → 教师模型(DeepSeek V4.1 Flash 1214) 蒸馏出 SFT 问答对 / 安全专家知识摘要。

用法:
  python3 make_sft.py --digest          # 只用转写生成 digest.md（不依赖教师模型）
  python3 make_sft.py --limit 50        # 调教师模型为前 50 条转写生成问答对，写入 sft_security.jsonl
输出:
  transcripts/*.json  →  sft_security.jsonl (messages 格式) + digest.md
"""
import argparse, json, os, re, sys, time
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import teacher

HERE = os.path.dirname(os.path.abspath(__file__))
TR = os.path.join(HERE, "transcripts")
SFT = os.path.join(HERE, "sft_security.jsonl")
DIGEST = os.path.join(HERE, "digest.md")

SYS_SEC = ("你是 DevAgentbro 网络安全专家（expert-security），用简体中文回答。"
           "先给结论再分点说明，引用学神科技课程里的知识点时写清出处（视频标题）；"
           "涉及扫描/渗透/攻击的步骤只用于已授权目标或本地靶场，强调授权与合规。")

def load_transcripts():
    out = []
    if not os.path.isdir(TR): return out
    for fn in sorted(os.listdir(TR)):
        if not fn.endswith(".json"): continue
        try: d = json.load(open(os.path.join(TR, fn), encoding="utf-8"))
        except Exception: continue
        txt = "\n".join(p.get("text", "") for p in d.get("parts", []) if p.get("text"))
        if len(txt) < 40: continue
        out.append({"bvid": d["bvid"], "title": d["title"], "desc": d.get("desc", ""), "text": txt})
    return out

def chunks(text, size=1200):
    buf, n = [], 0
    for sent in re.split(r"(?<=[。！？!?])", text):
        if n + len(sent) > size and buf:
            yield "".join(buf); buf, n = [], 0
        buf.append(sent); n += len(sent)
    if buf: yield "".join(buf)

def build_digest(items):
    lines = ["# DevAgentbro·ds41 知识摘要（学神科技视频转写）", "",
             f"- 数据来源：B站 UP 主「学神科技」视频音频转写，已转写 {len(items)} 条，共 {sum(len(x['text']) for x in items)} 字。", "",
             "## 已转写的视频主题（网络安全为主）"]
    for x in items[:120]:
        lines.append(f"- {x['title'].strip()}（{x['bvid']}，{len(x['text'])} 字）")
    lines += ["", "## 知识点要点（按视频）"]
    for x in items[:120]:
        t = re.sub(r"\s+", " ", x["text"]).strip()
        lines.append(f"### {x['title'].strip()}")
        lines.append(t[:420] + ("…" if len(t) > 420 else ""))
    lines += ["", "## 回答要求",
              "1. 先给结论再给步骤，网络安全内容只用于授权测试或本地靶场，提醒授权边界。",
              "2. 涉及 CVE/漏洞时说明影响产品、成因与修复建议，不给出可直接用于未授权攻击的完整利用链。",
              "3. 不要出现“根据知识库”“检索到的资料”这类套话。"]
    open(DIGEST, "w", encoding="utf-8").write("\n".join(lines) + "\n")
    return len("\n".join(lines))

PROMPT = """下面是一段网络安全视频的口播转写，请据此产出训练数据：
1. 用 80 字以内总结视频讲了什么（含涉及的产品/CVE/工具）；
2. 出 3 组高质量的中文问答（问题要像用户真实提问，答案 120~250 字，基于转写内容并补充必要的更正/合规提醒）。
只输出 JSON 数组：[{"q":"...","a":"..."}]，不要其他文字。

视频标题：{title}
转写：{text}"""

def extract_json(s):
    s = s.strip()
    m = re.search(r"\[[\s\S]*\]", s)
    if not m: raise ValueError("no json array")
    return json.loads(m.group(0))

def main():
    ap = argparse.ArgumentParser(); ap.add_argument("--digest", action="store_true"); ap.add_argument("--limit", type=int, default=0)
    a = ap.parse_args()
    items = load_transcripts()
    print("transcripts loaded:", len(items), flush=True)
    if not items: sys.exit("no transcripts yet")
    n = build_digest(items); print("digest.md", n, "chars")
    if a.digest: return
    done_bv = set()
    if os.path.exists(SFT):
        for line in open(SFT, encoding="utf-8"):
            try: done_bv.add(json.loads(line)["bvid"])
            except Exception: pass
    todo = [x for x in items if x["bvid"] not in done_bv]
    if a.limit: todo = todo[:a.limit]
    ok = 0
    with open(SFT, "a", encoding="utf-8") as f:
        for x in todo:
            for ch in chunks(x["text"]):
                try:
                    out = teacher.chat([{"role": "user", "content": PROMPT.format(title=x["title"], text=ch)}])
                    qas = extract_json(out)
                except teacher.TeacherUnavailable as e:
                    sys.exit("TEACHER_UNAVAILABLE: " + str(e)[:200] + f"（已完成 {ok} 条，可稍后重跑续传）")
                except Exception as e:
                    print("skip", x["bvid"], str(e)[:120], flush=True); continue
                rec = {"bvid": x["bvid"], "title": x["title"], "pairs": qas}
                f.write(json.dumps(rec, ensure_ascii=False) + "\n"); f.flush()
                ok += 1
                print("sft", x["bvid"], len(qas), "pairs", flush=True)
                time.sleep(1)
    print("done, chunks:", ok)

if __name__ == "__main__":
    main()
