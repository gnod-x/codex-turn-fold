# 发布与验收

发行版本从 `0.2.0` 开始。
正式仓库为 <https://github.com/gnod-x/codex-turn-fold>，模块路径为 `github.com/gnod-x/codex-turn-fold`。
独立程序版本和插件来源元数据均在构建时注入；从源码构建与发行包不需要 CLIProxyAPI 服务运行。
构建显式使用 `-buildvcs=false`，避免容器挂载源码时 Git 所有权检查影响编译；发行提交通过 Git 标签和 GitHub 工作流记录追溯。

## 本地验收

```bash
make check
make all
CGO_ENABLED=0 go test -mod=vendor -timeout 90s ./...
python3 scripts/verify_plugin.py --plugin dist/codex-turn-fold.so --output dist/plugin-abi.json
python3 scripts/verify_dual_mode.py --proxy dist/codex-turn-fold --plugin dist/codex-turn-fold.so --output dist/dual-mode.json
```

需要 Go 1.26.10+、C 编译器和 Python 3，网络不是测试依赖。
测试使用 `httptest`、本地 mock 和合成对话，不访问外部模型、不读取任何生产配置。
Windows/macOS 的交叉编译只能证明可编译，运行行为需要相应平台上的实际验收。

测试覆盖：

- 固定归档、80/144/145 轮边界、`trigger_bytes` 的 30/35/45 块稳定性与模式切换、模型白名单及排除列表。
- 工具调用/结果和孤立输出处理、旧 reasoning、图片占位及 UTF-8 截断。
- 上游 URL 前缀映射、模型发现、compact 透传和原始错误状态。
- 本地与上游鉴权隔离、正文限额、并发过载、压缩请求和 WebSocket 边界。
- SSE 首帧在上游结束前送达、终止事件与 trailer，以及下游断开后的上游取消。
- 插件 C ABI 和独立可执行文件的出站请求字节一致性。
- 插件可选摘要保护的注册、长流交付、空摘要拒绝、普通 SSE 透传及热加载时的请求状态。
- 研究和架构摘要的验证词汇、600 可见字符边界、多语言诊断与按配置文件状态去重的无敏感信息路由告警。

## 本地打包

```bash
python3 scripts/package_release.py --kind standalone --os linux --arch amd64 --version v0.2.5 --binary dist/codex-turn-fold
python3 scripts/package_release.py --kind plugin --os linux --arch amd64 --version v0.2.5 --binary dist/codex-turn-fold.so
```

生成 `.tar.gz` 或 Windows `.zip` 以及相邻的 `.sha256` 文件。
脚本只从显式白名单收集二进制、文档、配置示例和许可证，不扫描工作目录寻找配置或凭据。

## GitHub

发布前完成上述验收，并确认已获得仓库维护者的发布授权。检查已暂存的发行文件后执行以下步骤。

```bash
git diff --cached --check
git commit -m "Release standalone proxy and CLIProxyAPI plugin"
git push -u origin main
git tag -a v0.2.5 -m "codex-turn-fold v0.2.5"
git push origin v0.2.5
```

`.github/workflows/ci.yml` 执行离线依赖的检查、构建及 ABI 验证。
`.github/workflows/release.yml` 在 tag 上先验证，再生成 6 个独立程序包和 2 个 Linux 插件包，原生验证两种架构的插件 C ABI，收集 SHA-256 校验值并创建 draft release。
手动运行发行工作流可只检查打包；只有 `v*` tag 才创建 draft。
检查 draft 的版本、来源元数据和文件，并下载核对 `SHA256SUMS` 后，再在 GitHub 发布。

CI 不把平台交叉编译写成跨平台运行验收，也不承诺任意宿主版本或任意上游都兼容。
构建版本可由 `VERSION` 覆盖；更新默认版本时同时更新 `internal/buildinfo/version.go`、插件默认版本、Makefile 和 CHANGELOG。
