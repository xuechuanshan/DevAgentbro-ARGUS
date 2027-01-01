# -*- coding: utf-8 -*-
"""用 digest.md 构建新模型 devagentbro:ds41（Ollama Modelfile 蒸馏；7GB 内存无法做权重微调）。

用法: python3 build_model.py [--base devagentbro:latest] [--name devagentbro:ds41]
"""
import argparse, os, re, subprocess

HERE = os.path.dirname(os.path.abspath(__file__))
OLLAMA = "/home/user/ollama/bin/ollama"
ENV = dict(os.environ, OLLAMA_HOST="127.0.0.1:11434")

def main():
    ap = argparse.ArgumentParser(); ap.add_argument("--base", default="devagentbro:latest"); ap.add_argument("--name", default="devagentbro:ds41")
    a = ap.parse_args()
    digest = open(os.path.join(HERE, "digest.md"), encoding="utf-8").read()
    extra = os.path.join(HERE, "sft_dsh.md")
    if os.path.exists(extra):
        digest += "\n\n" + open(extra, encoding="utf-8").read()
    books = os.path.join(HERE, "books_digest.md")
    if os.path.exists(books):
        digest += "\n\n" + open(books, encoding="utf-8").read()
    open_ai = os.path.join(HERE, "open_ai_distill.md")
    if os.path.exists(open_ai):
        digest += "\n\n" + open(open_ai, encoding="utf-8").read()
    bili = os.path.join(HERE, "bili_article_digest.md")
    if os.path.exists(bili):
        digest += "\n\n" + open(bili, encoding="utf-8").read()
    base = subprocess.run([OLLAMA, "show", "--modelfile", a.base], capture_output=True, text=True, env=ENV).stdout
    if "FROM " not in base: raise SystemExit("cannot read base modelfile: " + base[:200])
    from_line = [l for l in base.splitlines() if l.startswith("FROM ")][0]
    sys_prompt = ("你是 DevAgentbro·ds41，DevAgent 的网络安全强化版，跑在 Tiana 云主机 Ollama 上。"
                  "训练素材来自学神科技（B站）全部视频的口播转写摘要，以及 DeepSeek V4.1 Flash 1214 教师蒸馏的问答对。\n\n"
                  + digest)
    mf = from_line + '\nTEMPLATE """{{ .System }}\n{{ .Prompt }}"""\nSYSTEM """' + sys_prompt.replace('"""', '\\"\\"\\"') + '"""\n' \
         + 'PARAMETER num_ctx 8192\nPARAMETER temperature 0.3\nPARAMETER stop </s>\n'
    p = os.path.join(HERE, "Modelfile.ds41")
    open(p, "w", encoding="utf-8").write(mf)
    r = subprocess.run([OLLAMA, "create", a.name, "-f", p], capture_output=True, text=True, env=ENV)
    print(r.stdout[-500:], r.stderr[-500:])
    if r.returncode != 0: raise SystemExit(r.returncode)

if __name__ == "__main__":
    main()
