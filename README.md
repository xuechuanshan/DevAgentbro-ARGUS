# DevAgentbro / ARGUS 安全助手（云端版）

DevAgentbro 云端推理与开放平台：Tiana 云函数 + 云主机 Ollama 取答代理 + 单页控制台，包含新模型 `devagentbro:ds41` 的训练配方与控制台接入。

## 目录

- `backend/`：Tiana 云函数（Go）。OpenAI 兼容接口 `/open/v1/chat/completions`、异步接口 `/open/ask` + `/open/ask/result`、专家模型变体（知识库检索 RAG）、API 密钥与额度、下单与营收统计、桥接队列 `/open/bridge/pull|done`、模型展示名运维接口 `/open/admin/model`。
- `frontend/index.html`：控制台 / 聊天页面（单页，静态托管即可）。
- `agent/bro_agent_vm.py`：云主机取答代理，长轮询 Tiana 函数领取待答问题，调用本机 Ollama 生成后回填；默认模型 `devagentbro:ds41`。
- `agent/stats.sh`：每日营收与额度巡检脚本。
- `training/`：新 DevAgentbro（`devagentbro:ds41`）的训练配方、公版书单与复现脚本。

## 模型与产品

云端 Ollama 上的模型（除特别说明外，共用 Qwen2.5-7B Q4_K_M 底座）：

| Ollama 模型 | 说明 |
| --- | --- |
| `devagentbro:latest` | 基础版（43 篇笔记 / 8208 段语料） |
| `devagentbro:eigenflux` | EigenFlux 知识库变体（952 个语料片段） |
| `devagentbro:trained` | 从 `devagentbro:eigenflux` 复制数据训练：底座 + EigenFlux 知识摘要并入系统提示 |
| `devagentbro:ds41` | **新模型（书单增强版）**：DeepSeek 4.1 蒸馏摘要 + 学神科技网络安全视频要点 + 20 本 Project Gutenberg 公版书（含《孙子兵法》《理想国》《君主论》《物种起源》《福尔摩斯探案集》《沉思录》）+《战争与规则》要点 + 强开源 AI（OpenR1-Math-220k / Dolly-15k）数据蒸馏要点，详见 `training/README.md` |

线上产品（`/open/diag`）：`devagentbro`、`argus`、`expert-security`、`expert-ai`、`expert-code`、`expert-geo`、`expert-meteo`、`expert-edu`、`expert-stats`、`expert-eigenflux`、`devagentbro-trained`（控制台展示为「DevAgentbro·新模型（书单增强版）」，实际走 `devagentbro:ds41`）、`multiplex`（切换全部产品的通配密钥）。

## 架构

```
浏览器 / API 客户 → Tiana 函数（鉴权、额度、计费、RAG 检索、排队）
                         ↑↓ /open/bridge/pull | /open/bridge/done（X-Bridge-Key）
                    云主机代理 bro_agent_vm.py → 本机 Ollama（devagentbro:ds41 / devagentbro:eigenflux 等）
```

- 网关单次请求约 60 秒断开，网页端用 `/open/ask` 提交拿任务 id，再轮询 `/open/ask/result?id=...` 取答案。
- 专家产品（`expert-*`）回答前先从云端知识库 `devagent-experts.ndjson.gz` 检索片段并注入上下文；`devagentbro-trained` 直接使用已内置知识摘要的模型系统提示。

## 部署要点

1. 后端：`tiana function source save <实例> --file main.go=main.go --file experts.go=experts.go` → `publish --wait` → 停用再启用。
2. 前端：`tiana web publish --dir ./src <web_id>` 并刷新公网入口。
3. 云主机：安装 Ollama，`ollama create <tag> -f Modelfile`，运行 `python3 agent/bro_agent_vm.py`（环境变量 `BRIDGE_MODEL` 指定默认模型，默认 `devagentbro:ds41`）。
4. 知识库：`devagent-experts.ndjson.gz` 上传到 Tiana 函数文件存储，每行 `{"v":变体,"t":文本,"s":来源,"u":链接,"l":许可}`。

所有密钥与令牌均通过 Tiana 函数参数或运行目录下的 `secrets/` 注入，仓库内不包含任何密钥。

## CNB 云原生部署（组织 xuechuanshan）

仓库已提供 `.cnb.yml` 与 `.cnb/start.sh`，可按 B 站教程《我在云端部署了DeepSeek》的 CNB 方法，把新 DevAgentbro 部署为云端容器并暴露 Ollama 端口：

1. 在 [cnb.cool](https://cnb.cool) 用微信扫码登录（CNB 没有账号密码登录，只能微信扫码或 Passkey）。
2. 创建组织，名称填 `xuechuanshan`（若被占用则需换名）；Fork 本仓库到该组织。
3. 在仓库页点击「云原生开发」，脚本会自动 `ollama pull qwen2.5:7b` → `ollama create devagentbro:ds41 -f training/Modelfile.cnb`。
4. 打开 PORT 页面，添加 `11434` 端口，得到公开 URL；即可作为 Ollama 兼容接口接入。

> 说明：CNB 云原生容器 48 小时后自动销毁，免费额度约 1600 核时/月；需要长期在线时把同一 `Modelfile.cnb` 部署到自己的云主机或 HAI。
