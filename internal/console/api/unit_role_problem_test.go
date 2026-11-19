package api

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/xiaoguan521/cacheos/internal/console/store"
)

func roleProblems(t *testing.T, mode string, desired, role string) []string {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	h := store.Host{Name: "h1", Hostname: "h1.local", Address: "10.0.0.1", Status: "online"}
	if err := st.DB.Create(&h).Error; err != nil {
		t.Fatal(err)
	}
	u := store.Unit{Name: "u1", Mode: mode, Status: "running"}
	if err := st.DB.Create(&u).Error; err != nil {
		t.Fatal(err)
	}
	in := store.Instance{UnitID: u.ID, HostID: h.ID, Port: 7001, Kind: "server", Desired: desired, Role: role, State: "running", LinkStatus: "up"}
	if err := st.DB.Create(&in).Error; err != nil {
		t.Fatal(err)
	}
	s := &Server{Store: st}
	return s.unitView(u, true).Problems
}

func hasRoleProblem(problems []string) bool {
	for _, p := range problems {
		if strings.Contains(p, "角色") {
			return true
		}
	}
	return false
}

// 主从形态里实例上报的角色和控制台期望的不一致，要在单元的问题列表里看到：
// 典型是主机重启后拉起的旧主节点配置里仍是主节点，却已经被切换成从节点。
func TestUnitViewFlagsAReplicationInstanceWhoseRoleIsNotTheExpectedOne(t *testing.T) {
	if p := roleProblems(t, store.ModeReplication, "replica", "master"); !hasRoleProblem(p) {
		t.Fatalf("expected replica reporting master to be flagged, problems = %v", p)
	}
	if p := roleProblems(t, store.ModeReplication, "master", "slave"); !hasRoleProblem(p) {
		t.Fatalf("expected master reporting slave to be flagged, problems = %v", p)
	}
}

// 角色一致、尚未上报角色、或由哨兵 / 集群自己切换角色的形态，不报这类问题（那两种形态的期望角色不跟着切换更新）。
func TestUnitViewDoesNotFlagRolesThatAreExpectedToMove(t *testing.T) {
	cases := []struct{ mode, desired, role string }{
		{store.ModeReplication, "master", "master"},
		{store.ModeReplication, "replica", "slave"},
		{store.ModeReplication, "replica", ""},
		{store.ModeSentinel, "replica", "master"},
		{store.ModeCluster, "replica", "master"},
	}
	for _, c := range cases {
		if p := roleProblems(t, c.mode, c.desired, c.role); hasRoleProblem(p) {
			t.Errorf("%s desired=%s role=%q flagged: %v", c.mode, c.desired, c.role, p)
		}
	}
}
