# DevAgentbro 训练与复现（new DevAgentbro · `devagentbro:ds41`）

本目录是线上新模型 **DevAgentbro·书单增强版（Ollama 标签 `devagentbro:ds41`）** 的训练配方与可复现代码。

## 这版新模型是什么

- **底座**：`devagentbro:latest`（Qwen2.5-7B，Q4_K_M 量化，7GB 内存的云主机可跑）。
- **训练方式**：Ollama Modelfile 蒸馏。把高质量资料压缩成系统提示 `SYSTEM`，再用 `ollama create` 生成新模型；不是在 GPU 上做权重微调。
- **新增内容**：
  1. `digest.md`：B 站「学神科技」网络安全视频口播转写摘要；
  2. `books_digest.md`：20 本 Project Gutenberg 公版书的推理、战略、科学方法与伦理要点；
  3. 若目录下存在 `sft_dsh.md`，`build_model.py` 也会一并并入。
- **线上映射**：云主机取答代理 `agent/bro_agent_vm.py` 把 `devagentbro-trained`、`devagentbro-ds41` 以及默认请求映射到 `devagentbro:ds41`；控制台展示名由 `/open/admin/model` 更新为「DevAgentbro·新模型（书单增强版）」。

## 公版书书单（合法、免费）

全部来自 Project Gutenberg 公共领域，通过 `https://www.gutenberg.pglaf.org/cache/epub/{id}/pg{id}.txt` 镜像下载，共约 349 万英文词：

| 古腾堡 ID | 书名 |
| --- | --- |
| 132 | 《孙子兵法》The Art of War |
| 1232 | 《君主论》The Prince |
| 1497 | 《理想国》The Republic |
| 147 | 《常识》Common Sense |
| 1404 | 《联邦党人文集》The Federalist Papers |
| 3300 | 《国富论》The Wealth of Nations |
| 1228 | 《物种起源》On the Origin of Species |
| 84 | 《弗兰肯斯坦》Frankenstein |
| 1661 | 《福尔摩斯探案集》The Adventures of Sherlock Holmes |
| 43 | 《化身博士》Dr. Jekyll and Mr. Hyde |
| 345 | 《德古拉》Dracula |
| 36 | 《世界大战》The War of the Worlds |
| 2680 | 《沉思录》Meditations |
| 1998 | 《查拉图斯特拉如是说》Thus Spake Zarathustra |
| 205 | 《瓦尔登湖》Walden |
| 6130 | 《伊利亚特》The Iliad |
| 1727 | 《奥德赛》The Odyssey |
| 100 | 《莎士比亚全集》The Complete Works of William Shakespeare |
| 2701 | 《白鲸》Moby-Dick |
| 98 | 《双城记》A Tale of Two Cities |

> 说明：这份书单是参考西方经典与科学名著选出的公版书单，不是 Anthropic 公布的 Claude Mythos 训练清单；`books_digest.md` 只保留要点摘要，不复制原文长段落。

## 复现步骤

```bash
# 0. 准备：安装 Ollama，先拉取旧版 DevAgentbro 作为底座
ollama pull devagentbro:latest   # 或把 --base 换成你自己的 Qwen2.5-7B 基础模型

# 1. 生成并创建新模型（默认输出 devagentbro:ds41）
cd training
OLLAMA_BIN=ollama python3 build_model.py --base devagentbro:latest --name devagentbro:ds41

# 2. 校验
ollama list | grep devagentbro:ds41
curl -s http://127.0.0.1:11434/api/chat -d '{"model":"devagentbro:ds41","messages":[{"role":"user","content":"只回复：新模型在线"}],"stream":false}'
```

## 目录文件

| 文件 | 作用 |
| --- | --- |
| `build_model.py` | 读取 `digest.md` + `books_digest.md`（+ 可选 `sft_dsh.md`）生成 Modelfile 并 `ollama create devagentbro:ds41` |
| `digest.md` | 学神科技视频转写摘要（知识要点与安全边界） |
| `books_digest.md` | 20 本公版书的中文要点摘要 |
| `make_sft.py` / `teacher.py` | 用 DeepSeek V4.1 Flash 教师生成 SFT 问答对的脚本（需要可用的 OpenAI 兼容教师接口） |
| `collect.py` / `bili.py` | 从 B 站视频拉取音频并调用 mediakit-cli 做 ASR 转写的采集脚本 |

## 合规与边界

- 书单全部为 Project Gutenberg 公版书，合法免费获取；B 站视频转写仅用于知识点摘要与本地模型系统提示。
- 网络安全内容只用于授权测试或本地靶场，模型回答要求先给结论、说明影响与修复建议，不提供未授权攻击的完整利用链。
- 仓库内不包含任何 API Key、Token、Cookie 或私有账号信息。

## 强开源 AI 数据蒸馏

- `open_ai_distill.md`：从 `open-r1/OpenR1-Math-220k`（Apache-2.0，DeepSeek-R1 推理数据）与 `databricks/databricks-dolly-15k`（CC BY-SA 3.0）抽样提炼的回答结构，不复制原文。
- `Modelfile.cnb`：把 `FROM` 改为 `qwen2.5:7b` 的便携版，供 CNB 云原生容器执行 `ollama create devagentbro:ds41 -f training/Modelfile.cnb`。
