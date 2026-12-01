package kafkatest

import (
	"context"
	"slices"

	"github.com/aurelius15/lode/internal/backend/kafka"
)

// ClusterID is the fake's cluster id.
const ClusterID = "MkU3OEVBNTcwNTJENDM2Qk"

// fakeBrokers are the fake's brokers: three on localhost, one per rack;
// broker 2 is the controller. Every partition's replicas are among them.
var fakeBrokers = []kafka.Broker{
	{ID: 1, Host: "localhost", Port: 9093, Rack: "rack-a", Version: "3.9"},
	{ID: 2, Host: "localhost", Port: 9094, Rack: "rack-b", Version: "3.9"},
	{ID: 3, Host: "localhost", Port: 9095, Rack: "rack-c", Version: "3.9"},
}

// SetCluster registers a change applied to every Cluster result after it
// is computed from the sample topics (an offline partition, a broker
// without a version, …); nil removes it.
func (f *Fake) SetCluster(edit func(*kafka.ClusterInfo)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.clusterEdit = edit
}

// Cluster implements kafka.ClusterAdmin: the fake brokers with leader and
// replica counts from the sample topics (internal ones included), whose
// orders.events p1 is under-replicated (broker 1 and 3 out of its ISR).
func (f *Fake) Cluster(ctx context.Context) (*kafka.ClusterInfo, error) {
	if err := f.begin(ctx, "Cluster"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	info := &kafka.ClusterInfo{
		ID:         ClusterID,
		Controller: 2,
		Version:    "3.9",
		Brokers:    slices.Clone(fakeBrokers),
		Topics:     len(f.topics),
	}
	byID := map[int32]*kafka.Broker{}
	for i := range info.Brokers {
		byID[info.Brokers[i].ID] = &info.Brokers[i]
	}
	for _, t := range f.topics {
		for _, p := range f.details[t.Name].Partitions {
			info.Partitions++
			if p.UnderReplicated() {
				info.UnderReplicated++
			}
			if p.Leader < 0 {
				info.Offline++
			} else if b, ok := byID[p.Leader]; ok {
				b.Leaders++
			}
			for _, r := range p.Replicas {
				if b, ok := byID[r]; ok {
					b.Replicas++
					if !slices.Contains(p.ISR, r) {
						b.OutOfSync++
					}
				}
			}
		}
	}
	if f.clusterEdit != nil {
		f.clusterEdit(info)
	}
	return info, nil
}
