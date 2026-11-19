#!/usr/bin/env bash
# 引擎升级演练（并模拟主机重启后的实例恢复）：在一台真实的 systemd 主机（GitHub 运行器）上，用已发布的旧版本数据面装好，
# 经控制台把单元升级到新版本，再切回旧版本；每一步都核对引擎版本、进程是否重启、数据是否完整。
#
# 需要 root。由 .github/workflows/engine-upgrade.yml 调用，环境变量：
#   WORK        工作目录（放密钥、签名、日志）
#   BIN         已用 CI 临时公钥构建好的 sycache-console / sycache-agent / sycache-wrapper / ciutil
#   FROM_DEB    旧版本数据面 DEB（已发布的资产）
#   FROM_VERSION 旧版本产品号，例如 0.2.3
#   TO_TARBALL  新版本数据面完整包 sycache-<版本>-<架构>.tar.gz
#   TO_VERSION  新版本产品号，例如 0.2.4
#   TO_UPSTREAM 新版本应当报告的引擎版本，例如 9.1.4
#   PKG_ARCH    签名里的架构：amd64 | arm64
# 失败即退出；不做任何清理（运行器是一次性的）。
set -euo pipefail

: "${WORK:?}" "${BIN:?}" "${FROM_DEB:?}" "${FROM_VERSION:?}" "${TO_TARBALL:?}" "${TO_VERSION:?}" "${TO_UPSTREAM:?}" "${PKG_ARCH:?}"
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
HOME_SY=/home/atwasoft/sycache
BASE=https://127.0.0.1:28443/api/v1
ADMIN_PW='C0nsole!2026Safe'
JAR="$WORK/cookies.txt"
mkdir -p "$WORK"

log() { printf '\n== %s\n' "$*"; }
# 失败时打印现场，省得为定位一个权限问题再多跑一轮。
diagnose() {
  echo "---- diagnostics ----"
  getfacl -p /home/atwasoft/sycache /home/atwasoft/sycache/instances 2>&1 | head -30 || true
  ls -ld /home/atwasoft /home/atwasoft/sycache /home/atwasoft/sycache/instances /run/sycache /var/log/sycache /var/lib/sycache-agent 2>&1 || true
  id sycache-agent 2>&1 || true
  local pid; pid="$(systemctl show -p MainPID --value sycache-agent 2>/dev/null || true)"
  if [[ -n "$pid" && "$pid" != 0 ]]; then
    echo "agent pid $pid; groups: $(grep -E '^(Groups|Uid|Gid):' "/proc/$pid/status" | tr '\n' ' ')"
    echo "agent mount namespace view:"
    nsenter -t "$pid" -m ls -ld /home/atwasoft/sycache /home/atwasoft/sycache/instances 2>&1 || true
    grep -E 'atwasoft|sycache' "/proc/$pid/mountinfo" 2>/dev/null | head -10 || true
  fi
  systemctl show sycache-agent -p ProtectHome -p ProtectSystem -p ReadWritePaths -p ReadOnlyPaths -p InaccessiblePaths -p SupplementaryGroups 2>&1 || true
  echo "---- end diagnostics ----"
}
fail() { echo "FAIL: $*" >&2; diagnose >&2; exit 1; }

# api METHOD PATH [JSON]：写请求带 X-Requested-With 与新的 TOTP 验证码；返回响应体，HTTP 状态码写入 $WORK/status。
TOTP_SECRET=""
api() {
  local method="$1" path="$2" body="${3:-}"
  local args=(-sk -o "$WORK/body" -w '%{http_code}' -X "$method" -b "$JAR" -c "$JAR" -H 'X-Requested-With: cacheos')
  [[ -n "$TOTP_SECRET" ]] && args+=(-H "X-TOTP-Code: $("$BIN/ciutil" totp "$TOTP_SECRET")")
  [[ -n "$body" ]] && args+=(-H 'Content-Type: application/json' -d "$body")
  curl "${args[@]}" "$BASE$path" >"$WORK/status"
  cat "$WORK/body"
}
expect_status() { [[ "$(cat "$WORK/status")" == "$1" ]] || fail "$2: HTTP $(cat "$WORK/status") (want $1): $(cat "$WORK/body")"; }

# wait_op ID：等操作结束，必须是 APPLIED。
wait_op() {
  local id="$1" st=""
  for _ in $(seq 1 180); do
    st="$(api GET "/operations/$id" | jq -r '.status // .operation.status // empty')"
    case "$st" in
      APPLIED) return 0 ;;
      FAILED|PAUSED|ROLLED_BACK|CANCELLED) fail "operation $id ended $st: $(cat "$WORK/body")" ;;
    esac
    sleep 2
  done
  fail "operation $id did not finish (last status: $st)"
}

# 实例侧读写：agent 保存的 Web 命令行账号（+@all，去掉管理 / 危险类）经 Unix Socket 访问；
# 管理账号不能读写 value，只读账号不能写。口令只在运行器本机。
PORT=""
cli() {
  local pw
  pw="$(jq -r .webcli_password "/var/lib/sycache-agent/instances/$PORT.json")"
  "$HOME_SY/bin/sycache-cli" -s "/run/sycache/sycache-$PORT.sock" --user sycache-webcli --pass "$pw" --no-auth-warning "$@"
}
# INFO 里 sycache_version 是产品版本，sycache_engine_version 是上游引擎版本；两个都核对，写成 "产品 / 引擎"。
engine_ids() { cli INFO server | tr -d '\r' | awk -F: '$1=="sycache_version"{v=$2} $1=="sycache_engine_version"{e=$2} END{print v " / " e}'; }
main_pid() { systemctl show -p MainPID --value "sycache@$PORT"; }

# 数据快照：固定读取一批 key 的值再取摘要，升级前后必须一致。
snapshot() {
  {
    cli DBSIZE
    for i in $(seq 1 300); do cli GET "str:$i"; done
    for i in $(seq 1 50); do cli HGETALL "hash:$i"; cli LRANGE "list:$i" 0 -1; cli ZRANGE "zset:$i" 0 -1 WITHSCORES; done
  } | sha256sum | cut -d' ' -f1
}

log "1. 安装已发布的旧版本 $FROM_VERSION"
apt-get install -y "$FROM_DEB" >/dev/null
test -x "$HOME_SY/bin/sycache-server" || fail "data plane not installed"
echo "current -> $(readlink "$HOME_SY/current")"
# 旧版本应当报告的引擎版本取自旧 DEB 自带的 BUILDINFO，而不是写死。
FROM_UPSTREAM="$(sed -n 's/^upstream_version=//p' "$HOME_SY/current/share/BUILDINFO" | tr -d "\"'")"
[[ -n "$FROM_UPSTREAM" ]] || fail "old package BUILDINFO has no upstream_version"
echo "old package: product $FROM_VERSION, engine $FROM_UPSTREAM"
# GitHub 运行器的 /home 带默认 ACL，新建目录会继承；带 ACL 的目录上 chmod 2770 只改掩码、不改继承来的组条目，
# sycache 组因此没有写权限（agent 创建实例目录报 EACCES）。真实主机没有这种默认 ACL，这是运行器环境的问题，
# 不是产品问题。这里把证据留在日志里，再去掉 /home/atwasoft 下的 ACL。
if command -v getfacl >/dev/null 2>&1; then
  echo "ACLs under /home/atwasoft before cleanup:"
  getfacl -pR /home/atwasoft 2>/dev/null | grep -E '^(# file|user:|group:|default:|mask)' | head -40 || true
  setfacl -R -b /home/atwasoft
fi

log "2. 安装并启动控制台与 agent（CI 临时密钥构建）"
cat >"$WORK/console.env" <<ENV
CACHEOS_LISTEN=127.0.0.1:28443
CACHEOS_TLS_AUTO=1
CACHEOS_GRPC_LISTEN=127.0.0.1:29443
CACHEOS_GRPC_HOSTS=127.0.0.1
CACHEOS_GRPC_ADVERTISE=127.0.0.1:29443
ENV
"$ROOT/deploy/install-console.sh" "$BIN/sycache-console" "$WORK/console.env" >/dev/null
"$ROOT/deploy/install-agent.sh" "$BIN/sycache-agent" "$BIN/sycache-wrapper" >/dev/null
systemctl enable --now sycache-console >/dev/null
for _ in $(seq 1 60); do curl -sk "$BASE/setup/status" >/dev/null 2>&1 && break; sleep 1; done
curl -sk "$BASE/setup/status" | jq -e '.initialized == false' >/dev/null || fail "console did not start"

log "3. 初始化管理员、绑定 TOTP、导入 License"
TOTP_SECRET="$(api POST /setup "{\"username\":\"admin\",\"password\":\"$ADMIN_PW\"}" | jq -r .totp_secret)"
expect_status 200 setup
[[ -n "$TOTP_SECRET" && "$TOTP_SECRET" != null ]] || fail "no totp secret"
api GET /license/request >"$WORK/license-request.json"; expect_status 200 license-request
"$BIN/ciutil" sign-license "$WORK/keys/priv.b64" "$WORK/license-request.json" "$WORK/license.raw"
api POST /license/import "$(jq -Rs '{raw: .}' <"$WORK/license.raw")" >/dev/null; expect_status 200 license-import

log "4. 注册本机为被管主机"
cmd="$(api POST /hosts/enroll '{"zone":"ci"}' | jq -r .command)"; expect_status 200 enroll
bash -c "$cmd" >/dev/null
HOST_ID=""
for _ in $(seq 1 60); do
  HOST_ID="$(api GET /hosts | jq -r '[.[] | select(.status=="online")][0].id // empty')"
  [[ -n "$HOST_ID" ]] && break
  sleep 2
done
[[ -n "$HOST_ID" ]] || fail "host did not come online"
echo "host id $HOST_ID"

log "5. 创建单机单元并写入数据"
api POST /units '{"name":"drill","mode":"standalone","memory_mb":64}' >/dev/null; expect_status 202 create-unit
UNIT_ID="$(jq -r .unit.id "$WORK/body")"
wait_op "$(jq -r .operation.id "$WORK/body")"
PORT="$(api GET "/units/$UNIT_ID" | jq -r '.instances[0].port')"
[[ -n "$PORT" && "$PORT" != null ]] || fail "no instance port"
echo "unit $UNIT_ID port $PORT"
{
  for i in $(seq 1 300); do echo "SET str:$i value-$i"; done
  for i in $(seq 1 50); do
    echo "HSET hash:$i f1 a$i f2 b$i f3 c$i"
    echo "RPUSH list:$i x$i y$i z$i"
    echo "ZADD zset:$i 1 m$i 2 n$i 3 o$i"
  done
} | cli >/dev/null
BEFORE_VERSION="$(engine_ids)"
BEFORE_PID="$(main_pid)"
BEFORE_SNAP="$(snapshot)"
echo "engine $BEFORE_VERSION, pid $BEFORE_PID, snapshot $BEFORE_SNAP"
[[ "$BEFORE_VERSION" == "$FROM_VERSION / $FROM_UPSTREAM" ]] || fail "before the upgrade the engine reports '$BEFORE_VERSION', want '$FROM_VERSION / $FROM_UPSTREAM'"
[[ "$FROM_UPSTREAM" != "$TO_UPSTREAM" ]] || echo "note: old and new packages carry the same upstream engine $FROM_UPSTREAM; the product version still has to change"

log "6. 导入新版本引擎包（先验证被篡改的签名会被拒绝）"
"$BIN/ciutil" sign-package "$WORK/keys/priv.b64" sycache "$TO_VERSION" "$PKG_ARCH" standard "$TO_TARBALL" "$WORK/engine.sig"
python3 - "$WORK/engine.sig" "$WORK/engine-tampered.sig" <<'PY'
import json, sys
d = json.load(open(sys.argv[1]))
s = d["signature"]
d["signature"] = s[:-6] + ("AAAAA=" if not s.endswith("AAAAA=") else "BBBBB=")
json.dump(d, open(sys.argv[2], "w"))
PY
code="$(curl -sk -o "$WORK/body" -w '%{http_code}' -b "$JAR" -H 'X-Requested-With: cacheos' -H "X-TOTP-Code: $("$BIN/ciutil" totp "$TOTP_SECRET")" \
  -F "package=@$TO_TARBALL" -F "signature=@$WORK/engine-tampered.sig" "$BASE/engine-packages")"
[[ "$code" == 400 ]] || fail "tampered signature not rejected (HTTP $code): $(cat "$WORK/body")"
echo "tampered signature rejected: $(jq -r .code "$WORK/body" 2>/dev/null)"
code="$(curl -sk -o "$WORK/body" -w '%{http_code}' -b "$JAR" -H 'X-Requested-With: cacheos' -H "X-TOTP-Code: $("$BIN/ciutil" totp "$TOTP_SECRET")" \
  -F "package=@$TO_TARBALL" -F "signature=@$WORK/engine.sig" "$BASE/engine-packages")"
[[ "$code" == 200 || "$code" == 201 ]] || fail "engine package import failed (HTTP $code): $(cat "$WORK/body")"

log "7. 单元升级到 $TO_VERSION"
api POST "/units/$UNIT_ID/upgrade" "{\"version\":\"$TO_VERSION\"}" >/dev/null; expect_status 202 upgrade
wait_op "$(jq -r .operation.id "$WORK/body")"
AFTER_VERSION="$(engine_ids)"; AFTER_PID="$(main_pid)"; AFTER_SNAP="$(snapshot)"
echo "engine $AFTER_VERSION, pid $AFTER_PID, snapshot $AFTER_SNAP, current -> $(readlink "$HOME_SY/current")"
[[ "$AFTER_VERSION" == "$TO_VERSION / $TO_UPSTREAM" ]] || fail "after the upgrade the engine reports '$AFTER_VERSION', want '$TO_VERSION / $TO_UPSTREAM'"
[[ "$AFTER_PID" != "$BEFORE_PID" ]] || fail "instance was not restarted (pid $AFTER_PID)"
[[ "$AFTER_SNAP" == "$BEFORE_SNAP" ]] || fail "data changed across the upgrade"
[[ "$(readlink "$HOME_SY/current")" == *"$TO_VERSION" ]] || fail "current does not point at $TO_VERSION"

log "8. 回滚到 $FROM_VERSION"
api POST "/hosts/$HOST_ID/switch-version" "{\"version\":\"$FROM_VERSION\"}" >/dev/null; expect_status 200 switch-version
api POST "/units/$UNIT_ID/actions/restart" >/dev/null
[[ "$(cat "$WORK/status")" == 200 || "$(cat "$WORK/status")" == 202 ]] || fail "restart: HTTP $(cat "$WORK/status")"
if [[ "$(jq -r '.operation.id // empty' "$WORK/body")" != "" ]]; then wait_op "$(jq -r .operation.id "$WORK/body")"; fi
for _ in $(seq 1 60); do [[ "$(engine_ids 2>/dev/null || true)" == "$BEFORE_VERSION" ]] && break; sleep 2; done
ROLLBACK_VERSION="$(engine_ids)"; ROLLBACK_SNAP="$(snapshot)"
echo "engine $ROLLBACK_VERSION, snapshot $ROLLBACK_SNAP, current -> $(readlink "$HOME_SY/current")"
[[ "$ROLLBACK_VERSION" == "$BEFORE_VERSION" ]] || fail "after the rollback the engine reports '$ROLLBACK_VERSION', want '$BEFORE_VERSION'"
[[ "$ROLLBACK_SNAP" == "$BEFORE_SNAP" ]] || fail "data changed across the rollback"

log "9. 模拟主机重启后的恢复（运行器不能真的重启，用 停单元 + 改开机标识 + 重启 agent 模拟）"
BOOT_FILE=/var/lib/sycache-agent/boot_id
test -s "$BOOT_FILE" || fail "agent did not record a boot id at $BOOT_FILE"
PID_BEFORE_BOOT="$(main_pid)"
systemctl stop "sycache@$PORT"          # 绕过 agent：意图仍是"应当运行"，就像整机断电后实例没了
[[ "$(systemctl is-active "sycache@$PORT" || true)" != active ]] || fail "unit still active after stop"
printf 'simulated-previous-boot' >"$BOOT_FILE"
systemctl restart sycache-agent
for _ in $(seq 1 60); do [[ "$(systemctl is-active "sycache@$PORT" || true)" == active ]] && break; sleep 2; done
[[ "$(systemctl is-active "sycache@$PORT" || true)" == active ]] || fail "instance was not started after the simulated reboot"
for _ in $(seq 1 30); do [[ "$(engine_ids 2>/dev/null || true)" == "$BEFORE_VERSION" ]] && break; sleep 2; done
[[ "$(engine_ids)" == "$BEFORE_VERSION" ]] || fail "instance did not come back ready after the simulated reboot"
[[ "$(main_pid)" != "$PID_BEFORE_BOOT" ]] || fail "instance pid unchanged; it was not restarted"
[[ "$(snapshot)" == "$BEFORE_SNAP" ]] || fail "data changed across the simulated reboot"
journalctl -u sycache-agent --no-pager | grep -q "started instance after host boot" || fail "agent did not log the boot recovery"
echo "recovered after simulated reboot: pid $PID_BEFORE_BOOT -> $(main_pid), data intact"

# 操作人在控制台停掉的实例，主机重启后不能被拉起来。
api POST "/units/$UNIT_ID/actions/stop" >/dev/null
[[ "$(cat "$WORK/status")" == 200 || "$(cat "$WORK/status")" == 202 ]] || fail "stop: HTTP $(cat "$WORK/status")"
if [[ "$(jq -r '.operation.id // empty' "$WORK/body")" != "" ]]; then wait_op "$(jq -r .operation.id "$WORK/body")"; fi
for _ in $(seq 1 30); do [[ "$(systemctl is-active "sycache@$PORT" || true)" != active ]] && break; sleep 1; done
[[ "$(systemctl is-active "sycache@$PORT" || true)" != active ]] || fail "console stop did not stop the unit"
printf 'another-simulated-boot' >"$BOOT_FILE"
systemctl restart sycache-agent
sleep 15
[[ "$(systemctl is-active "sycache@$PORT" || true)" != active ]] || fail "an instance stopped from the console was started after the simulated reboot"
echo "console-stopped instance stayed stopped after the simulated reboot"

log "PASS: $FROM_VERSION ($BEFORE_VERSION) -> $TO_VERSION ($AFTER_VERSION) -> $FROM_VERSION ($ROLLBACK_VERSION), data intact, bad signature rejected, boot recovery simulated"
