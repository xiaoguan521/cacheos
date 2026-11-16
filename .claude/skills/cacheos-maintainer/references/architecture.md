# 架构地图

## 1. 组件与职责

| 程序 | 入口 | 运行位置 | 职责 |
|---|---|---|---|
| `sycache-server` / `sycache-sentinel` / `sycache-cli` / `-benchmark` / `-check-rdb` / `-check-aof` | `dataplane/` 构建产物 | 每台缓存主机 | 数据面：单机、主从、哨兵、原生集群；工具参数与上游一致 |
| `sycache-agent` | `cmd/sycache-agent` | 每台缓存主机 | 主动连控制台；实例生命周期、参数变更状态机、指标采集、备份、迁移；经 Unix Socket 访问本机实例 |
| `sycache-wrapper` | `cmd/sycache-wrapper` | 每台缓存主机，root | agent 唯一的提权入口（只有 4 个子命令） |
| `sycache-console` | `cmd/sycache-console` | 客户内网 | Web 控制台 + API + gRPC 网关 + 变更编排 + 内置 CA + 审计 + License |
| `sycache-ctl` | `cmd/sycache-ctl` | 运维机 | 只读命令行，经开放 API（`CACHEOS_URL` / `CACHEOS_TOKEN`）查询状态 |

安装布局（以 `deploy/` 与 `dataplane/packaging/` 为准）：

- 数据面：`/home/atwasoft/sycache`（`bin/`、`versions/<版本>/`、`instances/<端口>/` 含 `sycache.conf`、`users.acl`、`MANIFEST`）。仓库里没有 `home1`。
- agent / wrapper / 控制台：`/usr/bin`、`/usr/libexec/sycache`、`/etc/systemd/system/sycache-*.service`、`/etc/sudoers.d/sycache-agent`。
- 状态目录：`/var/lib/sycache-agent`、`/var/lib/sycache-console`（`CACHEOS_DATA`）。
- 端口：控制台 `8443`（默认只绑 127.0.0.1）、agent gRPC `9443`、实例端口 4–5 位数字（控制台分配）。

## 2. 控制台内部（`internal/console/`）

| 包 | 做什么 |
|---|---|
| `api` | gin 路由与处理器，前缀 `/api/v1`。路由注册集中在 `server.go`；`core.go` 登录 / 授权 / 二次验证；`cache.go` 主机、部署单元、备份、迁移、账号；`packages.go` 引擎包上传；`tokens.go` 开放 API 令牌与接口说明；`security.go`、`ldap.go`、`oidcapi.go` 等 |
| `orch` | **变更编排**：创建、参数变更、升级、扩缩容、哨兵操作、重分片、再均衡、回滚、恢复。变更是带步骤的状态机，见 §4 |
| `store` | GORM 模型（`model.go`）+ gorm/gen 生成的类型安全查询（`query/`，**生成物，提交进仓库**）+ gormigrate 迁移（`migrations.go`）+ 锁 |
| `gateway` | gRPC `AgentGateway` 服务端：agent 注册（一次性令牌 + CA 指纹）、双向流、心跳与指令下发 |
| `pki` | 内置 CA，给 agent 签 mTLS 证书 |
| `licsvc` | 控制台侧授权服务：安装 ID、主机指纹、时钟回拨检测、License 导入与状态 |
| `backup` / `backupstore` | 加密备份与恢复；存储后端：本地目录（可挂 NFS）与 S3 兼容（SigV4） |
| `alerts` | 内置告警规则（节点离线、证书到期、配置漂移等）与 IM 通道 |
| `ha` | 控制台主备高可用（多台共用同一个 PostgreSQL） |
| `oidc` / `secpolicy` | OIDC 登录；账号安全策略（口令复杂度、锁定等，等保 2.0 三级） |

共用基础包 `internal/pkg/`：`audit`（只增审计日志，哈希链）、`crypto`（argon2id、字段加密）、`secretbox`（本机密钥 AES-256-GCM 加密敏感字段）、`textdiff`、`sm2cert`（国密）。

数据库：默认 SQLite（`<data>/console.db`），生产可用 PostgreSQL（`CACHEOS_DB=postgres://...`）。**两种后端都要兼容**，迁移测试覆盖两者。

### 中间件语义（`api/server.go`）

写新路由前必须理解这几个：

- `role(min)`：角色由低到高 viewer / auditor / developer / releaser / operator / admin。viewer、auditor 只读；developer 可预检参数；releaser 可执行参数变更与升级；operator 管理主机与部署单元；admin 管账号与授权。
- `s.writable`：授权为 EXPIRED / INVALID / UNLICENSED 时返回 423 `LICENSE_READ_ONLY`。**挂在新增和变更类操作上；启停、故障切换、删除单元、导入 License 不挂**（授权失效不得影响已有实例）。
- `s.stepUp`：用户启用了 TOTP 时，要求请求头 `X-TOTP-Code` 带新鲜验证码。凡是影响可用性的操作（创建、切换、删除、备份恢复）都要挂。
- `s.requireTOTP`：Web 命令行额外要求必须已启用 TOTP（fail-closed）。
- `s.feature(f)`：授权不含某功能返回 402。
- 所有写请求要带请求头 `X-Requested-With: cacheos`（CSRF 防护）。
- 审计：`s.audit(c, action, objType, objID, detail)`；detail 里**不放口令、参数值、返回值**。

## 3. agent 与 wrapper（`internal/agent/`、`internal/wrapper/`）

| 包 | 做什么 |
|---|---|
| `agent/conn` | 与控制台的 gRPC 长连接；分发指令（Create / Params / Action / SwitchVersion / ExecCommand / 备份 / 迁移 …）；**指令签名与防重放校验**；收到 License 后做独立的授权校验 |
| `agent/instance` | 实例管理核心：渲染配置、创建、参数变更状态机、状态采集、备份恢复、迁移、预检（内存 / 磁盘 / 端口）、扩展模块加载 |
| `agent/resp` | 访问本机实例的最小 RESP2 客户端（经 Unix Socket） |
| `agent/collect` | 主机指标与内核参数体检 |
| `agent/engineupdate` | 数据面升级包的**安全安装**：验签、校验、解包到版本目录 |
| `agent/selfupdate` | agent 自升级：同一种签名包，只重启 agent 进程 |
| `wrapper` | 提权入口。子命令白名单、端口与版本正则、实例目录必须是真实目录（非软链）、注入测试 |
| `webcli` | Web 命令行的 argv 校验与拒绝清单 |
| `cmdsig` | 控制台→agent 指令的 ed25519 签名、30 秒时钟偏差、cmd_id 去重窗口 |

关键行为（改之前先理解）：

- **引擎安装在 wrapper 里**（`engineupdate.Install` 以 root 运行），不在 agent 进程里。
- **agent 自升级后以退出码 0 退出，靠 systemd 重新拉起**（`selfupdate.MaybeExec` 在启动时 exec 暂存的新版本）。所以 agent 的 systemd 单元必须是 `Restart=always`。
- **控制台的"升级 agent"只替换 agent 二进制**，不会替换 wrapper 和 systemd 单元。涉及这两者的修复必须用新版 DEB/RPM 或重跑 `deploy/install-agent.sh`。
- **实例与 agent 靠 `sycache` 组共享文件**：实例（用户 `sycache`）写 `dump.rdb`、`sycache.conf`、`sycache-sentinel.conf`，agent（用户 `sycache-agent`，同属 `sycache` 组）要读它们（备份读 RDB，参数变更在 `CONFIG REWRITE` 后读配置算哈希）。所以实例单元 `UMask=0027`，agent 写给引擎读的文件用 `0640`。改任何一边的 umask / 文件模式前先想清楚这条契约（`pitfalls.md` 第 28 条）。
- **哨兵的 ACL 有两套**：数据节点上的 `sycache-sentinel` 账号（`DataSentinelRules`，只给 `__sentinel__:hello` 频道），以及哨兵实例自己的账号（`SentinelRules` 给 agent 管理用；`PeerSentinelRules` 给对端哨兵互相认证与投票用）。哨兵故障转移失败时先查这三处（`pitfalls.md` 第 29、30 条）。
- agent 状态采集会上报集群节点 ID 与槽位（`clusterSelf`），控制台的再均衡预览依赖它们。
- agent 单元**不能**启用会触发 `NoNewPrivileges` 的沙箱选项（wrapper 靠 sudo 提权），有 `internal/wrapper/packaging_test.go` 防回退。

## 4. 变更编排（`orch`）

操作记录状态：`PRECHECKED → (可选 APPROVED) → APPLYING → APPLIED | FAILED | ROLLED_BACK`，滚动重启超时进入 `PAUSED`，由 releaser 续跑。

- 申请人与审批人不得为同一人（启用审批时）。
- 步骤（`Step`）记录每个实例的 `ok | failed | skipped | pending_restart | rolled_back`；操作可跨进程重建并续跑（`recovery.go`）。
- 参数热生效走 `CONFIG SET` + `CONFIG REWRITE`；不可热改的参数走滚动重启：先从节点后主节点，等复制链路 up 且偏移追平再继续（规格书 6.3 / 6.4）。
- 创建与参数变更有数据安全门：`maxmemory` 至少高于 `used_memory` 10%，持久化目录剩余空间按重写双副本检查。
- 创建请求由 `createreq.go` 统一构造，主从 / 哨兵 / 集群的"从节点等主节点就绪""迁槽锁"等不变量放在 orch，不要散到 API 层。

部署单元四种形态：`standalone | replication | sentinel | cluster`。主从至少需要 2 台不同主机；单主机创建会得到 `NO_HOSTS`。

## 5. 授权与签名

**License**（`internal/license`，控制台侧 `licsvc`）：

- 状态：`VALID → EXPIRING → GRACE → EXPIRED`，另有 `INVALID`（验签失败 / 绑定不符 / 吊销 / 时钟回拨 / 维保过期）和 `UNLICENSED`。
- `Writable()` 只在 VALID / EXPIRING / GRACE 为真。EXPIRED 下控制台只读，但**启停、故障切换、删除、导入 License 可用**；agent 侧另有一道独立校验，收到的 License 过期时拒绝 Create / Params / SwitchVersion，**不拦启停**。
- 数据面实例进程本身不校验授权，授权失效不停实例（CLAUDE.md 红线，规格书 10 节）。
- 功能由 License 的 `features` 列表决定（`features.go`），版本名（trial / standard / xinchuang / enterprise）只用于展示。
- 构建标签：**正式版本用 `-tags release` 构建，不含演示密钥**；非 release 构建内置演示密钥（`keys_demo.go`，私钥在 `demo/keys/`，不提交）。CI 端到端测试用 `ciKey` ldflags 注入临时公钥（见 `real-host-verification.md`）。

**升级包签名**（`internal/pkgsig`）：引擎包与 agent 自升级包都要验签。正式公钥内置在 `keys.go`（`etos-pkg-2027` 与备用 `-b`），私钥只在离线签名机。签名绑定 name / version / arch（amd64 | arm64）/ variant（standard | gm）。

## 6. 前端（`web/`）

- Vue 3 + TypeScript + Vite。控制台在 `web/src`，门户在 `web/src-portal`；接口调用一律经各自 `api/client.ts`，页面里不直接用 axios。
- 构建产物 `web/dist` 由 `web/embed.go` 内嵌进 `sycache-console`，**改前端后要重新构建才会出现在二进制里**。
- 页面在 `web/src/views/`（Units、UnitDetail、Hosts、Operations、Backups、Migrate、Cli、Diagnose、Keys、Alerts、Audit、System …）。
- 端到端验收：`web/e2e/ui-acceptance.cjs`。前端没有单元测试框架，是已知缺口。
- 界面和前端日志不得出现口令、私钥、实例口令；Web 命令行的参数值与返回值也不得写入前端日志。

## 7. 数据面（`dataplane/`）

| 路径 | 作用 |
|---|---|
| `UPSTREAM` | 上游 Valkey 版本与提交哈希锁定（当前 9.1.3） |
| `versions.yaml` | **产品版本的唯一来源**：产品版本 → 上游版本 + 已合入补丁；`current` 必须等于要发布的版本 |
| `rename/rename.py` | 改名规则，生成 patch 的唯一来源 |
| `patches/` | `0001-sycache-rename.patch`（生成物）；`1xxx-cve-YYYY-NNNNN.patch`（原样 backport 的上游安全修复，每个 CVE 一个，单独评审） |
| `build-sycache.sh` / `build-compat.sh` | 构建 / 兼容构建（glibc 2.17 容器 + 静态 OpenSSL） |
| `packaging/` | systemd 单元、sysctl、logrotate、DEB / RPM / 模块包脚本、默认配置生成（`make-conf.sh`） |
| `modules/` | 扩展模块（json / search / bloom）的清单、patch、许可收集、构建 |

`internal/paramcat/catalog_gen.go` 是**参数目录**（类型、范围、默认值、是否需重启，全部取自上游 `config.c`），由 `scripts/gen-paramcat.py <上游源码目录>` 生成；哪些参数开放给控制台改由该脚本里的 `EXPOSED` 人工维护。

## 8. 扩展数据类型模块（ADR 0002）

- 只允许 valkey-json 1.0.3、valkey-search 1.2.1、valkey-bloom 1.0.1；新增或升级必须先更新 ADR。
- 作为**可选包 `sycache-modules`** 发布，**只面向 glibc ≥ 2.38 的发行版**（Ubuntu 24.04、Debian 13、Fedora 40 等）；在 Ubuntu 22.04 上安装必须被拒绝。
- 模块**只能在新建实例时选择**，不能热加载；默认不加载，由白名单显式 `loadmodule`。
- 命令名、RDB 类型 ID、ABI 符号、INFO modules 字段保持上游值；适配 Valkey 9.1 只能是 `dataplane/modules/patches/` 下的可复现 patch。
- 新增模块命令要评估对 agent 管理账号 ACL 和 Web 命令行拒绝清单的影响。

## 9. 测试目录

| 目录 | 内容 |
|---|---|
| `internal/**/_test.go` | Go 单元 / 集成测试；`store/storetest` 提供独立测试库（`CACHEOS_TEST_DB` 可指向 PostgreSQL） |
| `test/compat` | 行为等价与上游互通（仅 Python 标准库） |
| `test/clients` | 客户端矩阵：Python / Go / Java / Node / .NET，覆盖单机、集群、哨兵、TLS |
| `test/install` | 容器内安装冒烟（`smoke.sh`） |
| `test/modules` | 扩展模块验证 |
| `test/upstream` | 上游 Tcl 测试集适配；新增失败必须解释并登记 `known-diff.txt` |
| `web/e2e` | 前端端到端冒烟 |
