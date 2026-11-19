package orch

import (
	"context"
	"errors"
	"testing"
	"time"

	agentv1 "github.com/xiaoguan521/cacheos/api/gen/agent/v1"
	"github.com/xiaoguan521/cacheos/internal/console/store"
)

// createAlwaysFails：创建指令发送失败，Probe 回报实例已停止，扩容会因此暂停。
type createAlwaysFails struct{ creates int }

func (*createAlwaysFails) Online(uint) bool { return true }
func (s *createAlwaysFails) Send(_ context.Context, _ uint, m *agentv1.ServerMessage, _ time.Duration) (*agentv1.CommandResult, error) {
	if m.GetCreate() != nil {
		s.creates++
		return nil, errors.New("create failed")
	}
	if p := m.GetProbe(); p != nil {
		return &agentv1.CommandResult{Status: agentv1.CommandResult_OK, Instance: &agentv1.InstanceStatus{Port: p.Port, State: agentv1.State_STATE_STOPPED}}, nil
	}
	return nil, errors.New("unexpected command")
}

// 扩容因创建失败暂停后，同一目标再提交一次不能直接报成功：
// 那个没建好的实例会被当成已有副本，操作不再下发任何创建指令。
func TestScaleUnitRefusesWhilePausedScaleHasUnfinishedInstances(t *testing.T) {
	svc, _, u := createFixture(t)
	sender := &createAlwaysFails{}
	svc.GW = sender
	h2 := store.Host{Name: "h2", Hostname: "h2.local", Address: "10.0.0.2", Status: "online"}
	h3 := store.Host{Name: "h3", Hostname: "h3.local", Address: "10.0.0.3", Status: "online"}
	for _, h := range []*store.Host{&h2, &h3} {
		if err := svc.Store.DB.Create(h).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := svc.Store.DB.Model(&store.Host{}).Where("id = ?", 1).Update("status", "online").Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.Store.DB.Model(&store.Unit{}).Where("id = ?", u.ID).Updates(map[string]any{"shards": 1, "replicas": 1, "memory_mb": 64, "status": "running"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.Store.DB.Create(&store.ParamRevision{ID: u.RevisionID, UnitID: u.ID, Params: "{}"}).Error; err != nil {
		t.Fatal(err)
	}
	for _, in := range []*store.Instance{
		{UnitID: u.ID, HostID: 1, Port: 7001, Kind: "server", Desired: "master", State: "running"},
		{UnitID: u.ID, HostID: h2.ID, Port: 7002, Kind: "server", Desired: "replica", State: "running"},
	} {
		if err := svc.Store.DB.Create(in).Error; err != nil {
			t.Fatal(err)
		}
	}
	target := uint32(2)
	first, err := svc.ScaleUnit(u.ID, ScaleSpec{Replicas: &target}, "alice")
	if err != nil {
		t.Fatal(err)
	}
	svc.Wait()
	var firstOp store.Operation
	if err := svc.Store.DB.First(&firstOp, first.ID).Error; err != nil {
		t.Fatal(err)
	}
	if firstOp.Status != store.OpPaused {
		t.Fatalf("first scale status %q, want %q", firstOp.Status, store.OpPaused)
	}

	if _, err := svc.ScaleUnit(u.ID, ScaleSpec{Replicas: &target}, "alice"); !errors.Is(err, store.ErrUnitBusy) {
		t.Fatalf("second scale err = %v; want ErrUnitBusy while the paused scale still has an unfinished instance", err)
	}
	var instances int64
	svc.Store.DB.Model(&store.Instance{}).Where("unit_id = ?", u.ID).Count(&instances)
	if instances != 3 {
		t.Fatalf("%d instances after refused request, want 3 (no new rows)", instances)
	}
}
