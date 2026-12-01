//go:build integration

package kafka

import (
	"testing"
)

// The compose Kafka is one KRaft node (id 1) advertising localhost:19092,
// seeded by tools/kafkaseed. Only reads: nothing is created or deleted.
func TestIntegrationCluster(t *testing.T) {
	c, adm, _ := itClient(t)
	ctx := ctxT(t)
	info, err := c.Cluster(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ver, err := c.Version(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if info.ID == "" || info.Controller != 1 || info.Version != ver || info.VersionErr != nil {
		t.Fatalf("info = %+v (version %q)", info, ver)
	}
	if info.UnderReplicated != 0 || info.Offline != 0 {
		t.Fatalf("a single node cluster has under-replicated or offline partitions: %+v", info)
	}
	if len(info.Brokers) != 1 {
		t.Fatalf("brokers = %+v", info.Brokers)
	}
	b := info.Brokers[0]
	if b.ID != 1 || b.Addr() != itBroker || b.Version != ver || b.Unavailable || b.OutOfSync != 0 {
		t.Fatalf("broker = %+v", b)
	}
	// Every partition (internal topics included) is led by and replicated
	// on the one broker. Other tests may create topics meanwhile, so the
	// counts are compared with each other, not with a second request.
	if b.Leaders != info.Partitions || b.Replicas != info.Partitions || info.Partitions < info.Topics {
		t.Fatalf("topics %d, partitions %d, leaders %d, replicas %d", info.Topics, info.Partitions, b.Leaders, b.Replicas)
	}
	// The seed's topics (lode.orders, lode.logs, lode.binary,
	// lode.users.cdc, lode.paging) and __consumer_offsets are counted.
	md, err := adm.Metadata(ctx, "lode.orders", "__consumer_offsets")
	if err != nil {
		t.Fatalf("seeded topics: %v (seeded?)", err)
	}
	if info.Topics < 6 || info.Partitions < len(md.Topics["lode.orders"].Partitions)+len(md.Topics["__consumer_offsets"].Partitions) {
		t.Fatalf("%d topics, %d partitions: seeded topics missing", info.Topics, info.Partitions)
	}
}
