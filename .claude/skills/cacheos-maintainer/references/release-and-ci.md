# 发版与 CI

## 1. 触发规则（项目约定）

- GitHub Actions **默认只手动触发（`workflow_dispatch`）或在 `v*` 标签时运行**。
- 仅允许 PR 按路径自动触发两个轻量门禁：`dataplane.yml`、`p2-p6-acceptance.yml`。
- 发布构建、容器安装冒烟、上游 Tcl 测试集、铜锁变体只手动或 `v*` 标签触发，**不要加成随 PR 或日常提交触发**。
- 能本地验证的一律本地验证（`go test`、`make patch-check brand`、前端 lint / build）。
- **一个新工作流文件必须先合并到 main，才能在 Actions 页面或用 `gh workflow run` 触发**（`workflow_dispatch` 只认默认分支上存在的文件）。

## 2. 工作流一览

| 文件 | 触发 | 作用 |
|---|---|---|
| `binary-packages.yml` | `v*` 标签 / 手动 | **发布流水线**：兼容构建、安装包、模块包、镜像、Release |
| `dataplane.yml` | 手动 / PR 改 `dataplane/**` `test/**` `scripts/**` `security/**` `Makefile` | 数据面门禁；勾选 `upstream_suite` 才跑 40 分钟的上游 Tcl 测试集 |
| `p2-p6-acceptance.yml` | 手动 / PR 改控制台、agent、前端、接口路径 | 控制台 / agent / 前端 lint+build、浏览器端到端、S3 兼容回归；`tongsuo`（国密变体）仅手动 |
| `modules.yml` | 手动 | 扩展模块构建冒烟；填 `release_tag` 时只验证**已发布**的包（见下） |
| `release-clients.yml` | 手动 | 对**已发布**版本跑 Java / Node / .NET（及 Python / Go）客户端验证，x86_64 与 aarch64 都跑 |
| `engine-upgrade.yml` | 手动 | 引擎升级演练：装已发布的旧版本 DEB，经控制台（CI 临时密钥构建）升级到新版本再切回，核对引擎版本、进程重启、数据完整、篡改签名被拒；x86_64 与 aarch64 原生运行器。新版本包来自某次 `binary-packages` 运行的产物（`to_run_id`）或已发布标签（`to_tag`）。脚本与签名工具在 `test/upgrade/` |
| `multihost-switchover.yml` | 手动 | 多主机切换演练：三个带 systemd 的容器当三台被管主机（各有文件系统、IP、agent），控制台在运行器上；一主两从分布在三台主机，核对跨主机复制、协调切换后只有一个主且换了主机、其余实例都指向新主、写入三台可见、新主 / 旧主实例重启后角色保持、控制台无角色不符告警。装已发布标签的 DEB（`tag`），控制台与 agent 用 CI 临时密钥构建。**容器不是物理机**（内核、时钟共享，同一 Docker 网桥）。脚本在 `test/multihost/` |
| `p1-verify.yml` | 手动 | P1 数据面完整验证（含客户端矩阵） |

## 3. 发版流程

```text
改代码 PR 合并 → 版本号 PR 合并 → 在合并提交上打 v<版本> 标签 → 流水线 → 验证已发布的包 → 写发布说明
```

1. **版本号 PR**：`dataplane/versions.yaml` + `internal/version/releases.go` + `security/vex/<版本>.csaf.json`（`change-playbooks.md` J 节）。
2. 合并后，**标签打在合并提交上**：

   ```bash
   git fetch origin && git tag v0.2.2 <合并提交 SHA> && git push origin v0.2.2
   ```

3. **标签门禁**：标签去掉 `v` 必须等于 `versions.yaml` 的 `current`，否则构建在校验步骤失败。没改版本号就打 tag 会直接挂，这是预期。
4. 流水线阶段：`publish-builder`（glibc 2.17 编译环境镜像）→ `build`（主包，含 VEX、改名黄金验收、版本一致性门禁）→ `modules-packages`（x86_64 / aarch64 原生 runner 构建扩展模块包）→ `publish-images`（数据面和控制台运行时镜像，冒烟通过才推）→ `publish-release`（创建 Release 并重新生成全量 `SHA256SUMS`）。
5. 预发布用带连字符的版本号（`v1.0.0-rc1`）：Release 标记 prerelease，不更新 `latest`。

### Release 里有什么、没有什么

有：`sycache` 与 `sycache-modules` 的 tar.gz / DEB / RPM（x86_64、aarch64）、调试符号包、SPDX SBOM、BUILDINFO、`<版本>.csaf.json`、`SHA256SUMS`。典型版本共 26 个资产。

**没有**：`sycache-console` / `sycache-agent` / `sycache-wrapper` 二进制，也没有 `.sig` 签名文件。控制台镜像推到 GHCR（`ghcr.io/xiaoguan521/cacheos/sycache-console`）；agent、wrapper 依赖 systemd 与 root，不做镜像。控制台"导入引擎包"要的 `.sig` 由离线签名机生成。

## 4. 验证已发布的版本

发版成功不等于可用，**发完要验证**（都是对 Release 里的真实资产，不是重新构建）：

```bash
# 安装包验证：干净发行版容器里装主包 + 模块包，加载三个模块，卸载；Ubuntu 22.04 必须拒绝模块包
gh workflow run modules.yml -f release_tag=v0.2.2 -f arch=x86_64
gh workflow run modules.yml -f release_tag=v0.2.2 -f arch=aarch64

# 客户端验证：对已发布主包跑五类客户端（release_tags 可填逗号列表）
gh workflow run release-clients.yml -f release_tags=v0.2.2
```

- `modules` 带 `release_tag` 时每次 5 个验证任务：Ubuntu 24.04（deb、tar）、Debian 13（deb）、Fedora 40（rpm）都应成功，Ubuntu 22.04 应被拒绝（那个任务"成功"就代表拒绝符合预期）。
- 验证类任务秒级成功是正常的——只下载、安装、跑冒烟，不编译。
- `release-clients` 必须看日志确认 Java / Node / .NET **真的执行了**，不是跳过。

## 5. 发布说明要写的

- 修了什么、对应的 PR。
- **升级方式**：控制台的"升级 agent"只替换 agent 二进制。若修复涉及 wrapper 或 systemd 单元（例如 0.2.2 的引擎版本目录权限与 agent 自动重启），要用新版 DEB/RPM 或重跑 `deploy/install-agent.sh`，并说明。
- 是否有数据库迁移、协议字段新增、是否需要先升级控制台再升级 agent。
- 已知未验证范围（诚实写）。

## 6. 构建环境注意

- 主包用 glibc 2.17 兼容构建（CentOS 7 容器 + 静态 OpenSSL 3.5），覆盖面广；**扩展模块不进主包**，单独用 ubuntu-24.04 原生构建，只面向 glibc ≥ 2.38。
- 构建和验证以 Actions 为准；本地不要求构建数据面。
- GHCR 包首次发布后需在 Package settings 里设为 Public，匿名才能 `docker pull`。
