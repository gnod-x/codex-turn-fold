# Third-party notices

The project is released under the MIT license in [LICENSE](LICENSE).
It originated as a local CLIProxyAPI request-interceptor plugin. The shared
folding implementation and standalone proxy are maintained in this repository.

The following third-party notices are retained in source distributions and
binary release archives:

| Component | Version / provenance | License |
| --- | --- | --- |
| CLIProxyAPI `sdk/pluginapi` and `sdk/pluginabi` | `github.com/router-for-me/CLIProxyAPI/v8` v8.0.42 | [MIT](docs/licenses/CLIProxyAPI-MIT.txt) |
| YAML v3 | `gopkg.in/yaml.v3` v3.0.1 | [MIT and Apache-2.0](docs/licenses/yaml-LICENSE.txt), [NOTICE](docs/licenses/yaml-NOTICE.txt), [Apache-2.0 text](docs/licenses/Apache-2.0.txt) |
| Go runtime and standard library | Go toolchain used for each build | [BSD-3-Clause](docs/licenses/Go-BSD-3-Clause.txt) |
| C ABI adapter scaffolding | Adapted from the local pii-filter plugin, derived from `helixnebulatech/cpa-plugin-pii-filter` and `rheodev/cpa-plugin-privacyfilter` | [MIT](docs/licenses/pii-filter-MIT.txt) |

Vendored dependency sources retain their original notices. Standalone binaries
link YAML v3 and the Go standard library; they do not link the CLIProxyAPI SDK.
Plugin binaries additionally link the two CLIProxyAPI SDK packages.
