# 踩过的坑与容易误判的地方

按"改代码时最容易撞上"的顺序排。每条都来自真实发现。

## 升级与打包

1. **控制台的"升级 agent"不会更新 wrapper 和 systemd 单元。** agent 自升级只替换 agent 二进制。wrapper 由 DEB/RPM 或 `install-agent.sh` 安装。凡是修复落在 wrapper 或单元文件里，发布说明必须写"重装 agent 包 / 重跑 install-agent.sh"，只升级 agent 修复不会生效。
2. **引擎版本目录必须 0755。** `engineupdate.Install` 用 `os.MkdirTemp`（0700）解包再 `rename` 到 `versions/<版本>`，不 chmod 的话实例用户 `sycache` 无法遍历，`sycache@端口` 报 `status=203/EXEC`，滚动升级停在"实例已停"。v0.2.2 修复，回归测试 `TestInstalledVersionDirectoryIsTraversableByInstanceUser`。
3. **agent 单元必须 `Restart=always`。** agent 自升级后以退出码 0 退出，`Restart=on-failure` 不会重拉，主机会一直离线。`TestAgentUnitsRestartAfterCleanExit` 防回退。
4. **agent 单元不能启用会触发 `NoNewPrivileges` 的沙箱选项**（显式写 `NoNewPrivileges=no` 也抵消不了），否则 wrapper 的 sudo 提权失效。
5. **Release 里没有控制台 / agent / wrapper 二进制，也没有 `.sig`。** 别指望从 Release 下载它们来验证；真机验证用测试密钥构建（`real-host-verification.md`）。

## 版本与发布

6. **版本号要三处一起改**（`versions.yaml`、`internal/version/releases.go`、`security/vex/<版本>.csaf.json`），并对应真实代码变化。只改一处，`check-versions.sh` 或标签门禁会挂。
7. **没改版本号就打 tag 会失败**：标签去 `v` 必须等于 `versions.yaml` 的 `current`。先合版本号 PR，再在合并提交上打标签。
8. **新工作流文件要先合并到 main 才能触发**。在功能分支上"Actions 已经跑过"不代表主分支能用；PR 没合并时用户在 Actions 页面看不到它。
9. **验证类工作流成功很快是正常的**（只下载安装不编译）；但要打开日志确认 Java / Node / .NET 客户端真的执行了而不是跳过。
10. **matrix 里用 `include` 补变量时，按 `arch` 这类能唯一定位的键匹配**，别按会被后面 include 覆盖的键，否则某个架构的 `java/node/dotnet` 开关会丢（`release-clients.yml` 修过）。

## 兼容声明与品牌

11. **只能说"兼容 Redis 协议"**，不能说"完全兼容 Redis 7.4.8"。产品基于 Valkey 9.1.3，INFO `redis_version` 保持 `7.2.4`（客户端靠它判断命令支持）。Redis 7.4.8 只在 `demo/bench` 里作性能对比基线出现。
12. **产品文案里不得出现 `valkey`**（`scripts/brand-check.sh`），例外是 NOTICE / 归因和被保留的协议级字面量。改名规则不要碰 RDB/AOF 魔数、`REPLCONF version`、HELLO version、Lua 版本变量、模块 API 符号、错误前缀。
13. `sycache-check-rdb --version` 单参数时当文件名，是上游行为，按"零逻辑改动"不修。

## 授权

14. **授权只管控制台，不停实例**——别在新功能里让授权失效影响启停、故障切换、删除，也别让数据面进程依赖授权。
15. **`writable` 中间件的挂载位置就是产品语义**：新增类挂，启停 / 故障切换 / 删除 / 导入 License 不挂。加路由时对照 `server.go` 里的现有分组。
16. **维保期（`maintenance_until`）早于控制台构建日期会判 INVALID**，不是过期。签测试 License 时 `Maintenance` 要晚于构建日期。
17. 注册主机（`/hosts/enroll`）受 `writable` 限制：控制台全新安装、尚未导入 License 时无法注册主机，要先导入 License。

## 控制台使用与 API

18. **初始化即强制绑定 TOTP**，`POST /setup` 返回的 `totp_secret` 只此一次，没存就只能重装。自动化脚本里要现算 TOTP 码。
19. 写请求必须带 `X-Requested-With: cacheos`；需要二次验证的接口带 `X-TOTP-Code`。
20. 业务账号的命令类别要带加号前缀（`+@read`），裸写 `@read` 会被拒（`rule "@read" not allowed`）；账号默认 `enabled=false`。
21. 主从 / 哨兵 / 集群至少需要 2 台不同主机，单机环境创建会返回 `NO_HOSTS`。要验证这些形态，需要真实多主机环境。

## 数据库

22. **已发布的迁移永不修改**；改 `model.go` 就追加迁移；改完要 `go generate ./internal/console/store/` 并提交 `query/`。迁移测试同时跑 SQLite 与 PostgreSQL，别只在 SQLite 上自测。

## 扩展模块

23. **模块包只面向 glibc ≥ 2.38**，Ubuntu 22.04（glibc 2.35）必须拒绝安装；用户在创建实例时选模块，之后不可热加载。别把模块塞进 glibc 2.17 的主包。
24. 模块许可门禁要看全部传递依赖（含 Rust crate）；ICU、CC0-1.0、ISC、Zlib、MIT 风格 c-ares 已认定可用，LGPL 只允许动态链接的 libsystemd。

## 路径与环境

25. **数据面安装路径是 `/home/atwasoft/sycache`**，负责人已确认这就是正确路径（没有 `home1`，曾有人写成 `/home1/atwasoft/sycache`，那是笔误）。不要改这个路径：它被 wrapper 的目录校验、systemd 单元、sudoers、安装脚本、打包脚本和文档共同依赖。
26. macOS 开发注意：`sed -i` 要写 `sed -i ''`，且对符号链接会失败（`deploy/sycache-agent.service` 是指向 packaging 的符号链接，改目标文件）；zsh 不会把 `$VAR` 按空格拆词（用函数或数组）；`grep --include=*.go` 在 zsh 里要给 glob 加引号。
27. 服务器不能访问 GitHub 时，所有制品从本机 `scp` 上传；通过 `ssh 'pkill -f ...'` 杀进程时，匹配串会匹配到 ssh 自己的 shell，用 `[w]hile` 括号写法避开。

## 已知未验证 / 未做（接手时先看这里）

- **主从、哨兵、集群、在线迁移、迁槽**没有在真实多主机环境验证过，相关逻辑（创建请求构造、迁移锁、副本等主节点就绪）只有单测。
- Web 命令行、备份恢复、扩展模块在真机上没验证（模块包只在容器里验证）。
- 麒麟 V10、统信 UOS 实机安装验证、国密（P6）认证、跨厂商迁移演练仍待环境。
- 没有用**已签名的正式控制台 / agent**做过端到端验证（正式版不发布这些二进制，只有测试密钥构建的验证）。
- 前端没有单元测试框架，只有 `web/e2e/ui-acceptance.cjs` 端到端冒烟；`web/src/utils` 里的纯逻辑无测试。
- 规格书 `docs/spec/README.md` 里 P2–P6 各阶段仍有"待实机验收"的遗留项，以该文件为准。
