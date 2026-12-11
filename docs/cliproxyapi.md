# CLIProxyAPI 接入

插件入口为 `cmd/cliproxy-plugin`，共享算法位于 `internal/fold`。
它实现 CLIProxyAPI `RequestInterceptor`，只在 before-auth 返回替换正文，after-auth 不改请求。
这样独立的 after-auth PII 插件仍能处理已经变成归档文本的旧工具参数和输出。

## 构建与安装

```bash
make plugin
```

构建需要 Go 1.26.10+、CGO 和 C 编译器。生成 `dist/codex-turn-fold.so`。
跨架构构建插件需要对应的 C 工具链；发行工作流在对应原生架构的 Linux runner 上使用 Debian Bookworm 构建。
macOS/Windows 插件不是当前提供的发行目标，不能将 Linux `.so` 当成这些平台的插件使用。

1. 根据网关操作系统和架构选择插件包。
2. 将 `.so` 放入网关实际使用的插件目录，容器部署需核对挂载。
3. 合并 [配置片段](../examples/cliproxyapi.yaml)，保留原有配置。
4. 按网关部署方式重启或重新加载，并核对插件注册与受影响路径。

从源码构建时可写入来源标识和版本：

```bash
make plugin VERSION=0.2.1 PLUGIN_REPOSITORY=gnod-x/codex-turn-fold
```

默认来源为 `gnod-x/codex-turn-fold`，GitHub Actions 使用当前 `GITHUB_REPOSITORY`。
插件元数据版本和来源均不参与折叠算法。

## 兼容性

本项目 vendor 的 SDK 为 CLIProxyAPI v8.0.42，C ABI 版本 1，JSON schema 上限 6。
注册时与宿主协商 schema；宿主必须实现 C ABI 插件加载和请求拦截。
原实现的历史部署宿主为 v8.1.4 系列；版本号接近不能替代候选二进制的实际加载验证。
网关镜像、CPU 架构和 glibc 都会影响插件兼容性。Bookworm 发行包用于 glibc 环境，不是 Alpine/musl 插件。

独立代理使用 CGO=0，不受插件 ABI 或网关 glibc 约束。

## 验证

```bash
python3 scripts/verify_plugin.py --plugin dist/codex-turn-fold.so --output dist/plugin-abi.json
python3 scripts/verify_dual_mode.py --proxy dist/codex-turn-fold --plugin dist/codex-turn-fold.so --output dist/dual-mode.json
```

ABI 验证直接调用候选库的导出接口，使用合成数据检查配置、边界、归档稳定性和工具配对。
双模式验证启动独立代理和本地 mock 上游，与插件导出接口产生的请求逐字节比较。
这两项不等于所有 CLIProxyAPI 版本的实际加载验收。首次接入新网关版本时应另外核对注册、before-auth 和 after-auth 顺序。

卸载时仅移除本插件配置分支和对应二进制，保留其他插件、认证和业务数据。
