package instance

import "testing"

func TestReplicationOffsetsSeparatesStreamAndProcessedOffsets(t *testing.T) {
	// 从节点：两个值分开返回，控制台只用 replicaOffset 与主节点比较
	stream, replica, isReplica, ok := replicationOffsets(map[string]string{
		"role":               "slave",
		"master_repl_offset": "1200",
		"slave_repl_offset":  "1199",
	})
	if !ok || !isReplica || stream != 1200 || replica != 1199 {
		t.Fatalf("replica: got (%d, %d, %v, %v)", stream, replica, isReplica, ok)
	}

	// 主节点：只有复制流偏移
	stream, _, isReplica, ok = replicationOffsets(map[string]string{"role": "master", "master_repl_offset": "5000"})
	if !ok || isReplica || stream != 5000 {
		t.Fatalf("master: got (%d, %v, %v)", stream, isReplica, ok)
	}

	// 只有已收到偏移、没有已处理偏移时不能当作从节点进度
	_, _, isReplica, ok = replicationOffsets(map[string]string{
		"master_repl_offset":     "1200",
		"slave_read_repl_offset": "1200",
	})
	if !ok || isReplica {
		t.Fatalf("read offset must not count as processed offset: isReplica=%v ok=%v", isReplica, ok)
	}

	if _, _, _, ok := replicationOffsets(map[string]string{}); ok {
		t.Fatal("accepted INFO without master_repl_offset")
	}
}

// 控制台的槽位再均衡预览读取心跳上报的 cluster_node_id / cluster_slots；agent 不填这两个字段时，
// 任何集群的预览都会一直报 "has not reported its cluster state yet"（真机验证发现）。
func TestClusterSelfReadsOwnNodeIDAndSlots(t *testing.T) {
	nodes := "" +
		"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa 10.0.0.1:7000@17000 master - 0 1700000000000 1 connected 0-99 200-5460 7000\n" +
		"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb 10.0.0.2:7000@17000 myself,master - 0 0 2 connected 5461-10922 [100->-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa] [150-<-cccccccccccccccccccccccccccccccccccccccc]\n" +
		"cccccccccccccccccccccccccccccccccccccccc 10.0.0.3:7000@17000 slave bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb 0 0 2 connected\n"
	id, slots := clusterSelf(nodes)
	if id != "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" || slots != "5461-10922" {
		t.Fatalf("got id=%q slots=%q; want this node's id and only its settled slot ranges (no migrating markers)", id, slots)
	}

	// 副本没有槽位；找不到 myself 时返回空，不猜测
	replica := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb 10.0.0.2:7000@17000 master - 0 0 2 connected 0-5460\n" +
		"cccccccccccccccccccccccccccccccccccccccc 10.0.0.3:7000@17000 myself,slave bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb 0 0 2 connected\n"
	if id, slots := clusterSelf(replica); id != "cccccccccccccccccccccccccccccccccccccccc" || slots != "" {
		t.Fatalf("replica: id=%q slots=%q", id, slots)
	}
	if id, slots := clusterSelf("cccccccccccccccccccccccccccccccccccccccc 10.0.0.3:7000@17000 myself,slave\n"); id != "cccccccccccccccccccccccccccccccccccccccc" || slots != "" {
		t.Fatalf("short myself line must not panic: id=%q slots=%q", id, slots)
	}
	if id, slots := clusterSelf("garbage\n"); id != "" || slots != "" {
		t.Fatalf("no myself line: id=%q slots=%q", id, slots)
	}
}
