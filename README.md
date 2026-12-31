# codex-turn-fold

[English](README.en.md)

**给个人 Codex 长会话用的本地历史整理工具。** 它把旧消息和工具结果整理成分段文本，近期对话、工具调用和结果保留原生格式。折叠过程只处理当前请求，不额外调用模型，也不保存会话数据库。

例如，按默认设置，历史达到 80 个模型输出块时，前 65 块进入归档，最近 15 块保持原样。相同的历史前缀会生成相同的归档。归档有损，建议保留原始会话。

在自己的电脑上可以直接运行独立程序。它默认只监听回环地址，通过 HTTP/SSE 把处理后的请求发送到你配置的 Responses API。已经使用 CLIProxyAPI 时，也可以只加载[插件](#cliproxyapi-插件)。两种方式共用同一套折叠算法。

## 独立启动

从 [Releases](https://github.com/gnod-x/codex-turn-fold/releases) 下载对应系统的 **standalone 包**，解压后运行。也可从源码构建：

```bash
make build
./dist/codex-turn-fold -upstream https://api.example.com/v1
```

默认监听 `127.0.0.1:8186`，客户端 API base URL 设为 `http://127.0.0.1:8186/v1`。
此最简方式透传客户端的 `Authorization`，默认仅折叠 `gpt-6.1-sol`。模型白名单和其他参数可通过配置文件调整：

```bash
cp examples/proxy.yaml config.yaml
./dist/codex-turn-fold -config config.yaml -check
./dist/codex-turn-fold -config config.yaml
```

示例配置使用 `OPENAI_API_KEY` 环境变量提供上游密钥，并显式设置 `models: []`，允许折叠除排除列表以外的所有模型。
先在自己的环境中设置所需密钥，再执行配置检查；密钥内容不写入配置文件。

若要让客户端使用独立的本地访问密钥，设置 `TURN_FOLD_PROXY_KEY` 环境变量并执行：

```bash
./dist/codex-turn-fold -config config.yaml -client-key-env TURN_FOLD_PROXY_KEY
```

此时客户端发送本地密钥，代理换成 `OPENAI_API_KEY` 后转发。配置了本地鉴权、但未配置上游密钥时，本地密钥会被移除，适用于不要求鉴权的本地上游。

`upstream` 填自己的上游 **API base URL**，包括其前缀；将示例 `https://api.example.com/v1` 替换为实际地址。
客户端 `/v1/responses` 会映射为该 base URL 下的 `/responses`，不会重复拼接 `/v1`。
不带 `/v1` 的 `/responses`、`/responses/*`、`/models` 也可使用。

更多示例：[完整代理配置](examples/proxy.yaml)、[Codex provider](examples/codex.toml)、[systemd 用户服务](examples/codex-turn-fold.service)。
使用 Codex 示例前，根据代理的鉴权方式设置 `env_key` 对应的环境变量，并保留你已有的模型选择。

## CLIProxyAPI 插件

下载 [Releases](https://github.com/gnod-x/codex-turn-fold/releases) 中与宿主系统、架构相符的 **plugin 包**，或自行构建：

```bash
make plugin
```

将 `dist/codex-turn-fold.so` 安装到 CLIProxyAPI 的插件目录，把 [插件配置片段](examples/cliproxyapi.yaml) 合并进已有配置，再按自己的部署方式重启宿主。
插件的鉴权、监听端口和路由均由 CLIProxyAPI 提供，无需再运行独立程序。
具体步骤、ABI 与 glibc 兼容性见 [插件接入说明](docs/cliproxyapi.md)。

如果客户端通过普通 Responses 请求生成交接摘要，可以在 `plugins.configs.codex-turn-fold` 中设置
`compaction_guard_prefix`。默认关闭。启用后，只有模型匹配且 `input` 最后一项是以该标记开头的用户消息才会触发校验。
即使未达到折叠阈值，插件也会检查这类摘要。详见[启用方法与摘要格式](docs/cliproxyapi.md#原生摘要保护)。

摘要可用核查、发现、结论、审查等分析词汇说明只读研究的结果。目标、进度和后续事项三类核心信息齐全且至少 600 个可见字符时，也可省略显式验证关键词；较短摘要仍需四类信息。原有最短长度、文本多样性及流式一致性检查继续生效。

用 `upstream_domains` 指定折叠域名。省略时仅按模型筛选，空列表关闭折叠。用 `compaction_guard_domains` 单独指定摘要校验域名，省略时沿用折叠设置，空列表关闭摘要校验。只校验摘要的路由保留原生历史，仍受原始请求上限和大请求并发限制。见[域名与资源限制](docs/cliproxyapi.md#域名与资源限制)。

域名匹配仅依据 `selected_auth_id`、`selected_auth_index` 与宿主工作目录下的 `config.yaml`。原生 Codex 鉴权无法映射时保留原始历史，并对同一配置文件状态最多警告一次；不记录密钥、索引或配置内容，也不从请求头或其他元数据猜测上游。

## 折叠规则

默认达到 **80 个模型输出块**时，将最早 **65 块**归档为一组历史消息，最近 15 块保持原生结构。
连续的 assistant 消息、reasoning 和工具调用算一个模型输出块，遇到用户消息、工具输出等非模型项才结束该块。
它不是 UI 对话气泡数，也不是 HTTP 请求次数。

| 输入模型输出块 | 逻辑归档组数 | 保留的原生块 |
| --- | --- | --- |
| 79 | 0 | 79 |
| 80 | 1 | 15 |
| 85 | 1 | 20 |
| 144 | 1 | 79 |
| 145 | 2 | 15 |

每个归档以 `<folded_session_history epoch="N" turns="A-B">` 开头。
当原始历史前缀相同时，同一归档的 JSON 字节保持一致；这有助于维持稳定请求前缀，不承诺上游缓存命中或计费结果。
可配对的工具调用和结果按工具家族与调用 ID 保持原生配对，跨归档、epoch 或指令边界时也不会拆开。旧历史里的未配对记录会变为引用文本，尾部尚未完成的调用保持原始 JSON。空数组、空对象等非空畸形服务端会话引用也会原样透传。

### 大请求提前折叠

`trigger_bytes` 默认 `0`，关闭字节触发并保持原有行为。设置正整数后，原始请求体字节数达到该值、但模型输出块数尚未达到 `trigger_turns` 时，使用固定小归档组提前折叠。独立程序在 `fold` 下配置，插件直接在其配置分支下配置。

小归档步长为 `step = min(15, max(1, chunk_turns / 4))`，除法向下取整。`chunk_turns` 为 60 或 65 时步长为 15，为 8 时步长为 2，小于 4 时步长为 1。至少保留 `step` 个原生块；不足 `2 * step` 块时透传。

以默认轮数设置且每次原始请求均达到字节阈值为例：

| 模型输出块 | 固定归档范围 | 原生尾部 |
| --- | --- | --- |
| 29 | 无 | 1–29 |
| 30 | 1–15 | 16–30 |
| 35 | 1–15 | 16–35 |
| 44 | 1–15 | 16–44 |
| 45 | 1–15、16–30 | 31–45 |
| 80 | 1–65 | 66–80 |

30→35→45 块时，相同历史产生的第一组归档 JSON 字节保持一致；新增原生块不会让归档范围逐轮移动。这有助于保留上游 Prompt Cache 的稳定前缀，不保证缓存命中。达到 `trigger_turns` 后始终使用原有 `chunk_turns` 规则，归档边界随模式切换。阈值按当前原始请求的 `len(body)` 判断，不保存跨请求状态；客户端重发完整未折叠历史时，追加内容通常会使原始体积持续增长。

| 折叠配置 | 默认值 | 含义 |
| --- | --- | --- |
| `enabled` | `true` | 是否启用折叠 |
| `models` | `[gpt-6.1-sol]` | 白名单；显式 `[]` 允许所有模型 |
| `skip_models` | `[codex-auto-review]` | 优先排除的模型或插件请求别名 |
| `trigger_turns` | `80` | 开始按完整分组折叠的模型输出块数 |
| `trigger_bytes` | `0` | 可选原始请求字节阈值；0 关闭提前折叠，负数无效 |
| `chunk_turns` | `65` | 常规固定归档组的块数，须小于轮数触发值；提前折叠由其推导步长 |
| `max_old_output_bytes` | `16384` | 每项旧工具输出的 UTF-8 字节上限 |
| `max_old_call_bytes` | `16384` | 每项旧工具参数的 UTF-8 字节上限 |
| `max_old_message_bytes` | `65536` | 每项旧消息的 UTF-8 字节上限 |
| `keep_reasoning_summary` | `false` | 是否保留旧 reasoning 的明文摘要 |

`max_old_*_bytes` 上限 `0` 表示不截断。工具输出优先保留预算内的错误、测试结论和进程/会话标识行，包括 Rust/Cargo、TypeScript/Node、`fatal:`、`Caused by:`、JSON `"ok": false` 和失败状态标记；其余预算保留头尾及 UTF-8 边界。默认丢弃归档内的加密 reasoning，图片和二进制替换为占位符。只含空白、零宽字符或 BOM 的助手占位不写入归档，但仍计入原始轮数。
归档转义嵌入的闭合标签和行首角色标记，并明确它们属于历史数据；这不能构成绝对的提示注入防线。
归档是一种有损表示，主要控制原生轮次数，**不保证减少 token，也不能突破上游上下文窗口**。
旧 system/developer、additional_tools 和带密文的 Agent 消息保留在原有时序位置：遇到它们会切分归档，一个逻辑组可以产生多条归档消息。普通 Agent 消息进入归档；collaboration 工具参数中符合密文形态的 message 替换为省略标记，其他参数与原生尾部保留。
模型名称匹配不区分大小写。插件同时匹配执行模型及请求别名；独立程序按请求正文的 `model` 匹配，因为它不掌握后续宿主的别名解析。

## 协议与边界

- 只折叠 POST `/v1/responses` 或 `/responses` 中的完整 `input` 数组。无效 JSON、非数组输入、未到阈值和不匹配的模型原样透传。
- 使用 `previous_response_id` 或 `conversation` 的服务端历史模式原样透传；本工具无法访问上游保存的完整历史。
- 独立程序支持 HTTP JSON 和 SSE，保留上游状态码、错误正文、终止事件及响应 trailer。客户端断开时取消上游请求。生成请求不做应用层自动重试。
- WebSocket 升级返回 `501`；Responses 请求的压缩正文返回 `415`。使用 HTTP/SSE 和未压缩 JSON 请求。
- 独立程序将 `/v1/responses/compact` 及其他 `/v1/*` API 透传。GET/HEAD `/healthz` 仅表示本地进程可响应，不检测上游模型可用性。
- 插件的可选摘要保护要求宿主支持 schema 2 及以上的响应和请求生命周期回调。保护仅检查交接结构及事件间的文本一致性，无法验证事实。
- 独立程序不包含 PII 脱敏。插件按域名筛选时在 after-auth 折叠，如需脱敏，请核对插件执行顺序。

独立程序默认正文上限 32 MiB、并发上限 4，超过时分别返回 `413`、`503`。
并发槽覆盖完整 SSE 生命周期。默认读取正文和等待上游响应头均为 2 分钟；SSE 无总写入超时。
非回环监听必须配置本地访问密钥；HTTP 代理可使用标准 `HTTP_PROXY`、`HTTPS_PROXY`、`NO_PROXY` 环境变量。
运行日志仅记录启动、折叠计数和通用错误，不记录请求正文或密钥。

## 构建、测试与发布

源码构建需要 Go 1.26.10+；插件另需 C 编译器。依赖已 vendor，可完全离线构建。
独立可执行文件使用 `CGO_ENABLED=0`，其依赖不包含 CLIProxyAPI SDK。

```bash
make check
make all
CGO_ENABLED=0 go test -mod=vendor -timeout 90s ./...
python3 scripts/verify_plugin.py --plugin dist/codex-turn-fold.so --output dist/plugin-abi.json
python3 scripts/verify_dual_mode.py --proxy dist/codex-turn-fold --plugin dist/codex-turn-fold.so --output dist/dual-mode.json
```

测试只使用合成数据和本地 mock 上游。包含 80/144/145 轮边界、字节触发的 30/35/45 块归档稳定性及模式切换、跨步长工具配对、多语言诊断、只读研究摘要、路由告警去重、UTF-8、鉴权隔离、SSE 首帧和断连取消，以及两个二进制入口的字节一致性。

GitHub Actions 提供 CI 和 tag 发行工作流：独立程序输出 Linux/macOS/Windows 的 amd64、arm64 包；插件输出基于 Debian Bookworm 的 Linux amd64、arm64 包。
发行文件携带许可证和 SHA-256 校验值，tag 工作流先验证，再创建 **draft release**。
发布步骤与验证范围见 [发布说明](docs/releasing.md)。

本项目采用 [MIT](LICENSE)；第三方依赖与 ABI 适配层声明见 [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md)。
