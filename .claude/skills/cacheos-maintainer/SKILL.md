---
name: cacheos-maintainer
description: CacheOS（sycache 缓存中间件）项目的架构地图与修改注意事项。维护、排障、改代码、发版、验证、接手本仓库时使用：改控制台 / agent / wrapper / 前端 / 数据库模型 / protobuf / 授权 / 改名规则 / 扩展模块 / 版本号 / GitHub Actions，或回答"这个功能在哪、改它要注意什么、怎么验证、怎么发版"时先读本技能。
---

# CacheOS 维护手册

本技能是给维护者的"地图 + 红线 + 套路"，不重复仓库里已有的文档。编码规则以 `CLAUDE.md` 为准，术语以 `GLOSSARY.md` 为准，设计决定以 `docs/adr/` 为准；这里告诉你**去哪找、改哪里、踩过什么坑**。

## 一句话架构

CacheOS = 数据面 **sycache**（锁定版本的 Valkey 源码 + 一个改名 patch，兼容 Redis 协议）+ 控制面（Go 控制台 `sycache-console`、每台主机的 `sycache-agent`、唯一提权入口 `sycache-wrapper`、Vue 前端）。

```
浏览器 ──HTTPS /api/v1──▶ sycache-console ◀──gRPC(mTLS, agent 主动连入)── sycache-agent ──Unix Socket──▶ sycache-server 实例
                           │ SQLite/PostgreSQL                              │ sudo
                           │ 内置 CA、审计哈希链、License                    └──▶ sycache-wrapper (start|stop|restart|switch-version)
```

- agent **只主动连控制台，不监听端口**；控制台下发的指令带 ed25519 签名与防重放（`internal/cmdsig`）。
- 授权（License）**只管控制台**：过期后控制台只读，已运行的实例不受影响（2026-11-16 真机验证，详见 `references/architecture.md` 的授权一节）。

完整的组件、数据流、目录职责见 `references/architecture.md`。

## 先判断你要改什么，再读对应参考

| 你要做的事 | 先读 |
|---|---|
| 刚接手项目，想知道先读什么、先跑什么、第一个改动怎么做 | `references/onboarding.md` |
| 想知道某个功能在哪、模块之间怎么配合 | `references/architecture.md` |
| 改代码前要走哪些步骤、改哪些文件、跑哪些检查（API、数据库、protobuf、agent、wrapper、前端、参数目录、改名规则、模块、版本号） | `references/change-playbooks.md` |
| 发版、打 tag、验证已发布的包、CI 工作流怎么触发 | `references/release-and-ci.md` |
| 在真机 / 测试服务器上验证（测试密钥构建、控制台 API 调用要点、清理） | `references/real-host-verification.md` |
| 总觉得哪里不对劲、遇到奇怪行为、想避开前人踩过的坑 | `references/pitfalls.md` |

## 红线（违反任一条不要提交）

1. **数据面只基于 Valkey**，不引入 Redis 7.4+ 的任何代码；产品文案只能写"兼容 Redis 协议"。INFO 里的 `redis_version` 保持 `7.2.4`，别改。
2. **改名只改给人看的字面量**，不碰判断、结构体、命令语义、RDB/AOF 格式、复制协议、模块 ABI（ADR 0001）。patch 只能由 `dataplane/rename/rename.py` 经 `scripts/gen-patch.sh` 生成，**禁止手改 patch**，规则与 patch 同一提交。
3. **产品版本只来自 `dataplane/versions.yaml`**，版本号变化必须对应真实代码变化；版本号相关三处要一起改（见 playbook）。
4. **agent 不监听端口、不执行 shell、不读写任意文件**；外部命令一律 `exec.Command` 切片，禁止 `sh -c`。管理账号不得授予读取 value 的命令。
5. **wrapper 只接受 `start|stop|restart <端口>`、`switch-version <版本>`**，端口 `^[0-9]{4,5}$`、版本 `^[0-9]+\.[0-9]+\.[0-9]+(-[a-z0-9.]+)?$`，目录必须已存在；每个子命令都要有注入测试。
6. **Web 命令行是唯一例外**：独立内置账号 + ACL 拒绝清单 + agent 二次校验 + 管理员单独授权 + 每次二次验证 + 审计只记命令名和参数个数，不记参数值与返回值。
7. **授权失效不得停止任何实例**。新增"受 License 限制"的功能时，只限制新建 / 变更，不碰启停和已有实例。
8. **私钥、口令、实例口令、License 签名私钥不进代码、日志、前端响应、审计**。
9. **品牌**：产品代码、界面、日志、打包文件里不得出现 `valkey`（`scripts/brand-check.sh` 把关）；关于页和 `docs/NOTICE` 保留 "based on Valkey (BSD-3-Clause)"。
10. **依赖许可**：新增依赖必须 MIT / BSD / Apache-2.0（扩展模块另见 ADR 0002 的认定清单）；不得含 RSAL / SSPL / AGPL / GPL。
11. **已发布的数据库迁移永不修改**，只在 `migrations.go` 末尾追加。

## 日常命令速查

```bash
go build ./... && go vet ./... && go test ./...          # 控制台 / agent / wrapper 等 Go 代码
make patch-check brand                                   # 改名 patch 一致性、品牌门禁（轻量，可本地）
scripts/check-versions.sh && scripts/check-vex.sh        # 版本一致性、VEX（改版本号后）
make modules-check                                       # 扩展模块清单与许可脚本
pnpm -C web run lint && pnpm -C web run build            # 前端（含 vue-tsc 类型检查）
node web/e2e/ui-acceptance.cjs                           # 前端端到端冒烟（需已初始化的控制台 + Playwright）
```

数据面构建、上游 Tcl 测试集、客户端矩阵、安装冒烟 **只在 GitHub Actions 手动触发或打 `v*` 标签时跑**，本地不要求构建数据面（`references/release-and-ci.md`）。

## 工作方式

- 小改动（文案、明显小缺陷）：先写失败用例再修。跨层、涉及协议字段 / ACL / 许可 / 升级兼容 / 数据面 / 安全的改动：走 `docs/workflow.md` 的完整流程。TDD 细则见 `tdd` 技能，模块设计见 `codebase-design`。
- 每个 PR 附可运行的测试命令。PR 由负责人合并。
- 能本地验证的一律本地验证；发布与安装类验证靠 Actions。
- 对"没验证过"的东西如实写"没验证"，不要写"应该没问题"。已知未验证范围列在 `references/pitfalls.md` 末尾。
