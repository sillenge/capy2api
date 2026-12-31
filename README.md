# Capy-Proxy

Capy-Proxy 是一个可自托管的第三方 Capy API 网关。它内置 Capy2api，兼容 OpenAI Chat Completions、OpenAI Responses 和 Anthropic Messages 接口，支持流式输出。通过 `/admin` 管理账号、分组、访问密钥、限流和用量。

## 参考
本项目参考了其他项目：
https://github.com/ThanatosXingYu/Capy2Api

https://github.com/B1NXiN/Capy-Proxy

https://github.com/t508708/icloud-mail

## 免责声明

- 本项目不是 Capy 官方产品或 API，与 Capy、OpenAI、Anthropic 及相关模型提供商无隶属、合作或背书关系。API 兼容仅指接口格式，不代表官方支持。
- 请仅使用你有权使用的账号、凭据和数据，并遵守适用法律及上游服务条款。请勿用本项目绕过访问控制、地区限制或服务额度，也不要转发未经授权的数据。
- 本项目按 [MIT 许可证](LICENSE)「按现状」提供，不作任何保证。上游接口、模型、额度、计费和地区可用性可能变化；部署前请自行评估风险并保护账号、密钥和用户数据。
### 风险
本项目仅作为技术探讨，学习研究使用，使用本项目可能导致封号和其他风险，所有行为均为使用者自发行为，与作者无关，作者不会为使用者的风险承担责任。

## 功能
本项目测试时仅使用了outlook和hotmail邮箱，并不保证其他邮箱也能够正常使用
### 自动化注册
自动化注册功能需要图形化界面和开源项目ant-browser的支持，直接运行会报错。命令行注册功能尚未经过验证，需要通过cloudflare认证后再进行尝试。
### 自动登录功能
支持批量导入账号，如果你导入的是四段式邮箱，那么仅将邮箱密码作为登录密码使用。否则请导入账号密码
### 号池
密钥仅能使用一个号池中的所有账号，
### 代理
如需代理，可以尝试IP代理池
### 开发者模式
启动开发者模式后将多出两个选项
邮箱管理：邮箱管理功能非常简陋，仅用于收件测试
注册测试：开发时用于单次自动化注册的测试

## 快速开始

在 Linux 上从源码构建需要 Go 1.24+：

```sh
./build.sh
./start.sh
```

1. 首次启动时，打开终端输出的一次性链接，设置管理员密码。之后访问 `http://127.0.0.1:8787/admin` 登录。
2. 在「账号管理」添加有权使用的 Capy 账号，在「访问密钥」为相应的直连池、分组或账号创建客户端密钥。不要分发网关主密钥。
3. 在客户端填写基址 `http://127.0.0.1:8787/v1`。如果客户端会自动追加 `/v1`，则只填 `http://127.0.0.1:8787`。模型请填写 `/v1/models` 返回的完整 ID（`provider/model`），不要省略提供商前缀。

设置 `CAPY_CLIENT_KEY` 为签发的客户端密钥后，可验证模型列表：

```sh
curl -fsS http://127.0.0.1:8787/v1/models \
  -H "Authorization: Bearer ${CAPY_CLIENT_KEY}"
```

在另一个终端运行 `./start.sh stop` 可停止服务，或用 `./start.sh restart` 重启。忘记管理员密码时，先停止服务，再在同一数据目录配置下运行 `./reset-admin-password.sh`。

## 配置与部署

- **网关配置**：首次启动会生成 `data/gateway/config.json`，字段见 [配置示例](config.example.json)。升级前先停机并备份整个 `data/`。不要提交本地配置、数据库、账号凭据或日志。
- **出站代理**：启动时优先使用 `HTTP_PROXY` / `HTTPS_PROXY`，其次使用 `ALL_PROXY`；都未设置时，在 Linux 上尝试继承 GNOME 的手动系统代理（例如 Clash 的「系统代理」），并保留跳过代理的地址。修改系统代理地址后需重启网关；`CAPY_SYSTEM_PROXY=off` 可关闭自动继承。不支持 PAC 或自动读取桌面代理密码；需要认证时请显式设置代理环境变量。
- **设备连接**：对话需要账号关联的 Capy 设备在线。可让外部设备保持在线，或在网关配置中启用 `device_tunnel.enabled` 后重启，由网关连接已注册的设备。使用隧道时请隔离工作目录，并保持 `device_tunnel.allow_bash` 关闭。
- **Docker**：运行 `./deploy-docker.sh`，默认发布到宿主机 `127.0.0.1:8787`，并持久化 `data/`。需要远程访问时，建议通过 SSH 转发管理页面，或为 API 配置 HTTPS 反向代理；不要直接公开 `/admin`。

## 快速排障

| 现象 | 检查项 |
| --- | --- |
| `401 invalid_api_key` | 确认使用完整、已启用的客户端密钥，而非管理页显示的脱敏前缀。 |
| 能列出模型，但对话返回 `no available capy account` | 检查密钥对应的直连池、分组或绑定账号是否有可用账号和在线设备。`/readyz` 只反映全局就绪状态。 |
| `region_unsupported` | 上游不允许在当前地区使用该模型。请选择该地区可用的模型。 |
| sub2api 连接被拒绝 | 容器的 `127.0.0.1` 不是宿主机；检查桥接脚本是否仍在运行。 |

## 开发与许可

`npm test` 运行构建、Go 竞态检测、静态检查及本地集成测试。详见 [开发指南](CONTRIBUTING.md)；其中标注为旧版的内容仅适用于 `cmd/legacy`。

本项目采用 [MIT 许可证](LICENSE)。
