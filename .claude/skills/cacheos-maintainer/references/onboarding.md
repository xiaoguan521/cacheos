# 新同事上手清单

目标：半天内能读懂项目、在本机跑起测试、做出第一个合格的小改动。

## 1. 阅读顺序（约 1 小时）

1. `README.md`：产品是什么、组件表、目录。
2. `CLAUDE.md`：编码规则，**违反任一条即拒绝合并**。重点读"数据面""agent 与安全""前端"三节。
3. `GLOSSARY.md`：术语表。后面读代码和写界面文案都按它来（部署单元、形态、实例、引擎版本等）。
4. 本技能的 `architecture.md`：先看 §1 组件表和 §2 中间件语义。
5. `docs/adr/0001-rename-boundaries.md`：为什么数据面只改"给人看的字"。
6. `docs/workflow.md`：改动大小分档，哪些改动要先追问风险。
7. 有时间再读：`docs/deployment.md`（第 3.1、5、10、12 节最有用）、`docs/adr/0002-extension-modules.md`、`docs/spec/README.md`（各阶段进度与遗留）。

## 2. 准备本机环境

| 要做的 | 依赖 | 说明 |
|---|---|---|
| Go 控制台 / agent / wrapper | Go（版本以 `go.mod` 为准，当前 1.26.0） | 依赖已 `vendor/`，可离线构建 |
| 前端 | Node 22、pnpm | `cd web && pnpm install --offline`（依赖已缓存时），或 `pnpm install --frozen-lockfile` |
| 改名 patch 检查 | gcc、make、OpenSSL 开发包、python3 | `make patch-check` 会自动拉取并校验上游源码哈希，也可 `UPSTREAM_SRC=<本地 valkey 源码>` |
| 前端端到端 | Playwright | 需要已初始化的控制台 |

**不需要**在本机构建数据面：数据面构建、安装冒烟、上游 Tcl 测试集都在 GitHub Actions 里跑（手动触发或打 `v*` 标签）。

## 3. 第一天跑通这些

```bash
git clone https://github.com/xiaoguan521/cacheos.git && cd cacheos
go build ./... && go vet ./... && go test ./...           # 全部应通过
scripts/check-versions.sh && scripts/check-vex.sh          # 版本一致性
make brand                                                  # 品牌门禁
pnpm -C web install --offline && pnpm -C web run lint && pnpm -C web run build
```

想在本机看到控制台界面：构建前端后用测试数据启动控制台（回环地址、临时数据目录），或用 `web` 的 `pnpm dev` 配合已运行的控制台。**不要把本机演示用的密钥、数据目录提交进仓库。**

## 4. 常见任务应该改哪里

| 想做 | 去哪里 |
|---|---|
| 加一个控制台接口 | `internal/console/api/server.go` 注册路由 + 处理器；前端 `web/src/api/client.ts`。见 `change-playbooks.md` A |
| 加数据库字段 | `internal/console/store/model.go` + `migrations.go` 末尾追加迁移 + `go generate`。见 B |
| 改变更流程（创建 / 参数 / 升级 / 扩缩容） | `internal/console/orch/` |
| 改 agent 对实例的操作 | `internal/agent/instance/`，指令分发在 `internal/agent/conn/` |
| 改界面 | `web/src/views/`，先在 `web/e2e/ui-acceptance.cjs` 加失败检查 |
| 改 Web 命令行拒绝清单 | `internal/webcli/`，agent 侧同一份清单也要校验 |
| 改授权规则 | `internal/license/`，控制台侧在 `internal/console/licsvc/` |
| 改参数开放范围 | `scripts/gen-paramcat.py` 的 `EXPOSED`，重新生成 `internal/paramcat/catalog_gen.go` |
| 改安装包、systemd 单元 | `dataplane/packaging/`、`deploy/` |
| 发版 | `release-and-ci.md` |

## 5. 第一个改动怎么做

1. 先判断大小（`docs/workflow.md` 的分档）。小改动：先写一个会失败的用例，再改到通过。
2. 开分支，改动尽量小，一个 PR 只做一件事。
3. 提交前本地跑：`go build ./... && go vet ./... && go test ./...`；动了前端再跑 `lint` 和 `build`；动了版本相关再跑 `check-versions.sh`。
4. PR 描述写清：改了什么、为什么、**怎么验证**（附可运行的命令），以及没验证的部分。没验证就写没验证。
5. PR 由负责人合并；不要自己改标签、发版。

## 6. 容易让新人栽跟头的五件事

1. 手改 `dataplane/patches/0001-sycache-rename.patch`——**禁止**，只能改 `rename.py` 再生成。
2. 改了 `model.go` 却没追加迁移，或修改了已发布的迁移。
3. 新增写接口忘了挂 `s.writable` / `s.stepUp`；或者反过来，给启停类接口挂了 `s.writable`，导致授权过期后无法启停。
4. 在界面文案、日志、文档里写了 `valkey` 或"完全兼容 Redis"。
5. 只改了版本号想"重新发布一次"。版本号变化必须对应真实代码变化。

更多见 `pitfalls.md`。

## 7. 遇到问题先查哪

| 现象 | 先看 |
|---|---|
| 不知道某个行为是不是 bug | `GLOSSARY.md`、对应 ADR、`pitfalls.md` |
| CI 失败 | 先确认是不是手动触发的工作流选项（`release-and-ci.md` §2）；上游 Tcl 新增失败要解释并登记 `test/upstream/known-diff.txt` |
| 控制台返回 423 | 授权过期 / 无效 / 未导入，导入有效 License 即可恢复（启停与删除不受影响） |
| 主机一直离线 | agent 单元是否 `Restart=always`；是否只升级了 agent 而没更新 wrapper / 单元（`pitfalls.md` 1–3） |
| 实例起不来（`203/EXEC`） | 引擎版本目录权限，应为 0755（`pitfalls.md` 2） |
| 常见运维问题 | `docs/deployment.md` 第 12 节 |
