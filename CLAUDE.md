# codex-turn-fold 开发契约

本项目将 Responses 历史折叠实现为两种入口：独立 HTTP/SSE 代理，以及 CLIProxyAPI C ABI 插件。两者必须调用 `internal/fold` 的同一套确定性算法，保持固定归档前缀、原生尾部、工具配对及 UTF-8 截断的回归覆盖。

## 边界

- 独立代理只依赖 Go HTTP 标准库与 YAML 配置库，使用 `CGO_ENABLED=0` 构建；运行时不依赖 CLIProxyAPI。
- 插件位于 `cmd/cliproxy-plugin`，使用 vendored CLIProxyAPI SDK，以 `CGO_ENABLED=1 -buildmode=c-shared` 构建；CLIProxyAPI 负责其生命周期和鉴权。
- `compaction_guard_prefix` 仅用于插件，默认关闭。按模型和末尾用户消息匹配，校验 JSON 和 SSE 摘要。回归须覆盖长流、终态消息补全、坏摘要拒绝、热加载和取消清理。普通响应保持透传。
- 代理仅在 POST Responses 请求的完整 `input` 数组上折叠，不调用模型生成摘要。其余 API 请求透传，SSE 不缓冲、不自动重试。
- 默认只监听回环地址。独立代理支持从环境变量读取上游密钥及可选的本地访问密钥；凭据、请求正文和原始上游错误不得写入日志。
- 公共仓库不得包含生产配置、OAuth、真实对话、本机绝对路径、运行日志或生产二进制。
- 正式公开仓库为 `gnod-x/codex-turn-fold`，模块路径为 `github.com/gnod-x/codex-turn-fold`；内部导入、版本注入和插件来源元数据须与仓库一致。

## 验证与发布

- 依赖已 vendor，可使用 Go 1.26.10+ 离线构建。先执行 gofmt、go vet 和 race 测试，再构建独立程序和插件。
- 验证必须包含真实 HTTP mock 上游的 SSE 首帧及时送达、断连取消、鉴权隔离、路由映射、输入限额及两个入口输出一致性。
- 外部模型探测不属于离线验收；现役 8086/8317 部署不属于本项目构建步骤。
- 生成物写入任务临时目录或被忽略的 `dist/`。发布包携带许可证和依赖声明，GitHub Actions 在 tag 上产出发行文件。
- 原始实现来源为现有本地维护插件；第三方 SDK、YAML 和 ABI 适配层的许可证声明必须保留。
- 仅在用户明确授权发布时提交、推送、创建远端仓库或发布版本。版本、插件来源、CHANGELOG 与双语行为说明必须保持一致；部署参数不作为所有用户的公共默认值。
