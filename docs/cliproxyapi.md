# CLIProxyAPI 接入

插件入口为 `cmd/cliproxy-plugin`，共享算法位于 `internal/fold`。
默认在 before-auth 折叠请求。按域名筛选和摘要校验均需显式启用。

## 域名与资源限制

在 `plugins.configs.codex-turn-fold` 下按需添加以下字段。它们仅适用于插件。

| 字段 | 行为 |
| --- | --- |
| `upstream_domains` | 折叠域名。省略时仅按模型筛选，`[]` 关闭折叠 |
| `compaction_guard_domains` | 摘要校验域名。省略时沿用 `upstream_domains`，`[]` 关闭摘要校验 |
| `max_request_bytes` | 原始请求体上限，对所有模型生效 |
| `max_processed_request_bytes` | 仅检查符合折叠条件的请求，包含尚未达到折叠阈值的请求 |
| `max_large_in_flight` | 限制至少 1 MiB 的并发请求数，占用至请求完成或取消。需要 schema 2+ 的生命周期回调与唯一请求 ID |
| `memory_limit_mib` | Go 运行时软内存目标，取值 0 至 4096 MiB。0 沿用运行时原设置 |

各数值默认 0。字节和并发限制为 0 时不限制，超出时分别返回 413 和 503。软内存目标无法约束宿主或 C 分配器的总用量。

域名列表只接受精确主机名（例如 `api.example.test`），忽略大小写及末尾根点。显式设置列表的功能在 after-auth 对每次尝试重新判断。两项列表均省略时，折叠和摘要预约都在 before-auth 执行。只启用摘要校验的路由保留原生历史，并继续执行原始请求上限和大请求并发限制。
配合脱敏插件时，应让脱敏步骤覆盖生成的归档。
域名匹配依赖 CLIProxyAPI v8.1.4 的原生 Codex 配置格式及所选索引。插件会读取工作目录下的
`config.yaml`（最大 2 MiB），在内存中用配置里的密钥和 API 地址计算匹配索引，仅缓存索引、主机名和文件状态。
无法识别所选目标时保留原始历史。客户端的 Host 头不参与匹配。更换宿主版本后请复验。

## 构建与安装

```bash
make plugin
```

构建需要 Go 1.26.10+、CGO 和 C 编译器。生成 `dist/codex-turn-fold.so`。
跨架构构建插件需要对应的 C 工具链；发行工作流在对应原生架构的 Linux runner 上使用 Debian Bookworm 构建。
macOS/Windows 插件不是当前提供的发行目标，不能将 Linux `.so` 当成这些平台的插件使用。

1. 根据宿主操作系统和架构选择插件包。
2. 将 `.so` 放入宿主实际使用的插件目录，容器部署需核对挂载。
3. 合并 [配置片段](../examples/cliproxyapi.yaml)，保留原有配置。
4. 按宿主部署方式重启或重新加载，并核对插件注册与受影响路径。

从源码构建时可写入来源标识和版本：

```bash
make plugin VERSION=0.2.4 PLUGIN_REPOSITORY=gnod-x/codex-turn-fold
```

默认来源为 `gnod-x/codex-turn-fold`，GitHub Actions 使用当前 `GITHUB_REPOSITORY`。
插件元数据版本和来源均不参与折叠算法。

## 原生摘要保护

当客户端通过普通 Responses 请求压缩历史时，可以启用插件的响应校验。
在 `plugins.configs.codex-turn-fold` 下填写客户端实际使用的压缩提示前缀。例如，提示以这句英文开头时可设为

```yaml
compaction_guard_prefix: "You are performing a CONTEXT CHECKPOINT COMPACTION."
```

默认空字符串关闭保护。前缀最多 4096 字节，区分大小写。插件按照 `enabled`、`models` 和 `skip_models` 筛选请求，
在折叠前检查 `input` 最后一项是否为用户消息，略去正文开头的空白后匹配前缀。保护与 `trigger_turns` 无关。
普通 SSE、独立程序和单独的 `/responses/compact` 接口不需要这项配置。

请配合要求交接目标、进度、验证证据和后续事项的中英文提示使用。插件对最后一条助手消息检查以上四类关键词、
至少 160 个可见字符，以及至少 24 个不同词或 45 个不同字母、数字或汉字。其他语言或更短的格式可能被拒绝。
完整 JSON 响应通过校验后原样返回。流式响应要求每条 `data:` 行承载一个 JSON 事件，支持跨块分片。
插件按字节数和 SHA-256 比较已出现的 delta、文本完成、内容块、消息和最终输出，每行最多 1 MiB，
助手正文合计最多 256 KiB，整条流没有累计字节上限。

通过校验后，插件发送最终助手消息的 `response.output_item.done` 和原始 `response.completed`，
保留响应 ID 和用量。只有完成事件时也能交付正文。无效摘要返回 `invalid_compaction_summary`，
中途断流可能只有缺少终态的错误。客户端遇到任一情况都应保留原历史。插件只记录原因和字节数，不补发模型请求。

宿主需提供唯一的请求 ID。插件最多同时跟踪 8 个摘要请求，缺少 ID 或槽位已满时返回 HTTP 503 和
`compaction_guard_capacity`。请求结束或取消时释放槽位，满额时清理超过一小时的残留记录。
热加载改变域名范围时，已预约的摘要继续校验，新请求按当前列表判定。重试选中其他域名时，插件重新判断保护范围并清理旧预约。

## 兼容性

本项目 vendor 的 SDK 为 CLIProxyAPI v8.0.42，C ABI 版本 1，JSON schema 上限 6。
默认只需要请求拦截接口。启用摘要保护时，宿主还须支持 schema 2 及以上的请求生命周期、流和完整响应回调。
更换宿主版本时需实际验证插件加载和回调顺序。
宿主镜像、CPU 架构和 glibc 都会影响插件兼容性。Bookworm 发行包用于 glibc 环境，不是 Alpine/musl 插件。

独立程序使用 CGO=0，不受插件 ABI 或宿主 glibc 约束。

## 验证

```bash
python3 scripts/verify_plugin.py --plugin dist/codex-turn-fold.so --output dist/plugin-abi.json
python3 scripts/verify_dual_mode.py --proxy dist/codex-turn-fold --plugin dist/codex-turn-fold.so --output dist/dual-mode.json
```

ABI 验证直接调用候选库的导出接口，使用合成数据检查配置、边界、归档稳定性和工具配对。
双模式验证启动独立程序和本地 mock 上游，与插件导出接口产生的请求逐字节比较。
这两项不等于所有 CLIProxyAPI 版本的实际加载验收。首次接入新宿主版本时应另外核对注册、before-auth 和 after-auth 顺序。

卸载时仅移除本插件配置分支和对应二进制，保留其他插件、认证和业务数据。
