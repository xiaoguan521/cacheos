package instance

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	agentv1 "github.com/xiaoguan521/cacheos/api/gen/agent/v1"
)

// scriptedWrapper 记录 wrapper 调用，并按子命令返回预设错误。
type scriptedWrapper struct {
	mu       sync.Mutex
	calls    []string
	startErr error
	stopErr  error
}

func (w *scriptedWrapper) run(_ context.Context, args ...string) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(args) > 0 {
		w.calls = append(w.calls, args[0])
	}
	switch args[0] {
	case "start":
		return "boom", w.startErr
	case "stop":
		return "", w.stopErr
	}
	return "", nil
}

func (w *scriptedWrapper) called(cmd string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, c := range w.calls {
		if c == cmd {
			return true
		}
	}
	return false
}

func createTestManager(t *testing.T, port uint32, w *scriptedWrapper) *Manager {
	t.Helper()
	m := newWebCLITestManager(t, port, nil)
	if err := os.MkdirAll(filepath.Join(m.L.Root, "instances"), 0o755); err != nil {
		t.Fatal(err)
	}
	m.Run = w.run
	return m
}

// 启动失败后 Create 不能留下半成品：否则同端口再次创建会一直 CONFLICT，暂停的扩容恢复不了。
func TestCreateStartFailureLeavesNothingAndAllowsRetry(t *testing.T) {
	const port = 16420
	w := &scriptedWrapper{startErr: errors.New("start failed")}
	m := createTestManager(t, port, w)
	req := &agentv1.CreateInstance{Port: port}

	if _, err := m.Create(context.Background(), req); errCode(err) != "INTERNAL" {
		t.Fatalf("first Create err = %v, want INTERNAL from the start step", err)
	}
	if !w.called("stop") {
		t.Error("the unit was not stopped before its files were removed")
	}
	if _, err := os.Lstat(m.L.InstanceDir(port)); err == nil {
		t.Fatal("instance dir left behind after a failed start")
	}
	if _, err := m.Load(port); err == nil {
		t.Fatal("instance state left behind after a failed start")
	}
	if _, err := m.Create(context.Background(), req); errCode(err) == "CONFLICT" {
		t.Fatalf("retry Create err = %v; a failed start must not block the retry", err)
	}
}

// stop 失败时进程可能还在运行：不能删它的目录，保持原样把错误交给操作人。
func TestCreateKeepsFilesWhenTheUnitCannotBeStopped(t *testing.T) {
	const port = 16421
	w := &scriptedWrapper{startErr: errors.New("start failed"), stopErr: errors.New("stop failed")}
	m := createTestManager(t, port, w)
	if _, err := m.Create(context.Background(), &agentv1.CreateInstance{Port: port}); errCode(err) != "INTERNAL" {
		t.Fatalf("err = %v, want INTERNAL", err)
	}
	if _, err := os.Lstat(m.L.InstanceDir(port)); err != nil {
		t.Fatalf("instance dir removed although the unit could not be stopped: %v", err)
	}
}

// 启动命令成功但实例一直不就绪：同样停掉并清理，重试才可能成功。
func TestCreateReadyTimeoutLeavesNothing(t *testing.T) {
	const port = 16422
	w := &scriptedWrapper{}
	m := createTestManager(t, port, w)
	m.ReadyTimeout = 50 * time.Millisecond
	_, err := m.Create(context.Background(), &agentv1.CreateInstance{Port: port})
	if errCode(err) != "TIMEOUT" {
		t.Fatalf("err = %v, want TIMEOUT", err)
	}
	if !w.called("stop") {
		t.Error("the unit was not stopped after the ready timeout")
	}
	if _, e := os.Lstat(m.L.InstanceDir(port)); e == nil {
		t.Fatal("instance dir left behind after the ready timeout (port " + strconv.Itoa(port) + ")")
	}
}
