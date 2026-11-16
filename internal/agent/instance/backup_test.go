package instance

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"testing"

	agentv1 "github.com/xiaoguan521/cacheos/api/gen/agent/v1"
)

func TestStoreBackupStreamVerifiesBeforePublish(t *testing.T) {
	root := t.TempDir()
	m := &Manager{L: Layout{StateDir: filepath.Join(root, "state")}}
	id := "b-stream"
	data := bytes.Repeat([]byte("rdb"), 1024)
	sum := sha256.Sum256(data)
	want := hex.EncodeToString(sum[:])

	if err := m.StoreBackupStream(context.Background(), id, want, func(w io.Writer) error {
		_, err := w.Write(data)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	path := m.L.BackupPath(id)
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, data) {
		t.Fatalf("stored backup differs: got %d bytes, want %d", len(got), len(data))
	}

	err = m.StoreBackupStream(context.Background(), id, "bad-hash", func(w io.Writer) error {
		_, err := w.Write([]byte("corrupt"))
		return err
	})
	if err == nil {
		t.Fatal("bad hash was accepted")
	}
	got, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, data) {
		t.Fatal("hash failure replaced the previously published backup")
	}
}

// 恢复出来的 RDB 由实例用户（sycache，与 agent 同属 sycache 组）读取。agent 以 0600 写出会让引擎启动时读不到文件，
// 恢复后实例起不来（真机验证发现）；必须至少组可读。
func TestRestoredRDBIsReadableByInstanceGroup(t *testing.T) {
	root := t.TempDir()
	l := Layout{Root: filepath.Join(root, "home"), RunDir: filepath.Join(root, "run"), LogDir: filepath.Join(root, "log"), StateDir: filepath.Join(root, "state")}
	m := &Manager{L: l, Active: func(context.Context, uint32, agentv1.Kind) bool { return false }}
	const port = 7001
	if err := os.MkdirAll(l.InstanceDir(port), 0o770); err != nil {
		t.Fatal(err)
	}
	if err := m.save(&State{Port: port, Kind: agentv1.Kind_KIND_SERVER}); err != nil {
		t.Fatal(err)
	}
	data := bytes.Repeat([]byte("rdb"), 512)
	sum := sha256.Sum256(data)
	id := "b-restore"
	if err := m.StoreBackupStream(context.Background(), id, hex.EncodeToString(sum[:]), func(w io.Writer) error {
		_, err := w.Write(data)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := m.Restore(context.Background(), &agentv1.Restore{Port: port, BackupId: id, Sha256: hex.EncodeToString(sum[:])}); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(m.rdbPath(&State{Port: port}))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm()&0o040 == 0 {
		t.Fatalf("restored RDB mode is %v; the instance user (same group as the agent) cannot read it", fi.Mode().Perm())
	}
	if fi.Mode().Perm()&0o007 != 0 {
		t.Fatalf("restored RDB mode is %v; it must not be readable by others", fi.Mode().Perm())
	}
}
