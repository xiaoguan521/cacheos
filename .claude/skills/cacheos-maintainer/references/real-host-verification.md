# 真机 / 测试服务器验证套路

用于在真实 Linux 主机上验证控制台 + agent + 数据面的端到端行为（升级、授权、实例启停等）。以下是 2026-11 验证 v0.2.1 / v0.2.2 时走通的做法。**只在你自己的测试机上做，做完必须清理。**

## 1. 为什么要用"测试密钥构建"

正式发布没有控制台 / agent / wrapper 二进制，且正式构建（`-tags release`）只信任离线保管的厂商密钥，你签不出能被它接受的 License 和升级包。所以真机验证用**本地构建 + 临时密钥**：

- 生成一对临时 ed25519 密钥。
- 构建时用 ldflags 把**公钥**注入 `ciKey`（`license` 与 `pkgsig` 两个包各一个变量），**不加 `-tags release`**。
- 私钥只留在本机临时目录，验证完删除；**绝不提交进仓库**。

```bash
PUB=$(cat pub.b64); BASE=github.com/xiaoguan521/cacheos/internal
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags \
  "-s -w -X $BASE/version.Version=<版本> -X $BASE/version.BuildDate=<构建日期> -X $BASE/version.Commit=test \
   -X $BASE/pkgsig.ciKey=$PUB -X $BASE/license.ciKey=$PUB" \
  -o out/ ./cmd/sycache-console ./cmd/sycache-agent ./cmd/sycache-wrapper ./cmd/sycache-ctl
```

- 临时密钥的 kid：升级包 `etos-ci-pkg-ephemeral`（`pkgsig.CIKeyID`），License `etos-ci-ephemeral`（`license.CIKeyID`）。
- 签升级包：`pkgsig.Sign(priv, kid, name, version, arch, variant, data)`，arch 用 `amd64` / `arm64`，variant 用 `standard` / `gm`。
- 签 License：`license.BuildPayload(license.IssueOptions{...})` + `license.Sign(payload, priv)`。`Request` 填控制台 `GET /api/v1/license/request` 返回的激活申请（`installation_id`、`fp_hashes`）；`ExpiresAt` 设过去的时间可得到已过期授权；`Maintenance` 必须晚于构建日期，否则会被判 INVALID（维保过期）。
- 这些小工具放在**工作树之外的临时目录或未跟踪目录**里写，用完删，不要 `git add`。

## 2. 安装步骤（Debian / Ubuntu 示例）

1. 从 Release 下载数据面 DEB 并校验 `SHA256SUMS`，`apt-get install -y ./sycache_<版本>-1_amd64.deb`；`/home/atwasoft/sycache/bin/sycache-server --version` 确认版本。
2. 上传测试构建的二进制、`deploy/*.sh`、`deploy/*.service`、`deploy/sycache-agent.sudoers`、**`dataplane/packaging/agent-scripts/`**（`install-agent.sh` 依赖其中的 `preinstall.sh`，漏传会失败）。
3. 控制台环境文件（服务器不对外时用本机回环）：

   ```bash
   CACHEOS_LISTEN=127.0.0.1:28443
   CACHEOS_TLS_AUTO=1
   CACHEOS_GRPC_LISTEN=127.0.0.1:29443
   CACHEOS_GRPC_HOSTS=127.0.0.1
   CACHEOS_GRPC_ADVERTISE=127.0.0.1:29443
   ```

4. `deploy/install-console.sh <console> console.env`、`deploy/install-agent.sh <agent> <wrapper>`，`systemctl enable --now sycache-console`。
5. 服务器不能访问 GitHub 时，所有文件从本机 `scp` 上传。

## 3. 调用控制台 API 的要点（踩过的）

- 前缀 `/api/v1`，自签证书用 `curl -k` / 不校验证书的客户端。
- **写请求必须带 `X-Requested-With: cacheos`**（写成 `XMLHttpRequest` 会 403）。
- 首次 `POST /setup` 返回 `totp_secret`：**初始化即强制绑定 TOTP，务必当场保存这个密钥**。之后登录要带 `otp`，所有 `stepUp` 接口要带请求头 `X-TOTP-Code`（用密钥现算 6 位码）。
- 注册主机：`POST /hosts/enroll {"zone":"..."}` 返回一条 `command`，在被管主机上执行即可（含 CA 指纹）。**此接口受 `writable` 限制，所以要先导入有效 License**。
- 创建单元：`POST /units {"name","mode":"standalone","memory_mb","replicas","shards"}`，异步，轮询 `GET /operations`。主从 / 哨兵 / 集群需要多台不同主机，单机只能测 `standalone`。
- 业务账号：`POST /units/:id/accounts`，`categories` 要带加号前缀（`+@read`、`+@write`），`enabled` 默认 false 需显式设 true；密钥模式 `key_patterns: ["*"]`。实例口令只在创建时返回一次，丢了就重新设置。
- 升级包导入：`POST /engine-packages`（multipart：`package` + `signature`）。
- 单元操作：`POST /units/:id/actions/start|stop|restart`；主机引擎版本切换：`POST /hosts/:id/switch-version`；agent 升级：`POST /hosts/:id/upgrade-agent`；单元引擎升级：`POST /units/:id/upgrade`。

## 4. 验证设计要点

- **只验证 agent / wrapper 不算验证数据面升级**：要同时检查实例真的在新引擎版本下起来、数据完整（先写几个 key，升级后读回）。这是用户明确指出过的。
- 构造"旧版本 → 新版本"时，agent 版本标签可以用不同的 `-X version.Version=` 值（同源码不同标签）来模拟升级，但要在结论里写明这是模拟。
- 验证授权过期：导入 `ExpiresAt` 为过去的 License，预期 `EXPIRED`；新增类接口 423、查看正常、启停可用、重启控制台与 agent 后实例 PID 不变；再导入有效 License 应恢复可写。起一个每 2 秒 `INCR` 的后台循环可以证明期间实例一直在服务。
- 用一个脚本文件 + `scp` + `ssh ... bash 脚本`，比一长串内联 `ssh '...'` 稳。注意 `pkill -f` 的匹配串会匹配到自己的 ssh shell，用 `[w]hile` 这种括号写法避开。

## 5. 清理（做完必做）

按安装的逆序：

```bash
systemctl stop sycache@<端口> sycache-agent sycache-console
systemctl disable sycache-agent sycache-console
apt-get purge -y sycache
rm -f /etc/sudoers.d/sycache-agent /etc/systemd/system/sycache-{agent,console}.service \
      /usr/bin/sycache-{agent,console,ctl}
rm -rf /usr/libexec/sycache /var/lib/sycache-{agent,console} /var/log/sycache /home/atwasoft <测试目录>
systemctl daemon-reload
for u in sycache-agent sycache-console sycache; do userdel $u; groupdel $u; done
```

清理后核对：`systemctl list-units --all 'sycache*'`、`ls /usr/bin/sycache* /etc/systemd/system/sycache*`、`getent passwd | grep sycache`、`ss -ltn | grep -E ':(<实例端口>|<控制台端口>) '` 全为空。再删除本机的测试私钥、签发工具和构建产物。

## 6. 已验证 / 未验证范围（截至 v0.2.2）

- 已在真机验证：单机实例创建、写入；agent 自升级（含自动重启）；引擎升级（0.1.0→新版）实例带数据起来；授权过期只读行为与启停；重启控制台 / agent 不影响实例。
- **未在真实多主机环境验证**：主从、哨兵、集群、在线迁移、迁槽（含"副本等主节点就绪""迁移锁""创建请求构造"这类逻辑只有单测）。
- 未在真机验证：Web 命令行、备份恢复、扩展模块（模块包只在容器里验证过）、aarch64 真机、麒麟 / 统信。
- 真机验证用的是测试密钥构建，**不是已签名的正式控制台 / agent**（正式版没有这些二进制）。
