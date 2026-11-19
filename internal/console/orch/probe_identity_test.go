package orch

import (
	"context"
	"errors"
	"testing"
	"time"

	agentv1 "github.com/xiaoguan521/cacheos/api/gen/agent/v1"
	"github.com/xiaoguan521/cacheos/internal/console/store"
)

// probeIdentitySender：创建指令发送失败（模拟控制台在创建中途崩溃 / 超时），随后 Probe 回报同端口上的实例。
// report 收到本次创建请求，返回同端口实例的状态。
type probeIdentitySender struct {
	create *agentv1.CreateInstance
	report func(create *agentv1.CreateInstance) *agentv1.InstanceStatus
}

func (*probeIdentitySender) Online(uint) bool { return true }
func (s *probeIdentitySender) Send(_ context.Context, _ uint, m *agentv1.ServerMessage, _ time.Duration) (*agentv1.CommandResult, error) {
	if c := m.GetCreate(); c != nil {
		s.create = c
		return nil, errors.New("create command lost")
	}
	if m.GetProbe() != nil {
		return &agentv1.CommandResult{Status: agentv1.CommandResult_OK, Instance: s.report(s.create)}, nil
	}
	return nil, errors.New("unexpected command")
}

// scaleAddReplica 在一个主从单元里扩容一个从节点，返回操作最终状态。
func scaleAddReplica(t *testing.T, report func(*agentv1.CreateInstance) *agentv1.InstanceStatus) string {
	t.Helper()
	svc, _, u := createFixture(t)
	svc.GW = &probeIdentitySender{report: report}
	master := &store.Instance{UnitID: u.ID, HostID: 1, Port: 7001, Kind: "server", Desired: "master", Role: "master", State: "running"}
	added := &store.Instance{UnitID: u.ID, HostID: 1, Port: 7002, Kind: "server", Desired: "replica"}
	for _, in := range []*store.Instance{master, added} {
		if err := svc.Store.DB.Create(in).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := svc.Store.DB.Create(&store.ParamRevision{ID: u.RevisionID, UnitID: u.ID, Params: "{}"}).Error; err != nil {
		t.Fatal(err)
	}
	op := &store.Operation{UnitID: u.ID, Kind: "scale", Status: store.OpPrechecked}
	if err := svc.Store.DB.Create(op).Error; err != nil {
		t.Fatal(err)
	}
	_ = svc.runScale(context.Background(), &opRun{s: svc, op: op}, u.ID, ScaleSpec{AddedInstanceIDs: []uint{added.ID}})
	var got store.Operation
	if err := svc.Store.DB.First(&got, op.ID).Error; err != nil {
		t.Fatal(err)
	}
	return got.Status
}

func running(role, masterHost string, masterPort uint32) *agentv1.InstanceStatus {
	return &agentv1.InstanceStatus{Kind: agentv1.Kind_KIND_SERVER, State: agentv1.State_STATE_RUNNING, Role: role, MasterHost: masterHost, MasterPort: masterPort}
}

// Probe 按端口查询，不带"是谁创建的"。同端口上若是个运行中的 master，而这次要建的是指向主节点的从节点，
// 那它不是这次创建的实例（常见于遗留的实例或端口被占用）：不能记为创建成功。
func TestRunScaleRejectsAProbedInstanceWithTheWrongRole(t *testing.T) {
	status := scaleAddReplica(t, func(*agentv1.CreateInstance) *agentv1.InstanceStatus {
		return running("master", "", 0)
	})
	if status != store.OpPaused {
		t.Fatalf("operation %q, want %q: the probed instance is a master but a replica was requested", status, store.OpPaused)
	}
}

// 从节点必须正在复制这次请求里指定的主节点；复制别的主节点的从节点同样不是这次创建的。
func TestRunScaleRejectsAReplicaOfADifferentMaster(t *testing.T) {
	status := scaleAddReplica(t, func(create *agentv1.CreateInstance) *agentv1.InstanceStatus {
		return running("slave", "10.9.9.9", create.GetReplicaOf().GetPort()+1)
	})
	if status != store.OpPaused {
		t.Fatalf("operation %q, want %q: the probed replica follows another master", status, store.OpPaused)
	}
}

// 对照：确实属于这次创建的从节点（角色、复制的主节点都对），控制台崩溃后的合法重试必须仍被接受。
func TestRunScaleAcceptsTheReplicaItCreatedBeforeTheCommandWasLost(t *testing.T) {
	status := scaleAddReplica(t, func(create *agentv1.CreateInstance) *agentv1.InstanceStatus {
		r := create.GetReplicaOf()
		return running("slave", r.GetHost(), r.GetPort())
	})
	if status != store.OpApplied {
		t.Fatalf("operation %q, want %q: a legitimate retry after a lost create command must still work", status, store.OpApplied)
	}
}
