package orch

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/xiaoguan521/cacheos/api/gen/agent/v1"
	"github.com/xiaoguan521/cacheos/internal/agent/instance"
	"github.com/xiaoguan521/cacheos/internal/console/store"
)

// managerSender 把控制台的指令交给真实的 agent Manager，wrapper 用假的。
type managerSender struct{ m *instance.Manager }

func (*managerSender) Online(uint) bool { return true }
func (s *managerSender) Send(ctx context.Context, _ uint, msg *agentv1.ServerMessage, _ time.Duration) (*agentv1.CommandResult, error) {
	if c := msg.GetCreate(); c != nil {
		st, err := s.m.Create(ctx, c)
		if err != nil {
			code := "INTERNAL"
			var ie *instance.Error
			if errors.As(err, &ie) {
				code = ie.Code
			}
			return &agentv1.CommandResult{Status: agentv1.CommandResult_FAILED, ErrorCode: code, Message: err.Error()}, nil
		}
		return &agentv1.CommandResult{Status: agentv1.CommandResult_OK, Instance: st}, nil
	}
	if p := msg.GetProbe(); p != nil {
		return &agentv1.CommandResult{Status: agentv1.CommandResult_OK, Instance: s.m.Status(ctx, p.Port)}, nil
	}
	return nil, errors.New("unexpected command")
}

// 扩容因 agent 启动失败而暂停后，故障解除、恢复操作要真的再尝试创建，
// 而不是撞上上次留下的实例目录，得到 "already exists" 再次暂停。
func TestResumedScaleRetriesCreateAfterStartFailure(t *testing.T) {
	svc, _, u := createFixture(t)
	base := t.TempDir()
	l := instance.Layout{Root: filepath.Join(base, "root"), RunDir: filepath.Join(base, "run"), LogDir: filepath.Join(base, "log"), StateDir: filepath.Join(base, "state")}
	if err := os.MkdirAll(filepath.Join(l.Root, "instances"), 0o755); err != nil {
		t.Fatal(err)
	}
	starts := 0
	m := &instance.Manager{L: l, ReadyTimeout: 50 * time.Millisecond, Active: func(context.Context, uint32, agentv1.Kind) bool { return false }}
	m.Run = func(_ context.Context, args ...string) (string, error) {
		if args[0] == "start" {
			starts++
			if starts == 1 {
				return "", errors.New("temporary wrapper failure")
			}
		}
		return "", nil
	}
	svc.GW = &managerSender{m: m}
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
	if err := svc.Store.DB.Create(&store.ParamRevision{ID: u.RevisionID, UnitID: u.ID, Params: `{"maxmemory":"64mb"}`}).Error; err != nil {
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
	op, err := svc.ScaleUnit(u.ID, ScaleSpec{Replicas: &target}, "alice")
	if err != nil {
		t.Fatal(err)
	}
	svc.Wait()
	if _, err := svc.ResumeOperation(op.ID, "bob"); err != nil {
		t.Fatal(err)
	}
	svc.Wait()
	var resumed store.Operation
	if err := svc.Store.DB.First(&resumed, op.ID).Error; err != nil {
		t.Fatal(err)
	}
	if starts != 2 {
		t.Fatalf("wrapper start called %d times; the resumed scale must retry the start (error: %q)", starts, resumed.Error)
	}
	if strings.Contains(resumed.Error, "already exists") {
		t.Fatalf("resumed scale hit leftovers of the failed create: %q", resumed.Error)
	}
}
