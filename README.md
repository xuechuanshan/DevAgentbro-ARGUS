# DevAgentbro / ARGUS 安全助手（云端版）

DevAgentbro 云端推理与开放平台：Tiana 云函数 + 云主机 Ollama 取答代理 + 单页控制台。

## 目录

- `backend/`：Tiana 云函数（Go）。OpenAI 兼容接口 `/open/v1/chat/completions`、异步接口 `/open/ask` + `/open/ask/result`、专家模型变体（知识库检索 RAG）、API 密钥与额度（免费每日 100 次 / 付费不限量）、下单发卡、营收统计、桥接队列 `/open/bridge/pull|done`。
- `frontend/index.html`：ARGUS 控制台 / 聊天页面（单页，静态托管即可）。
- `agent/bro_agent_vm.py`：云主机取答代理，长轮询 Tiana 函数领取待答问题，调用本机 Ollama 生成后回填。
- `agent/stats.sh`：每日营收与额度巡检脚本。

## 模型与产品

云端 Ollama 上的模型（共用 Qwen2.5-7B Q4_K_M 底座）：

| Ollama 模型 | 说明 |
| --- | --- |
| `devagentbro:latest` | 基础版（43 篇笔记 / 8208 段语料） |
| `devagentbro:eigenflux` | EigenFlux 知识库变体（952 个语料片段） |
| `devagentbro:trained` | 从 `devagentbro:eigenflux` 复制数据训练：底座 + EigenFlux 知识摘要并入系统提示 |

线上产品（`/open/diag`）：`devagentbro`、`argus`、`expert-security`、`expert-ai`、`expert-code`、`expert-geo`、`expert-meteo`、`expert-edu`、`expert-stats`、`expert-eigenflux`、`devagentbro-trained`、`multiplex`（切换全部产品的通配密钥）。

## 架构

```
浏览器 / API 客户 → Tiana 函数（鉴权、额度、计费、RAG 检索、排队）
                         ↑↓ /open/bridge/pull | /open/bridge/done（X-Bridge-Key）
                    云主机代理 bro_agent_vm.py → 本机 Ollama（devagentbro:trained / devagentbro:eigenflux 等）
```

- 网关单次请求约 60 秒断开，网页端用 `/open/ask` 提交拿任务 id，再轮询 `/open/ask/result?id=...` 取答案（云端 7B CPU 生成约 20–130 秒）。
- 专家产品（`expert-*`）回答前先从云端知识库 `devagent-experts.ndjson.gz` 检索片段并注入上下文；`devagentbro-trained` 直接使用已内置 EigenFlux 知识摘要的模型系统提示。

## 部署要点

1. 后端：`tiana function source save <实例> --file main.go=main.go --file experts.go=experts.go` → `publish --wait` → 停用再启用。
2. 前端：`tiana web publish --dir ./src <web_id>` 并刷新公网入口。
3. 云主机：安装 Ollama，`ollama create <tag> -f Modelfile`，运行 `python3 agent/bro_agent_vm.py`（环境变量 `BRIDGE_MODEL` 指定默认模型）。
4. 知识库：`devagent-experts.ndjson.gz` 上传到 Tiana 函数文件存储，每行 `{"v":变体,"t":文本,"s":来源,"u":链接,"l":许可}`。

所有密钥与令牌均通过 Tiana 函数参数或运行目录下的 `secrets/` 注入，仓库内不包含任何密钥。
