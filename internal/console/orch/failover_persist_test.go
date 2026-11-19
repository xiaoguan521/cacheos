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

// failoverSender 模拟一对主从：协调切换后两个实例互换角色；记录 SetReplication。
type failoverSender struct {
	mu          sync.Mutex
	roles       map[uint32]string // 端口 → master | slave
	replication []*agentv1.SetReplication
	replFails   bool
}

func (*failoverSender) Online(uint) bool { return true }
func (f *failoverSender) Send(_ context.Context, _ uint, m *agentv1.ServerMessage, _ time.Duration) (*agentv1.CommandResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch b := m.Body.(type) {
	case *agentv1.ServerMessage_Failover:
		for p, r := range f.roles {
			if r == "master" {
				f.roles[p] = "slave"
			} else {
				f.roles[p] = "master"
			}
		}
		return &agentv1.CommandResult{Status: agentv1.CommandResult_OK}, nil
	case *agentv1.ServerMessage_Probe:
		p := b.Probe.Port
		st := &agentv1.InstanceStatus{Port: p, Kind: agentv1.Kind_KIND_SERVER, State: agentv1.State_STATE_RUNNING, Role: f.roles[p]}
		if p == 7001 && f.roles[p] == "slave" {
			// 引擎的 FAILOVER 会让旧主节点改成新主节点（10.0.0.2:7002）的从节点，探测能看到上游。
			st.MasterHost, st.MasterPort = "10.0.0.2", 7002
		}
		return &agentv1.CommandResult{Status: agentv1.CommandResult_OK, Instance: st}, nil
	case *agentv1.ServerMessage_Replication:
		if f.replFails {
			return nil, errors.New("agent unreachable")
		}
		f.replication = append(f.replication, b.Replication)
		return &agentv1.CommandResult{Status: agentv1.CommandResult_OK}, nil
	}
	return nil, errors.New("unexpected command")
}

func failoverFixture(t *testing.T) (*Service, *failoverSender, *store.Unit) {
	t.Helper()
	svc, _, u := createFixture(t)
	h2 := store.Host{Name: "h2", Hostname: "h2.local", Address: "10.0.0.2", Status: "online"}
	if err := svc.Store.DB.Create(&h2).Error; err != nil {
		t.Fatal(err)
	}
	for _, in := range []*store.Instance{
		{UnitID: u.ID, HostID: 1, Port: 7001, Kind: "server", Desired: "master", Role: "master", State: "running"},
		{UnitID: u.ID, HostID: h2.ID, Port: 7002, Kind: "server", Desired: "replica", Role: "slave", State: "running"},
	} {
		if err := svc.Store.DB.Create(in).Error; err != nil {
			t.Fatal(err)
		}
	}
	snd := &failoverSender{roles: map[uint32]string{7001: "master", 7002: "slave"}}
	svc.GW = snd
	return svc, snd, u
}

// 协调切换后，新主节点磁盘上的配置还写着 replicaof 旧主：它一重启就变回旧主的从节点，
// 而旧主已把配置改成 replicaof 新主，两边互为从节点，整组没有可写主。
// 所以切换成功后必须让新主节点把"我是主节点"写进配置（REPLICAOF NO ONE + CONFIG REWRITE）。
func TestFailoverPersistsTheNewMastersRole(t *testing.T) {
	svc, snd, u := failoverFixture(t)
	op, err := svc.Failover(u.ID, "alice")
	if err != nil {
		t.Fatal(err)
	}
	svc.Wait()
	var got store.Operation
	if err := svc.Store.DB.First(&got, op.ID).Error; err != nil {
		t.Fatal(err)
	}
	if got.Status != store.OpApplied {
		t.Fatalf("operation %s: %s", got.Status, got.Error)
	}
	if len(snd.replication) != 1 {
		t.Fatalf("%d SetReplication commands, want exactly one for the new master", len(snd.replication))
	}
	r := snd.replication[0]
	if r.Port != 7002 || r.ReplicaOf != nil {
		t.Fatalf("SetReplication = port %d replica_of %v; want port 7002 (the new master) with no master", r.Port, r.ReplicaOf)
	}
}

// 持久化失败不能被吞掉：切换本身成功，但新主的配置没写，它下次重启就会让整组没有主，操作人必须看到。
func TestFailoverReportsWhenTheNewMastersRoleCannotBePersisted(t *testing.T) {
	svc, snd, u := failoverFixture(t)
	snd.replFails = true
	op, err := svc.Failover(u.ID, "alice")
	if err != nil {
		t.Fatal(err)
	}
	svc.Wait()
	var got store.Operation
	if err := svc.Store.DB.First(&got, op.ID).Error; err != nil {
		t.Fatal(err)
	}
	if got.Status != store.OpFailed {
		t.Fatalf("operation status %q, want FAILED so the operator sees the unpersisted role", got.Status)
	}
}
