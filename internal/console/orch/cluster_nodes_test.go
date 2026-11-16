package orch

import "testing"

// MEET 之后锚点的 CLUSTER NODES 里会先出现 handshake 状态的条目，ID 是临时随机值，握手完成后会换成真实 ID。
// 把它当成已知节点会让副本去复制一个不存在的 ID，报 "ERR Unknown node"（真机验证发现）。
func TestClusterNodeIDsSkipsNodesStillInHandshake(t *testing.T) {
	raw := []byte("" +
		"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa 10.0.0.1:7000@17000 myself,master - 0 0 1 connected 0-5460\n" +
		"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb 10.0.0.2:7000@17000 master - 0 1700000000000 2 connected\n" +
		"cccccccccccccccccccccccccccccccccccccccc 10.0.0.3:7000@17000 handshake - 0 0 0 disconnected\n" +
		"dddddddddddddddddddddddddddddddddddddddd 10.0.0.4:7000@17000 slave,noaddr - 0 0 0 disconnected\n")
	got := clusterNodeIDs(raw)
	if len(got) != 2 || got["10.0.0.1:7000"] != "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" || got["10.0.0.2:7000"] != "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" {
		t.Fatalf("got %v; want only the two nodes that finished the handshake", got)
	}
}
