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
28. **实例（用户 `sycache`）与 agent（用户 `sycache-agent`）只通过 `sycache` 组共享文件。** 实例写出的 `dump.rdb`、`sycache.conf`、`sycache-sentinel.conf` 必须组可读，否则：备份读不到 RDB（`permission denied`）、参数变更在 `CONFIG REWRITE` 之后读不到配置而被回滚。所以实例单元的 `UMask` 是 `0027`，不能是 `0077`；agent 自己写给引擎读的文件（恢复出来的 RDB）要 `0640`。单测都在同一个用户下跑，发现不了这类问题，只有真机或多用户环境能测出来。有 `TestInstanceUnitKeepsGroupReadForAgent`、`TestRestoredRDBIsReadableByInstanceGroup` 防回退。
29. **数据节点上的哨兵账号必须有 `&__sentinel__:hello` 频道权限。** ACL 默认拒绝全部频道；只给 `+publish +subscribe` 命令而没有频道，哨兵互相发现不了。但不能放开 `allchannels`，只给这一个频道（`TestDataNodeSentinelACLGrantsOnlyTheHelloChannel`）。
30. **哨兵之间互相连接也要认证。** 每个哨兵的配置里要有 `sentinel sentinel-user / sentinel-pass`，且被连的哨兵上要有对应账号，该账号至少允许 `+auth +ping +client|setname +sentinel|is-master-down-by-addr`（`TestSentinelConfLetsPeerSentinelsAuthenticateAndVote`）。缺了以后现象是：哨兵日志里有 `+sdown master` 却没有 `+odown`、没有 `+sentinel` 对端，永远不故障转移。判断办法：对哨兵执行 `SENTINEL SENTINELS <名>`，对端若是 `s_down` 且 `last-ok-ping-reply` 不更新，就是认证问题。
31. **读 `CLUSTER NODES` 要跳过 `handshake` / `noaddr` 节点**（`clusterNodeIDs`）。握手中节点的 ID 是临时随机值，握手完成会换掉；拿它去 `CLUSTER REPLICATE` 会得到 `ERR Unknown node`，创建集群失败。
32. **agent 要上报 `cluster_node_id` 与 `cluster_slots`**（来自 `CLUSTER NODES` 的 myself 行，`clusterSelf`）。控制台的槽位再均衡预览读这两个值，agent 不报的话预览永远是 `has not reported its cluster state yet`。
33. **形态对主机数的要求**（都要求"不同机器"）：主从至少 2 台；**哨兵 5 台**（2 个数据实例 + 3 个哨兵各占一台，`host_ids` 若指定必须列满 5 台）；集群每个分片的主副本在不同主机上，3 分片 × 1 副本最少 2 台，分片之间可以共用主机。单台服务器只能测单机。
34. **主机重启后实例由 agent 拉起，但有边界。** wrapper 仍不提供 `enable`，实例单元是 `disabled`。agent 在进程启动时调 `instance.Manager.RecoverAfterBoot`：只有 `/var/lib/sycache-agent/boot_id` 记录的开机标识变了才恢复；对状态里 `desired_running=true` 且没在运行的实例，经 wrapper `start` 拉起（并发上限 4，与授权、控制台连接无关）。创建 / 启动 / 重启后意图为真，控制台停止后为假；**老 agent 写的状态没有该字段（nil），一律不恢复**，直到下次启动 / 重启。第一次运行（没有开机记录）只记录不恢复。角色以实例配置为准：控制台的协调切换会把新旧主的角色都写进配置，绕过控制台手动改复制关系才可能让开机后的角色与期望不一致，纯主从形态的单元问题列表会提示（见第 35 条）。**只用测试替身与模拟（停单元 + 改开机标识 + 重启 agent）验证过，没有真机重启过。**
35. **协调切换（`FAILOVER`）只改写旧主节点的配置，新主节点要另外持久化。** 引擎的 `FAILOVER` 之后，新主节点磁盘上的配置仍写着 `replicaof 旧主`，而 agent 只对执行 `FAILOVER` 的旧主节点做 `CONFIG REWRITE`：只重启新主一台（主机重启、需要重启的滚动参数变更），两个节点就互为从节点，整组没有可写主（用上游 9.1.4 实测，`internal/agent/instance/failover_persist_integration_test.go` 有对照）。控制台现在在切换成功后向新主下发 `SetReplication`（不带主节点 = `REPLICAOF NO ONE` + `CONFIG REWRITE`），下发失败则操作 FAILED。哨兵形态由哨兵自己改写配置，集群形态靠 nodes.conf，不受影响。纯主从形态的单元详情还会在上报角色与期望角色不一致时给出问题提示（哨兵 / 集群形态不比较，期望角色不随它们的切换更新）。
36. **扩容创建失败后的 Probe 兜底要核对"是不是这次创建的那个"。** Probe 按端口查询，不带创建身份；只看"在运行"会把同端口上遗留的、角色不对的实例记成创建成功。`probeMatchesCreate`（`internal/console/orch/scale.go`）核对形态、是否集群、角色，以及从节点复制的主节点地址；集群形态所有新实例最初都是 master，只核对"是集群节点"。还在加载、报不出角色的实例按"无法确认"处理（暂停），恢复时再核对。
37. **一主多从切换后，没被提升的从节点仍挂在旧主下面，要重新指向新主。** `FAILOVER` 只把旧主改成新主的从节点；其余从节点继续从旧主复制，形成 新主 → 旧主 → 该节点 的链（复制延迟叠加，旧主一停它就失去上游，配置里也是旧上游）。一主一从的测试看不出来，**多主机切换演练（`multihost-switchover.yml`）用一主两从才暴露**。`failover()` 现在对每个上游不是新主的 server 实例下发 `SetReplication{ReplicaOf: 新主}`（`repointReplicas`），已指向新主的旧主不重复下发，失败则操作 FAILED。**0.2.5 的首次发布不含此修复，发布后重建了 v0.2.5（标签移到含修复的提交）**：重建之前就装了 0.2.5 的环境，对一主多从做过的切换，需要手工让没被提升的从节点执行 `REPLICAOF 新主 端口` 与 `CONFIG REWRITE`。
38. **在 Linux 上把 `deploy/` 拷进镜像要解引用。** `deploy/sycache-agent.service`、`.sudoers` 是指向 `dataplane/packaging/` 的符号链接，Linux 的 `cp -r` 原样复制链接会悬空（macOS 的 `cp -r` 会跟随，本地复现不出来），用 `cp -rL`。macOS 的 `sed -i` 也要带扩展名参数，改文件用 Edit。

## 已知未验证 / 未做（接手时先看这里）

**已验证**（2026-11-16，测试密钥构建 + 数据面 0.2.2 发布包，见 `real-host-verification.md`；其中主从、哨兵、集群、迁移、再均衡是在**同一台服务器上用 systemd 容器模拟 5 台主机**验证的，不是 5 台物理机）：

- 单机：创建、业务账号、Web 命令行（71 条拒绝命令逐条 403、授权、二次验证、返回截断、审计不含参数值）、备份与恢复、参数变更（热生效与滚动）、扩展模块（JSON / 布隆 / 搜索，含 RDB 往返）、授权过期只读与启停、控制台与 agent 重启不影响实例。
- 主从：跨主机创建、复制、从节点拒写、主备切换、滚动改参数、加副本。
- 哨兵：整机故障后约 33 秒自动选主，新主可写，数据保留。
- 集群：3 分片 × 1 副本创建、跨节点读写、在线迁槽、分片内故障转移、再均衡预览与执行（键不丢）。
- 迁移（`full` 模式）：字符串 / 哈希 / 列表 / 集合 / 有序集合与 TTL 全部一致；迁移期间同一单元再建迁移或改参数返回 `UNIT_BUSY`（迁移锁）。

**这次验证发现并修复的缺陷**（上面第 28–32 条，随修复 PR 合并、发布新版本后生效；需要新版本是因为改了数据面单元文件）。

**未验证 / 未做**：

- 迁移的 `full_incremental`（复制流增量）模式与最终切换（cutover）。
- **真实多台物理机**（跨机网络、跨可用区反亲和）、aarch64 真机、麒麟 V10 / 统信 UOS 实机。
- 集群的原生 TLS、哨兵 / 集群形态下的备份恢复、集群形态下的扩展模块。
- 主机**真实重启**后的恢复行为（第 34 条：只有测试替身和模拟验证过）。
- 没有用**已签名的正式控制台 / agent**做过端到端验证（正式版不发布这些二进制，只有测试密钥构建的验证）。
- 前端没有单元测试框架，只有 `web/e2e/ui-acceptance.cjs` 端到端冒烟；`web/src/utils` 里的纯逻辑无测试。
- 国密（P6）认证、跨厂商迁移演练仍待环境。
- 规格书 `docs/spec/README.md` 里 P2–P6 各阶段仍有"待实机验收"的遗留项，以该文件为准。
