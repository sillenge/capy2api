# 开发指南

默认服务入口为 `cmd/capy-proxy`。`internal/gateway/` 负责 Capy2api 反代和原生管理接口，`admin/` 为唯一控制台，`internal/pool/` 负责管理员会话、SQLite、注册和登录任务。`panel.RegisterAPI` 复用固定路由：`/admin/api/gateway/*` 走后台会话及 CSRF，`/panel/api/*` 仅供使用主密钥的兼容客户端调用。`admin/js/inventory.js` 合并两类记录并区分操作路径，`admin/js/gateway.js` 渲染仪表盘与运维页面。`internal/pool/managed.go` 在事务提交后同步账号及密钥摘要；网关不直接访问 SQLite，不启动旧版账号调度器。`cmd/migrate` 只用于显式导出，不是启动前提。执行 `npm test` 验证网关和管理后台，`npm run test:preview` 检查 Chrome 页面交互。

## 以下仅适用于旧版 cmd/legacy

语言优先级：**Go → Python → JavaScript**。

- Go 是唯一的服务端运行时：启动入口、管理 API、管理员认证、共享号池、密钥与限额、账号调度、心跳、登录、邮箱 IMAP、JWT、设备注册、账号接口、工具调用、SSE 和设备 WebSocket 通道都在 `cmd/` 与 `internal/` 中实现。
- Python 只用于离线的 Linux/无桌面启动验证，不进入服务请求链路。
- JavaScript 只保留 `admin/` 管理页、`internal/register/preview.html` 分步演示页、`internal/register/signup.js` 注册测试脚本，以及 `test/` 下开发期测试驱动和本地 fixture。不要把 Node.js、npm 或 JavaScript 运行时加入部署路径。

## 架构与改动边界

- **HTTP 入口**：`internal/server` 只分流管理 API、管理页静态资源与 OpenAI 兼容网关，并提供通用响应编码；不读取号池数据，也不处理账号状态。管理 API 与 OpenAI 错误响应保留各自的 JSON 格式。
- **路由与鉴权**：`admin_http.go` 注册路由。只有会话状态、首次设置和登录使用公开注册；管理写请求统一校验来源，其余路由必须登录，写请求还须校验 CSRF。网关密钥校验独立于管理会话；读取完对话请求体之后须重新校验密钥。
- **业务与持久化**：网关处理 HTTP 和 SSE，`scheduler.go` 管理调度、限额与工具归属；`admin_login.go` 负责登录 API，登录队列不依赖 HTTP 响应对象。`database.go` 管理 SQLite 事务与按版本刷新的配置缓存，`migration.go` 负责建表和一次性旧数据导入。`Store` 在写事务里保留 v1 文档的未知字段。请求记录只存 SQLite，后台从同一查询生成汇总和明细。登录子进程通过私有管道返回凭据，主进程把凭据与号池记录一起提交，不写暂存文件。数据库写入不使用文件锁；运行和账号任务仍独立互斥。部署不需要独立数据库服务。

## 管理页维护

- `admin/app.js` 负责启动、协调刷新与页面事件。`admin/js/` 使用浏览器原生 ES 模块。`api.js` 统一请求，`state.js` 保存跨页面状态，`overview.js` 负责轮询，`ui.js` 提供共用控件。账号、批量导入、任务、密钥、代理、用量和邮箱逻辑放在对应模块，邮箱子模块由 `js/mailbox/workspace.js` 组装。
- 新 JS 模块既要从入口或功能模块导入，也要在 `internal/server/assets.go` 的 `adminScripts` 中登记。不要改成公开整个目录。HTML 和 CSS 片段分别放在 `admin/views/`、`admin/styles/`，在 `index.html` 或 `style.css` 用 `{{template "文件名"}}` 按顺序引用。模板只组装静态资源，不接收请求或业务数据。
- 资源在 Go 启动时读入，修改后重启；改过 Go 文件（含白名单）先运行 `./build.sh`。部署时同步整个 `admin/`，不要只复制三个入口文件。浏览器测试使用真实 Go 服务的静态资源与模拟 API，不直接打开模板文件。

## 模块与验证

所有测试统一放在 `test/`。账号导入的本地演练由 `test/_go/register/protocol_test.go` 中的 `TestLocalDrill` 在内存中运行。Go 包内测试按 `test/_go/<包名>/*_test.go` 存放，包名与 `internal/<包名>` 一致。`test/go_test.go` 通过 Go 的 `-overlay` 将测试编入对应包，不复制源码，也不需要公开内部成员。`_go` 前缀避免 Go 将这些文件当作独立包编译。运行 `go test ./...` 验证全部包，或用 `go test -v ./test -run TestInternal/pool` 单独验证号池。集成测试入口放在 `test/`；管理端场景在 `test/admin/`，Chrome 交互用例在 `test/preview/`，共用样例在 `test/fixtures/`。

| 位置 | 职责 | 对应测试 |
| --- | --- | --- |
| `start.sh` / `build.sh` | 唯一启动入口 / 独立 Go 构建 | `python3 test/test-linux.py` |
| `cmd/capy-proxy` / `internal/pool/config.go` / `runtime*.go` | 配置、依赖组装、子进程监督、退出清理 | `go test ./...` / `node test/test-pool.mjs` |
| `internal/server` | 三类 HTTP 入口分流、静态资源白名单和 JSON 响应 | `go test ./test -run TestInternal/server` |
| `internal/pool/gateway.go` / `stream.go` / `telemetry.go` | 密钥校验、OpenAI 兼容请求、SSE 转发与请求指标采集 | `go test -race ./...` / `node test/test-pool.mjs` |
| `internal/pool/scheduler.go` / `routing_snapshot.go` / `warm_pool.go` / `cold_pool.go` / `warm_wait.go` / `store.go` | 分组快照、调度、限额、工具归属、常驻与等待、号池事务更新 | `go test -race ./...` |
| `internal/pool/database.go` / `migration.go` / `usage.go` | SQLite 迁移、凭据和配置存储、请求记录保留与统计 | `go test -race ./...` |
| `internal/pool/models.go` / `prompt*.go` | 模型目录、完整模型 ID、提示词拼装、标题和 UTF-16 限制 | `go test ./...` / `node test/test-pool.mjs` |
| `internal/pool/admin*.go` / `vault.go` | 管理路由、管理员会话、密钥加密、账号设置 | `go test ./...` / `node test/test-admin.mjs` |
| `internal/pool/login*.go` | 登录队列、子进程协议、会话和设备入池 | `go test ./...` / `node test/test-admin.mjs` |
| `internal/pool/mailbox*.go` | IMAP 读取、授权刷新和邮箱配置 | `go test ./...` / `node test/test-admin.mjs` |
| `internal/pool/local_files.go` / `runtime_status.go` | 私有运行文件、进程锁、按变化更新状态快照 | `go test ./...` |
| `internal/pool/account_*.go` / `capy_jams.go` / `device_*.go` | 账号接口、Capy 线程和工具任务、Git/worktree | `node test/test-pool.mjs` |
| `internal/pool/tunnel*.go` | WebSocket 设备通道、流控、心跳和二进制帧 | `go test ./...` |
| `admin/` | 管理网页静态资源和交互 | `node test/test-admin.mjs` / `npm run test:preview` |

提交前运行：

```sh
./build.sh
go test -race ./...
go vet ./...
python3 test/test-linux.py
node test/test-pool.mjs
node test/test-admin.mjs
git diff --check
```

也可以运行 `npm test` 一次执行构建、Go 竞态检测、静态检查和三组集成测试。

调度基准（从仓库根目录运行）：

```sh
go test -overlay=test/pool-benchmark.json -run='^$' -bench='^BenchmarkPoolScale$' -cpu=4 -benchtime=350ms -count=1 ./internal/pool
```

在临时 SQLite 中分别创建 200、1,000、5,000 个账号，固定 30 个模拟常驻账号。`Acquire` 测量并行调度及释放，不含网关鉴权和网络；`Reconcile` 测量配置及运行状态未变时的监督循环；`Overview` 测量没有凭据及历史用量的管理总览及 JSON 编码。结果不代表真实上游的首字时间或可同时运行的子进程数。`node test/test-pool.mjs` 另用真实子进程和本地假上游验证千账号目录下的按需唤醒与回收。

修改管理页后，另运行 `npm run test:preview`（构建后执行 `node test/test-import-preview.mjs`）。该测试用本地 Chrome 和模拟 API 验证主题切换、会话清理、设置、邮箱、批量导入和任务交互；默认运行 `google-chrome`，可用 `CAPY_TEST_CHROME` 指定浏览器路径。

Node.js 22.13+（测试使用 `node:sqlite`）仅用于上述开发测试驱动；部署服务器可以完全没有 Node.js、npm 和 Python。测试使用临时数据目录与本地假上游，不要提交真实账号、设备 ID、Cookie、JWT、设备令牌、密钥、日志或邮箱授权。

## 迁移完成标准

1. `start.sh` 是唯一公共启动入口，且只执行 `bin/capy-proxy` 或 `CAPY_PROXY_BIN` 指定的 Go 二进制。
2. Go 二进制通过 `--role=account`、`--role=worker`、`--role=login`、`--role=register` 启动自身的内部角色；这些角色不是公共命令，也不依赖 Node.js。
3. `PATH` 中没有 `node` 时，空号池服务仍能启动、提供管理 API 并正常退出；旧的单账号入口、浏览器登录入口和 Node 服务文件必须不存在。
4. 旧数据首次启动导入 SQLite：现有 v1 `pool.json`、管理员密码、密钥哈希/密文、账号会话、设备身份和邮箱凭据仍可使用。刷新账号会话时必须保留未知字段。
5. 心跳异常只增加失败评分并降低调用优先级，不会让账号退出调度，也不删除账号、凭据或密钥；连续 5 次心跳失败仍会标记登录失败并停用，失败评分不影响该连续计数。

修改设备通道时，必须保持：数据帧 `streamId` 非零、每帧不超过 64 KiB；连接级 2 MiB 与单流 256 KiB 窗口；每个收到的数据帧回流级和连接级 credit；先 `response` 后数据、最后 `close`；定期主动 ping 并响应 pong。默认只监听回环，未匹配到客户端工具时不得回落到服务器执行命令或任意读写文件。
