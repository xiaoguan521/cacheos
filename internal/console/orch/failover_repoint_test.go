package orch

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	agentv1 "github.com/xiaoguan521/cacheos/api/gen/agent/v1"
	"github.com/xiaoguan521/cacheos/internal/console/store"
)

// threeNodeSender 模拟一主两从的协调切换：旧主节点（7001）变成新主节点（7002）的从节点，
// 但没被提升的第三个节点（7003）仍然挂在旧主节点下面——引擎的 FAILOVER 不会替它改上游。
type threeNodeSender struct {
	mu       sync.Mutex
	role     map[uint32]string
	upHost   map[uint32]string
	upPort   map[uint32]uint32
	repl     []*agentv1.SetReplication
	replFail map[uint32]bool
}

func (*threeNodeSender) Online(uint) bool { return true }
func (f *threeNodeSender) Send(_ context.Context, _ uint, m *agentv1.ServerMessage, _ time.Duration) (*agentv1.CommandResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch b := m.Body.(type) {
	case *agentv1.ServerMessage_Failover:
		f.role[7001], f.role[7002] = "slave", "master"
		f.upHost[7001], f.upPort[7001] = "10.0.0.2", 7002
		delete(f.upHost, 7002)
		return &agentv1.CommandResult{Status: agentv1.CommandResult_OK}, nil
	case *agentv1.ServerMessage_Probe:
		p := b.Probe.Port
		return &agentv1.CommandResult{Status: agentv1.CommandResult_OK, Instance: &agentv1.InstanceStatus{
			Port: p, Kind: agentv1.Kind_KIND_SERVER, State: agentv1.State_STATE_RUNNING, Role: f.role[p],
			MasterHost: f.upHost[p], MasterPort: f.upPort[p]}}, nil
	case *agentv1.ServerMessage_Replication:
		if f.replFail[b.Replication.Port] {
			return nil, errors.New("agent unreachable")
		}
		f.repl = append(f.repl, b.Replication)
		if r := b.Replication.ReplicaOf; r != nil {
			f.upHost[b.Replication.Port], f.upPort[b.Replication.Port] = r.Host, r.Port
		}
		return &agentv1.CommandResult{Status: agentv1.CommandResult_OK}, nil
	}
	return nil, errors.New("unexpected command")
}

func threeNodeFixture(t *testing.T) (*Service, *threeNodeSender, *store.Unit) {
	t.Helper()
	svc, _, u := createFixture(t) // 主机 1：10.0.0.1
	hosts := []store.Host{
		{Name: "h2", Hostname: "h2.local", Address: "10.0.0.2", Status: "online"},
		{Name: "h3", Hostname: "h3.local", Address: "10.0.0.3", Status: "online"},
	}
	for i := range hosts {
		if err := svc.Store.DB.Create(&hosts[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, in := range []*store.Instance{
		{UnitID: u.ID, HostID: 1, Port: 7001, Kind: "server", Desired: "master", Role: "master", State: "running"},
		{UnitID: u.ID, HostID: hosts[0].ID, Port: 7002, Kind: "server", Desired: "replica", Role: "slave", State: "running"},
		{UnitID: u.ID, HostID: hosts[1].ID, Port: 7003, Kind: "server", Desired: "replica", Role: "slave", State: "running"},
	} {
		if err := svc.Store.DB.Create(in).Error; err != nil {
			t.Fatal(err)
		}
	}
	snd := &threeNodeSender{
		role:     map[uint32]string{7001: "master", 7002: "slave", 7003: "slave"},
		upHost:   map[uint32]string{7002: "10.0.0.1", 7003: "10.0.0.1"},
		upPort:   map[uint32]uint32{7002: 7001, 7003: 7001},
		replFail: map[uint32]bool{},
	}
	svc.GW = snd
	return svc, snd, u
}

func runFailover(t *testing.T, svc *Service, unitID uint) store.Operation {
	t.Helper()
	op, err := svc.Failover(unitID, "alice")
	if err != nil {
		t.Fatal(err)
	}
	svc.Wait()
	var got store.Operation
	if err := svc.Store.DB.First(&got, op.ID).Error; err != nil {
		t.Fatal(err)
	}
	return got
}

// 一主多从切换后，没被提升的那个从节点仍然从旧主节点复制：旧主节点现在是从节点，于是形成 新主 → 旧主 → 该节点
// 的链，复制延迟叠加，旧主节点一停该节点就失去上游。切换必须把它重新指向新主节点（并写进配置）。
func TestFailoverRepointsReplicasStillFollowingTheOldMaster(t *testing.T) {
	svc, snd, u := threeNodeFixture(t)
	if got := runFailover(t, svc, u.ID); got.Status != store.OpApplied {
		t.Fatalf("operation %s: %s", got.Status, got.Error)
	}
	var repoint *agentv1.SetReplication
	for _, r := range snd.repl {
		if r.Port == 7003 {
			repoint = r
		}
		if r.Port == 7001 {
			t.Fatalf("the old master already follows the new master; it must not be re-pointed again: %v", r)
		}
	}
	if repoint == nil || repoint.ReplicaOf == nil {
		t.Fatalf("replica 7003 was not re-pointed to the new master; SetReplication commands: %v", snd.repl)
	}
	if repoint.ReplicaOf.Host != "10.0.0.2" || repoint.ReplicaOf.Port != 7002 {
		t.Fatalf("7003 re-pointed to %s:%d, want the new master 10.0.0.2:7002", repoint.ReplicaOf.Host, repoint.ReplicaOf.Port)
	}
}

// 重新指向失败不能被吞掉：该节点会一直留在旧主节点下面，操作人必须看到。
func TestFailoverReportsWhenAReplicaCannotBeRepointed(t *testing.T) {
	svc, snd, u := threeNodeFixture(t)
	snd.replFail[7003] = true
	if got := runFailover(t, svc, u.ID); got.Status != store.OpFailed {
		t.Fatalf("operation status %q, want FAILED so the operator sees the replica still following the old master", got.Status)
	}
}
