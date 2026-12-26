# DevAgentbro / ARGUS 安全助手

DevAgentbro 是蒸馏版 `devagentbro:latest`（Qwen2.5-7B Q4_K_M）驱动的安全/专家问答产品，包含三部分：

- `backend/`：Tiana 云函数（Go）的后端源码。提供 `/open/v1/chat/completions` 兼容接口、专家模型变体、API 密钥与额度（免费每日 100 次）、下单/发卡、营收统计，以及异步取答接口 `/open/ask`、`/open/ask/result`。
- `frontend/index.html`：ARGUS 控制台/聊天页面的单页前端，静态托管即可。默认走 `/open/v1` 接口。
- `agent/bro_agent_vm.py`：云主机上的取答代理（长轮询桥接）。从 Tiana 函数领取待答问题，调用本机 Ollama（`devagentbro:latest`）生成后回填答案。`agent/stats.sh` 为每日巡检脚本。

## 架构

```
浏览器 / API 客户 → Tiana 函数（鉴权、额度、计费、排队）
                         ↑↓ /open/bridge/pull | /open/bridge/done（X-Bridge-Key）
                    云主机代理 bro_agent_vm.py → 本机 Ollama（devagentbro:latest）
```

因网关单次请求上限 60 秒，网页前端用 `/open/ask` 提交问题拿任务 id，再轮询 `/open/ask/result?id=...` 取答案；直接调用 `/open/v1/chat/completions` 时函数最多同步等待 240 秒。

## 部署要点

1. 后端：`tiana function source save <实例> --file main.go=main.go --file experts.go=experts.go` → `tiana function publish ...` → 停用再启用。
2. 前端：`tiana web publish --dir ./src <web_id>` 并刷新公网入口。
3. 云主机：安装 Ollama，`ollama create devagentbro:latest -f Modelfile`（num_ctx 8192，temperature 0.2），运行 `python3 agent/bro_agent_vm.py`。

所有密钥均通过 Tiana 函数参数或运行目录下的 `secrets/` 文件注入，仓库内不包含任何密钥。
