package instance

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"testing"
	"time"

	agentv1 "github.com/xiaoguan521/cacheos/api/gen/agent/v1"
)

func boolp(b bool) *bool { return &b }

// bootFixture 给每个端口写一份状态；intent 为 nil 表示老实例（状态里没有"应运行"字段）。
func bootFixture(t *testing.T, intents map[uint32]*bool) (*Manager, *startLog) {
	t.Helper()
	m := newWebCLITestManager(t, 0, nil)
	for port, intent := range intents {
		if err := m.save(&State{Port: port, Kind: agentv1.Kind_KIND_SERVER, DesiredRunning: intent}); err != nil {
			t.Fatal(err)
		}
	}
	l := &startLog{}
	m.Run = l.run
	m.Active = func(_ context.Context, port uint32, _ agentv1.Kind) bool { return l.running(port) }
	return m, l
}

// startLog 记录 wrapper 的调用，并把 start 过的端口视为在运行。
type startLog struct {
	mu       sync.Mutex
	started  []uint32
	up       map[uint32]bool
	inflight int
	peak     int
	failPort uint32
	hold     time.Duration
}

func (l *startLog) run(_ context.Context, args ...string) (string, error) {
	port64, _ := strconv.ParseUint(args[1], 10, 32)
	port := uint32(port64)
	l.mu.Lock()
	l.inflight++
	if l.inflight > l.peak {
		l.peak = l.inflight
	}
	hold := l.hold
	l.mu.Unlock()
	if hold > 0 {
		time.Sleep(hold)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.inflight--
	if args[0] == "start" {
		l.started = append(l.started, port)
		if port == l.failPort {
			return "boom", errors.New("unit failed to start")
		}
		if l.up == nil {
			l.up = map[uint32]bool{}
		}
		l.up[port] = true
	}
	return "", nil
}

func (l *startLog) running(port uint32) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.up[port]
}

func (l *startLog) startedPorts() []uint32 {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := append([]uint32(nil), l.started...)
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func setBoot(m *Manager, id string) { m.BootID = func() (string, error) { return id, nil } }

func samePorts(a, b []uint32) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// 控制台的启动 / 重启 / 停止要记下实例是否应当运行，开机恢复才知道该拉起谁。
func TestActionRecordsWhetherTheInstanceShouldRun(t *testing.T) {
	m, _ := bootFixture(t, map[uint32]*bool{7001: nil})
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	_, _ = m.Action(ctx, 7001, agentv1.InstanceAction_START) // 等就绪会因 ctx 超时返回，意图在启动命令成功后就已记下
	if st, _ := m.Load(7001); st.DesiredRunning == nil || !*st.DesiredRunning {
		t.Fatalf("after START DesiredRunning = %v, want true", st.DesiredRunning)
	}
	if _, err := m.Action(context.Background(), 7001, agentv1.InstanceAction_STOP); err != nil {
		t.Fatal(err)
	}
	if st, _ := m.Load(7001); st.DesiredRunning == nil || *st.DesiredRunning {
		t.Fatalf("after STOP DesiredRunning = %v, want false", st.DesiredRunning)
	}
}

// 只在"新的一次开机"后恢复；老实例（状态里没有该字段）、被人停掉的实例、本来就在运行的实例都不动。
func TestRecoverAfterBootStartsOnlyInstancesThatShouldRun(t *testing.T) {
	m, l := bootFixture(t, map[uint32]*bool{7001: boolp(true), 7002: boolp(true), 7003: boolp(false), 7004: nil})
	l.up = map[uint32]bool{7002: true}
	ctx := context.Background()

	setBoot(m, "boot-A")
	m.RecoverAfterBoot(ctx) // 第一次运行：没有上次开机记录，无法判断是不是新开机，只记录
	if got := l.startedPorts(); len(got) != 0 {
		t.Fatalf("first run started %v; with no previous boot id nothing may start", got)
	}

	m.RecoverAfterBoot(ctx) // 同一次开机里 agent 重启：不恢复
	if got := l.startedPorts(); len(got) != 0 {
		t.Fatalf("same boot started %v", got)
	}

	setBoot(m, "boot-B") // 主机重启了
	m.RecoverAfterBoot(ctx)
	if got := l.startedPorts(); !samePorts(got, []uint32{7001}) {
		t.Fatalf("after reboot started %v, want only [7001]", got)
	}

	m.RecoverAfterBoot(ctx) // 同一次新开机里再次调用不重复
	if got := l.startedPorts(); !samePorts(got, []uint32{7001}) {
		t.Fatalf("second call in the same boot started %v", got)
	}
}

// 恢复不改变意图，也不因某个实例失败而放弃其余实例。
func TestRecoverAfterBootReportsFailuresAndKeepsGoing(t *testing.T) {
	m, l := bootFixture(t, map[uint32]*bool{7001: boolp(true), 7002: boolp(true)})
	l.failPort = 7001
	setBoot(m, "boot-A")
	m.RecoverAfterBoot(context.Background())
	setBoot(m, "boot-B")
	res := m.RecoverAfterBoot(context.Background())
	if len(res) != 2 {
		t.Fatalf("results = %+v, want one per attempted instance", res)
	}
	failed := map[uint32]bool{}
	for _, r := range res {
		failed[r.Port] = r.Err != nil
	}
	if !failed[7001] || failed[7002] {
		t.Fatalf("failures = %v, want only 7001 failed", failed)
	}
	if got := l.startedPorts(); !samePorts(got, []uint32{7001, 7002}) {
		t.Fatalf("started %v; a failing instance must not stop the others", got)
	}
	if st, _ := m.Load(7001); st.DesiredRunning == nil || !*st.DesiredRunning {
		t.Fatal("a failed recovery must not clear the intent")
	}
}

// 开机时同时拉起很多大实例会把内存和磁盘打满，并发要有上限。
func TestRecoverAfterBootLimitsParallelStarts(t *testing.T) {
	intents := map[uint32]*bool{}
	for p := uint32(7001); p <= 7012; p++ {
		intents[p] = boolp(true)
	}
	m, l := bootFixture(t, intents)
	setBoot(m, "boot-A")
	m.RecoverAfterBoot(context.Background())
	l.hold = 30 * time.Millisecond
	setBoot(m, "boot-B")
	m.RecoverAfterBoot(context.Background())
	if len(l.startedPorts()) != 12 {
		t.Fatalf("started %d instances, want 12", len(l.startedPorts()))
	}
	if l.peak > 4 {
		t.Fatalf("peak concurrent starts = %d, want <= 4", l.peak)
	}
}

// 开机记录放在 agent 状态目录（StateDir 的上一级），不放进实例目录。
func TestBootIDMarkerLivesBesideTheInstanceStates(t *testing.T) {
	m, _ := bootFixture(t, map[uint32]*bool{})
	setBoot(m, "boot-A")
	m.RecoverAfterBoot(context.Background())
	b, err := os.ReadFile(filepath.Join(filepath.Dir(m.L.StateDir), "boot_id"))
	if err != nil || string(b) != "boot-A" {
		t.Fatalf("marker = %q, %v; want boot-A", b, err)
	}
}
