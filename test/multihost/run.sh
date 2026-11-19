#!/usr/bin/env bash
# 多主机切换演练：三个带 systemd 的容器当作三台被管主机（各有自己的文件系统、IP、agent），控制台跑在运行器上。
# 创建一主两从的主从单元（每台主机一个实例），写入数据，经控制台做协调切换，逐项核对：
#   - 三个实例确实落在三台不同的主机上，复制跨容器网络建立；
#   - 切换后恰好一个主节点，且换了主机；其余实例都指向新主节点；
#   - 切换后新主节点收到的写入在全部节点可见（含旧主节点）；
#   - 新主节点实例重启后仍是主节点（切换时角色已持久化）；旧主节点重启后是从节点、指向新主节点；
#   - 控制台的「问题」列表没有角色不符告警。
# 这是容器模拟的多主机：内核、时钟共享，网络是同一个 Docker 网桥，不是物理机。
#
# 需要 root。由 .github/workflows/multihost-switchover.yml 调用，环境变量：
#   WORK     工作目录（密钥、日志）
#   BIN      已用 CI 临时公钥构建好的 sycache-console / sycache-agent / sycache-wrapper / ciutil
#   FROM_DEB 数据面 DEB（已发布的资产）
#   PKG_ARCH amd64 | arm64
# 失败即退出；失败时打印各主机现场。运行器是一次性的，不做清理。
set -euo pipefail

: "${WORK:?}" "${BIN:?}" "${FROM_DEB:?}" "${PKG_ARCH:?}"
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
NET=cacheos-mh
SUBNET=172.28.0.0/24
GATEWAY=172.28.0.1
HOSTS=(mh-a mh-b mh-c)
declare -A PORT_OF
BASE=https://127.0.0.1:28443/api/v1
ADMIN_PW='C0nsole!2026Safe'
JAR="$WORK/cookies.txt"
SY=/home/atwasoft/sycache
mkdir -p "$WORK"

log() { printf '\n== %s\n' "$*"; }
diagnose() {
  echo "---- diagnostics ----"
  docker ps -a --format '{{.Names}} {{.Status}}' 2>&1 || true
  for h in "${HOSTS[@]}"; do
    echo "## $h"
    docker exec "$h" systemctl is-system-running 2>&1 || true
    docker exec "$h" systemctl --no-pager --failed 2>&1 | head -10 || true
    docker exec "$h" journalctl --no-pager -u sycache-agent -n 40 2>&1 | tail -40 || true
    docker exec "$h" bash -c 'ls /var/lib/sycache-agent/instances 2>/dev/null; systemctl list-units "sycache@*" --no-pager 2>/dev/null' 2>&1 || true
  done
  for h in "${HOSTS[@]}"; do
    p="${PORT_OF[$h]:-}"
    [[ -n "$p" ]] || continue
    echo "## $h:$p INFO replication"
    hcli "$h" "$p" INFO replication 2>&1 | tr -d '\r' | grep -E '^(role|master_host|master_port|master_link_status|master_sync_in_progress|slave[0-9]|connected_slaves|master_repl_offset)' || true
  done
  journalctl --no-pager -u sycache-console -n 60 2>&1 | tail -60 || true
  echo "---- end diagnostics ----"
}
fail() { echo "FAIL: $*" >&2; diagnose >&2; exit 1; }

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

wait_op() {
  local id="$1" st=""
  for _ in $(seq 1 240); do
    st="$(api GET "/operations/$id" | jq -r '.status // .operation.status // empty')"
    case "$st" in
      APPLIED) return 0 ;;
      FAILED|PAUSED|ROLLED_BACK|CANCELLED) fail "operation $id ended $st: $(cat "$WORK/body")" ;;
    esac
    sleep 2
  done
  fail "operation $id did not finish (last status: $st)"
}

# wait_for SECONDS DESCRIPTION CMD...：每 2 秒重试，直到命令成功。
wait_for() {
  local secs="$1" what="$2"; shift 2
  local end=$((SECONDS + secs))
  while ((SECONDS < end)); do "$@" >/dev/null 2>&1 && return 0; sleep 2; done
  fail "timed out waiting for: $what"
}

# 实例侧读写：容器里 agent 保存的 Web 命令行账号经 Unix Socket 访问。
hcli() {
  local c="$1" port="$2"; shift 2
  local pw
  pw="$(docker exec "$c" jq -r .webcli_password "/var/lib/sycache-agent/instances/$port.json")"
  docker exec -i "$c" "$SY/bin/sycache-cli" -s "/run/sycache/sycache-$port.sock" --user sycache-webcli --pass "$pw" --no-auth-warning "$@"
}
info_field() { hcli "$1" "$2" INFO replication | tr -d '\r' | awk -F: -v k="$3" '$1==k{print $2}'; }
role_of() { info_field "$1" "$2" role; }
systemd_up() { docker exec "$1" systemctl is-system-running 2>/dev/null | grep -qE 'running|degraded'; }
three_online() { [[ "$(api GET /hosts | jq '[.[]|select(.status=="online")]|length')" == 3 ]]; }
is_master() { [[ "$(role_of "$1" "$2" 2>/dev/null)" == master ]]; }
container_ip() { docker inspect -f "{{(index .NetworkSettings.Networks \"$NET\").IPAddress}}" "$1"; }

log "1. 建网络、镜像和三台被管主机（容器）"
docker network create --subnet "$SUBNET" --gateway "$GATEWAY" "$NET" >/dev/null
IMG="$WORK/image"; rm -rf "$IMG"; mkdir -p "$IMG/opt/cacheos/dataplane/packaging" "$IMG/opt/cacheos/bin"
cp "$FROM_DEB" "$IMG/sycache.deb"
# deploy/ 里的服务单元和 sudoers 是指向 dataplane/packaging 的符号链接：必须解引用，否则镜像里是悬空链接。
cp -rL "$ROOT/deploy" "$IMG/opt/cacheos/deploy"
cp -rL "$ROOT/dataplane/packaging/agent-scripts" "$IMG/opt/cacheos/dataplane/packaging/agent-scripts"
cp "$BIN/sycache-agent" "$BIN/sycache-wrapper" "$IMG/opt/cacheos/bin/"
cp "$ROOT/test/multihost/Dockerfile" "$IMG/Dockerfile"
docker build -q -t cacheos-mh-host "$IMG" >/dev/null
for i in "${!HOSTS[@]}"; do
  h="${HOSTS[$i]}"
  docker run -d --name "$h" --hostname "$h" --network "$NET" --ip "172.28.0.$((11 + i))" \
    --privileged --cgroupns=host --tmpfs /run --tmpfs /run/lock --tmpfs /tmp \
    -v /sys/fs/cgroup:/sys/fs/cgroup:rw cacheos-mh-host >/dev/null
done
for h in "${HOSTS[@]}"; do
  wait_for 90 "$h systemd up" systemd_up "$h"
  docker exec "$h" ls -la /opt/cacheos/deploy /opt/cacheos/bin /opt/cacheos/dataplane/packaging/agent-scripts
  docker exec "$h" bash /opt/cacheos/deploy/install-agent.sh /opt/cacheos/bin/sycache-agent /opt/cacheos/bin/sycache-wrapper >/dev/null
  echo "$h ip $(container_ip "$h"): $(docker exec "$h" "$SY/bin/sycache-server" --version)"
done

log "2. 控制台（运行器本机）启动，初始化，导入 License"
cat >"$WORK/console.env" <<ENV
CACHEOS_LISTEN=127.0.0.1:28443
CACHEOS_TLS_AUTO=1
CACHEOS_GRPC_LISTEN=0.0.0.0:29443
CACHEOS_GRPC_HOSTS=$GATEWAY
CACHEOS_GRPC_ADVERTISE=$GATEWAY:29443
ENV
"$ROOT/deploy/install-console.sh" "$BIN/sycache-console" "$WORK/console.env" >/dev/null
systemctl enable --now sycache-console >/dev/null
for _ in $(seq 1 60); do curl -sk "$BASE/setup/status" >/dev/null 2>&1 && break; sleep 1; done
curl -sk "$BASE/setup/status" | jq -e '.initialized == false' >/dev/null || fail "console did not start"
TOTP_SECRET="$(api POST /setup "{\"username\":\"admin\",\"password\":\"$ADMIN_PW\"}" | jq -r .totp_secret)"
expect_status 200 setup
api GET /license/request >"$WORK/license-request.json"; expect_status 200 license-request
"$BIN/ciutil" sign-license "$WORK/keys/priv.b64" "$WORK/license-request.json" "$WORK/license.raw"
api POST /license/import "$(jq -Rs '{raw: .}' <"$WORK/license.raw")" >/dev/null; expect_status 200 license-import

log "3. 三台主机各自注册，等待全部在线"
for h in "${HOSTS[@]}"; do
  cmd="$(api POST /hosts/enroll '{"zone":"ci"}' | jq -r .command)"; expect_status 200 enroll
  docker exec "$h" bash -c "$cmd" >/dev/null
done
wait_for 120 "three hosts online" three_online
api GET /hosts >"$WORK/hosts.json"
declare -A HID
for h in "${HOSTS[@]}"; do
  HID[$h]="$(jq -r --arg n "$h" '.[]|select(.hostname==$n or .name==$n)|.id' "$WORK/hosts.json" | head -1)"
  [[ -n "${HID[$h]}" ]] || fail "host $h not found in console: $(cat "$WORK/hosts.json")"
  echo "$h -> host id ${HID[$h]}, address $(jq -r --argjson i "${HID[$h]}" '.[]|select(.id==$i)|.address' "$WORK/hosts.json")"
done

log "4. 创建一主两从的主从单元，每台主机放一个实例"
api POST /units "{\"name\":\"mh\",\"mode\":\"replication\",\"memory_mb\":64,\"replicas\":2,\"host_ids\":[${HID[mh-a]},${HID[mh-b]},${HID[mh-c]}]}" >/dev/null
expect_status 202 create-unit
UNIT_ID="$(jq -r .unit.id "$WORK/body")"
wait_op "$(jq -r .operation.id "$WORK/body")"
api GET "/units/$UNIT_ID" >"$WORK/unit.json"
[[ "$(jq '.instances|length' "$WORK/unit.json")" == 3 ]] || fail "want 3 instances: $(cat "$WORK/unit.json")"
[[ "$(jq '[.instances[].host_id]|unique|length' "$WORK/unit.json")" == 3 ]] || fail "instances are not on three distinct hosts: $(jq -c '[.instances[]|{host,port}]' "$WORK/unit.json")"
jq -c '[.instances[]|{host,port,desired}]' "$WORK/unit.json"

# 实例 -> 容器 / 端口 / IP。
for h in "${HOSTS[@]}"; do
  PORT_OF[$h]="$(jq -r --argjson i "${HID[$h]}" '.instances[]|select(.host_id==$i)|.port' "$WORK/unit.json")"
done
masters() { local out=""; for h in "${HOSTS[@]}"; do [[ "$(role_of "$h" "${PORT_OF[$h]}" 2>/dev/null)" == master ]] && out+="$h "; done; echo "${out% }"; }
all_linked() {
  local m="$1" h
  for h in "${HOSTS[@]}"; do
    [[ "$h" == "$m" ]] && continue
    [[ "$(info_field "$h" "${PORT_OF[$h]}" master_link_status)" == up ]] || return 1
    [[ "$(info_field "$h" "${PORT_OF[$h]}" master_host)" == "$(container_ip "$m")" ]] || return 1
    [[ "$(info_field "$h" "${PORT_OF[$h]}" master_port)" == "${PORT_OF[$m]}" ]] || return 1
  done
}

OLD_MASTER="$(masters)"
[[ "$OLD_MASTER" != *" "* && -n "$OLD_MASTER" ]] || fail "expected exactly one master after creation, got: '$OLD_MASTER'"
echo "master: $OLD_MASTER (port ${PORT_OF[$OLD_MASTER]}, ip $(container_ip "$OLD_MASTER"))"
wait_for 60 "both replicas linked across containers" all_linked "$OLD_MASTER"

log "5. 在主节点写入数据，核对两个从节点（在另外两个容器里）都复制到"
{
  for i in $(seq 1 200); do echo "SET before:$i v$i"; done
  for i in $(seq 1 20); do echo "HSET hash:$i f a$i"; echo "RPUSH list:$i x$i"; done
} | hcli "$OLD_MASTER" "${PORT_OF[$OLD_MASTER]}" >/dev/null
EXPECT_SIZE="$(hcli "$OLD_MASTER" "${PORT_OF[$OLD_MASTER]}" DBSIZE | tr -d '\r')"
echo "master DBSIZE $EXPECT_SIZE"
dbsize_is() { [[ "$(hcli "$1" "$2" DBSIZE | tr -d '\r')" == "$3" ]]; }
for h in "${HOSTS[@]}"; do
  wait_for 60 "$h holds $EXPECT_SIZE keys" dbsize_is "$h" "${PORT_OF[$h]}" "$EXPECT_SIZE"
done

log "6. 协调切换（控制台发起）"
api POST "/units/$UNIT_ID/failover" >/dev/null; expect_status 202 failover
wait_op "$(jq -r .operation.id "$WORK/body")"
NEW_MASTER=""
for _ in $(seq 1 30); do
  m="$(masters)"
  if [[ -n "$m" && "$m" != *" "* && "$m" != "$OLD_MASTER" ]]; then NEW_MASTER="$m"; break; fi
  sleep 2
done
[[ -n "$NEW_MASTER" ]] || fail "after the switchover the masters are '$(masters)' (old master was $OLD_MASTER)"
echo "new master: $NEW_MASTER (port ${PORT_OF[$NEW_MASTER]}, ip $(container_ip "$NEW_MASTER"))"
wait_for 60 "all other instances replicate from the new master" all_linked "$NEW_MASTER"
[[ "$(role_of "$OLD_MASTER" "${PORT_OF[$OLD_MASTER]}")" == slave ]] || fail "old master did not become a replica"

log "7. 切换后在新主节点写入，三台主机都可见"
{ for i in $(seq 1 100); do echo "SET after:$i w$i"; done; } | hcli "$NEW_MASTER" "${PORT_OF[$NEW_MASTER]}" >/dev/null
EXPECT_SIZE="$(hcli "$NEW_MASTER" "${PORT_OF[$NEW_MASTER]}" DBSIZE | tr -d '\r')"
for h in "${HOSTS[@]}"; do
  wait_for 60 "$h holds $EXPECT_SIZE keys after the switchover" dbsize_is "$h" "${PORT_OF[$h]}" "$EXPECT_SIZE"
done
[[ "$(hcli "$OLD_MASTER" "${PORT_OF[$OLD_MASTER]}" GET after:100 | tr -d '\r')" == w100 ]] || fail "old master does not see a write made on the new master"
echo "all three hosts hold $EXPECT_SIZE keys"

log "8. 控制台「问题」列表不应有角色不符告警"
api GET "/units/$UNIT_ID" >"$WORK/unit.json"
jq -c '.problems' "$WORK/unit.json"
if jq -e '[.problems[]|select(test("角色为"))]|length>0' "$WORK/unit.json" >/dev/null; then fail "console reports a role mismatch after the switchover: $(jq -c .problems "$WORK/unit.json")"; fi

log "9. 新主节点实例重启后仍是主节点（切换时角色已持久化），旧主节点重启后是从节点"
PID_BEFORE="$(docker exec "$NEW_MASTER" systemctl show -p MainPID --value "sycache@${PORT_OF[$NEW_MASTER]}")"
docker exec "$NEW_MASTER" systemctl restart "sycache@${PORT_OF[$NEW_MASTER]}"
PID_AFTER="$(docker exec "$NEW_MASTER" systemctl show -p MainPID --value "sycache@${PORT_OF[$NEW_MASTER]}")"
[[ "$PID_BEFORE" != "$PID_AFTER" ]] || fail "new master was not restarted"
wait_for 60 "new master is back and still a master" is_master "$NEW_MASTER" "${PORT_OF[$NEW_MASTER]}"
[[ "$(role_of "$NEW_MASTER" "${PORT_OF[$NEW_MASTER]}")" == master ]] || fail "new master came back as '$(role_of "$NEW_MASTER" "${PORT_OF[$NEW_MASTER]}")' after a restart: the role was not persisted"
[[ "$(hcli "$NEW_MASTER" "${PORT_OF[$NEW_MASTER]}" DBSIZE | tr -d '\r')" == "$EXPECT_SIZE" ]] || fail "new master lost data across the restart"
wait_for 60 "replicas re-attach to the restarted new master" all_linked "$NEW_MASTER"

docker exec "$OLD_MASTER" systemctl restart "sycache@${PORT_OF[$OLD_MASTER]}"
wait_for 60 "old master is back as a replica of the new master" all_linked "$NEW_MASTER"
[[ "$(role_of "$OLD_MASTER" "${PORT_OF[$OLD_MASTER]}")" == slave ]] || fail "old master came back as a master after a restart"
echo "after restarting both: master stays $NEW_MASTER, $OLD_MASTER is a replica of it"

log "PASS: three container hosts, replication across hosts, switchover $OLD_MASTER -> $NEW_MASTER, writes visible on all hosts, roles survive instance restarts, no role-mismatch alert"
