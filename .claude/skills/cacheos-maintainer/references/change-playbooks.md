# 修改套路（按改动类型）

通用前提：先写失败用例再写实现（`tdd` 技能）；测试走模块的公开接口，不测内部函数；每个 PR 附可运行的测试命令。跨层、涉及协议字段 / ACL / 许可 / 升级兼容 / 数据面 / 安全的改动，先走 `docs/workflow.md` 的风险追问。

## A. 新增或修改控制台 API

1. 在 `internal/console/api/server.go` 注册路由，按语义挂中间件（含义见 `architecture.md` §2）：
   - 读接口：`role(最低角色)` 即可。
   - 新增 / 变更类：`role(...)` + `s.writable`；影响可用性的再加 `s.stepUp`。
   - **启停、故障切换、删除单元这类"授权失效后仍必须可用"的操作不要挂 `s.writable`**。
   - 受功能限制的在处理器里或用 `s.feature(...)` 检查，返回 402。
2. 处理器里调 `s.audit(...)` 写审计；detail 只放名称、数量、状态，**不放口令和参数值**。
3. 业务逻辑放 `orch`（有多步骤、要状态机的）或相应包，API 层只做参数绑定、权限、审计、响应，不要在 handler 里堆流程。
4. 前端调用加到 `web/src/api/client.ts`（门户用 `web/src-portal/api/client.ts`），页面不直接用 axios。
5. 要对外开放的接口，同步 `tokens.go` 里的接口说明。
6. 测试：`internal/console/api/*_test.go`（可参考 `e2e_test.go`、`role_test.go`）。覆盖：角色不足 403、授权只读 423、二次验证、审计内容。
7. 验证：`go build ./... && go vet ./... && go test ./internal/console/...`。

## B. 修改数据库模型（`internal/console/store`）

1. 改 `model.go`。
2. 在 `migrations.go` **末尾追加**一条迁移，ID 形如 `年月日序号_说明`（例 `202611130001_unit_modules`）。迁移里用**自己内部定义的表结构快照**，不要引用会继续演进的模型类型。**已发布的迁移永不修改。**
3. 重新生成查询代码：`go generate ./internal/console/store/`，把 `query/` 的变化一起提交（CI 会重新生成并检查无差异）。
4. 测试必须通过：`TestModelsMatchMigrations`（迁移后表结构与模型一致）、`TestUpgradeFromEveryMigration`（从任何历史版本升级与全新安装一致）。两者覆盖 SQLite 与 PostgreSQL；PostgreSQL 用 `CACHEOS_TEST_DB=postgres://...` 指定。
5. 加列时给默认值，保证老数据与老版本 agent / 老控制台升级后行为不变。

## C. 修改 agent ↔ 控制台协议（protobuf）

1. 编辑 `api/proto/agent/v1/agent.proto`，**只新增字段，不改已有字段号和语义**（新控制台要能管老 agent，反过来也尽量成立）。
2. 重新生成：`cd api/proto && buf generate`（插件见 `buf.gen.yaml`；离线可用等价的 `protoc-lite`），把 `api/gen/agent/v1` 的变化一起提交。
3. 控制台下发的指令整体签名（`cmdsig` 对去掉 signature 字段的确定性编码签名），新字段自动被覆盖，**不要绕开签名通道另走一条下发路径**。
4. 两端都要处理"字段缺失"：老 agent 没有新字段、老控制台不发新字段。
5. 协议里**不得**加入"执行系统命令 / shell""读写任意文件"类指令。
6. 涉及 agent 行为变化的，要在 `internal/agent/conn` 与 `internal/agent/instance` 补测试。

## D. 新增或修改 agent 能力 / wrapper 子命令

- agent：不监听端口；外部命令用 `exec.Command` 切片；管理账号不得授予读取 value 的命令；改配置渲染看 `instance/render.go`，改预检看 `instance/preflight.go`。
- wrapper：只能有 `start|stop|restart <端口>` 与 `switch-version <版本>`，**不要加新子命令**；若确有需要，先评审安全边界。改输入校验必须同步注入测试（`wrapper_test.go`）。
- 改 `dataplane/packaging/sycache-agent.service` 或 sudoers：
  - 不得启用会触发 `NoNewPrivileges` 的选项；
  - 必须保持 `Restart=always`（自升级后以退出码 0 退出）；
  - `deploy/sycache-agent.service` 是指向 packaging 的符号链接，用 sed 改文件时注意符号链接（macOS 的 `sed -i` 需要 `-i ''` 且对符号链接会失败，直接改目标文件）；
  - 同步 `internal/wrapper/packaging_test.go`。
- 涉及引擎安装目录、权限：`engineupdate.Install` 解包到临时目录再 `rename` 到 `versions/<版本>`，**目录必须 0755**，否则 sycache 用户无法遍历（0.2.2 修过的 bug，有回归测试）。

## E. Web 命令行与 ACL 拒绝清单

- 拒绝清单在 `internal/webcli`，ACL 由 agent 创建内置账号时下发；**agent 发送前再按同一份清单校验一次**，两处各有测试，清单里每条命令都要有用例。
- 新增了模块命令或任何危险命令：评估是否进拒绝清单；涉及脚本执行或危险操作的一律加入并写用例。
- 审计只记：操作人、部署单元、实例、命令名、参数个数、结果状态。参数值与返回值**不写**审计和日志。
- 单条命令有超时与返回大小上限，超限截断并标明。

## F. 前端（`web/`）

1. 先在 `web/e2e/ui-acceptance.cjs` 加一条会失败的检查，再改界面。
2. 调接口一律经 `api/client.ts`。
3. 提交前：`pnpm -C web run lint` 与 `pnpm -C web run build`（含 vue-tsc）必须通过。
4. 控制台二进制内嵌 `web/dist`，改了前端要重新构建并重新编译控制台才会生效。
5. 界面、前端日志不出现口令、私钥、实例口令。

## G. 授权相关

- 新增功能受 License 限制：在 `internal/license/features.go` 加 `Feature`，处理器用 `s.feature(...)`，创建类用 `s.writable`；**不限制启停与已有实例**。
- agent 侧另有独立授权校验（`license.AgentCheck`），会拒绝 Create / Params / SwitchVersion；新增需要 agent 拒绝的变更类指令时在 `agent/conn` 的同一处加。
- 改 `internal/license` 的验签、窗口规则：测试要覆盖 VALID / EXPIRING / GRACE / EXPIRED / INVALID 各状态与吊销、时钟回拨、绑定不符。

## H. 修改改名规则 / 升级上游 / 安全补丁

1. 改 `dataplane/rename/rename.py`，然后 `make patch UPSTREAM_SRC=<上游源码>` 重新生成 patch，**规则与 patch 同一提交**；`make patch-check` 必须通过。
2. 改名边界看 ADR 0001：只改字符串字面量与宏的值，给程序读的字保持上游值。
3. `make golden`（黄金验收）、`make brand`（品牌门禁）通过。
4. 升级上游 Valkey：改 `dataplane/UPSTREAM`（版本 + 提交哈希），重新生成 patch，重新生成参数目录（`scripts/gen-paramcat.py <上游源码> > internal/paramcat/catalog_gen.go`），评估模块适配，更新 ADR 与 `versions.yaml`。
5. 上游安全修复：原样 backport，每个 CVE 一个 `dataplane/patches/1xxx-cve-YYYY-NNNNN.patch`，单独评审，附复现用例；登记到 `versions.yaml` 当前版本条目的 `patches`（每个 `file:`）与 `cves`；`scripts/check-versions.sh` 会检查条目里的补丁清单必须与 `dataplane/patches/` 目录一致、每个 CVE 补丁必须在 `cves` 中登记，`scripts/check-vex.sh` 检查 VEX 覆盖这些 CVE。
6. 数据面验证以 GitHub Actions 为准（`dataplane` 工作流 PR 路径自动触发轻量门禁，完整项手动触发）。

## I. 扩展模块（ADR 0002）

- 新增或升级模块版本：**先更新 ADR**，再改 `dataplane/modules/MODULES` 与脚本。
- 许可：模块及全部第三方依赖（含 Rust crate）必须 MIT / BSD / Apache-2.0，另认定 ICU、CC0-1.0、ISC、Zlib、MIT 风格 c-ares；允许动态链接 LGPL 系统库（目前仅 libsystemd），禁止静态链接。`make modules-check` 跑清单与许可脚本。
- 适配 Valkey 9.1 只能是 `dataplane/modules/patches/` 下的可复现 patch，禁止手改上游模块源码。
- 首次纳入的模块要本地通过：编译、loadmodule、基础功能、RDB 往返、主从 / 哨兵 / 集群一致性、客户端兼容。
- 模块包只面向 glibc ≥ 2.38；改打包脚本后用 `modules` 工作流验证（含 Ubuntu 22.04 必须拒绝）。

## J. 改版本号 / 发布准备

版本号要改**三处**，缺一不可：

1. `dataplane/versions.yaml`：`current` 改成新版本，并在对应段落加该版本的注释和条目（说明真实代码变化）。
2. `internal/version/releases.go`：新增该版本的 `Product / Upstream / UpstreamCommit / Patches / CVEs` 条目。
3. `security/vex/<版本>.csaf.json`：复制上一版并替换版本号。

然后：`scripts/check-versions.sh && scripts/check-vex.sh && go build ./internal/version/ && make brand`。**版本号变化必须对应真实代码变化**，禁止只改版本号来规避扫描。发布流程见 `release-and-ci.md`。

## K. 文档与术语

- 术语以 `GLOSSARY.md` 为准，界面文案避免"集群"指代部署单元、"节点"指代实例等已列出的 _Avoid_ 词。
- 难以回头且有取舍的决定写进 `docs/adr/`；规格、任务清单是一次性的，放 `.scratch/`（不进仓库）。
- 修改部署 / 升级行为，同步 `docs/deployment.md` 对应章节（升级在第 10 节，常见问题在第 12 节）。
