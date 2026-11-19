package instance

import (
	"context"
	"os"
	"strconv"
	"testing"

	agentv1 "github.com/xiaoguan521/cacheos/api/gen/agent/v1"
)

// switchedPair 起一对主从，对主节点做协调切换（与控制台的 failover 一致：只有旧主节点被 CONFIG REWRITE），
// 返回 manager、旧主端口、新主端口。
func switchedPair(t *testing.T) (m *Manager, oldMaster, newMaster uint32) {
	t.Helper()
	bin := os.Getenv("SYCACHE_BIN")
	if bin == "" {
		t.Skip("SYCACHE_BIN not set")
	}
	base, err := os.MkdirTemp("/tmp", "sc")
	if err != nil {
		t.Fatal(err)
	}
	l := Layout{Root: base + "/opt", RunDir: base + "/run", LogDir: base + "/log", StateDir: base + "/state"}
	for _, d := range []string{l.Root + "/instances", l.RunDir, l.LogDir} {
		_ = os.MkdirAll(d, 0o755)
	}
	m = &Manager{L: l}
	m.Run = fakeWrapper(t, bin, l)
	ctx := context.Background()
	oldMaster, newMaster = freePort(t), freePort(t)
	t.Cleanup(func() {
		for _, p := range []uint32{oldMaster, newMaster} {
			_, _ = m.Run(ctx, "stop", strconv.Itoa(int(p)))
		}
		os.RemoveAll(base)
	})
	params := map[string]string{"maxmemory": "64mb", "save": "", "appendonly": "no"}
	if _, err := m.Create(ctx, &agentv1.CreateInstance{Port: oldMaster, Params: params, RevisionId: "p00000001", Masterauth: "repl-secret"}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Create(ctx, &agentv1.CreateInstance{Port: newMaster, Params: params, RevisionId: "p00000001", Masterauth: "repl-secret",
		ReplicaOf: &agentv1.ReplicaOf{Host: "127.0.0.1", Port: oldMaster}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		s := m.Status(ctx, newMaster)
		return s.GetMasterLinkStatus() == "up"
	})
	if _, err := m.Failover(ctx, &agentv1.Failover{Port: oldMaster, Mode: agentv1.Failover_COORDINATED, TimeoutMs: 5000}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		return m.Status(ctx, oldMaster).GetRole() == "slave" && m.Status(ctx, newMaster).GetRole() == "master"
	})
	return m, oldMaster, newMaster
}

// 切换后让新主节点写入"我是主节点"（控制台现在会发 SetReplication），它重启后仍是主，整组有可写主。
func TestIntegrationNewMasterKeepsItsRoleAcrossRestartAfterSwitchover(t *testing.T) {
	m, oldMaster, newMaster := switchedPair(t)
	ctx := context.Background()
	if _, err := m.SetReplication(ctx, &agentv1.SetReplication{Port: newMaster}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Action(ctx, newMaster, agentv1.InstanceAction_RESTART); err != nil {
		t.Fatal(err)
	}
	if got := m.Status(ctx, newMaster).GetRole(); got != "master" {
		t.Fatalf("new master came back as %q after a restart; the cluster has no writable master", got)
	}
	_ = oldMaster
}

// 对照：不持久化时，切换后重启新主节点会让两个节点互为从节点（这正是控制台不发 SetReplication 时的缺陷）。
// 这是引擎的行为（FAILOVER 不改写配置），留作特征测试：它若哪天不再成立，说明上游改了，需要重新评估。
func TestIntegrationWithoutPersistingARestartedNewMasterBecomesAReplicaAgain(t *testing.T) {
	m, _, newMaster := switchedPair(t)
	ctx := context.Background()
	if _, err := m.Action(ctx, newMaster, agentv1.InstanceAction_RESTART); err != nil {
		t.Fatal(err)
	}
	if got := m.Status(ctx, newMaster).GetRole(); got != "slave" {
		t.Fatalf("role after restart without persisting = %q; expected slave (the hazard this guards against)", got)
	}
}
