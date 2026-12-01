package kafka

import (
	"context"
	"errors"
	"maps"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/twmb/franz-go/pkg/kadm"
)

// ClusterAdmin is the part of the SPEC §8 Kafka interface built in M7: the
// cluster overview of the Brokers tab. It only reads metadata.
type ClusterAdmin interface {
	// Cluster describes the cluster: id, controller, brokers with their
	// partition counts and version guesses, and the cluster-wide
	// replication health.
	Cluster(ctx context.Context) (*ClusterInfo, error)
}

// NoBroker is a broker id that is not known (no controller).
const NoBroker int32 = -1

// ClusterInfo is the Brokers tab: what one Metadata request (every topic,
// internal ones included) and one ApiVersions request per broker say.
type ClusterInfo struct {
	// ID is the cluster id; "" when the brokers report none.
	ID string
	// Controller is the controller's broker id as the Metadata response
	// reports it, or NoBroker. On KRaft clusters Kafka reports a live
	// broker here: the quorum controllers are not reachable by clients.
	Controller int32
	// Version is the Kafka version guessed from ApiVersions ("3.9",
	// "4.0+"), or the distinct guesses in broker order while brokers
	// differ ("3.8, 3.9"); "" when no broker answered (VersionErr says
	// why).
	Version    string
	VersionErr error
	// Brokers are the brokers of the metadata, by id, followed by brokers
	// that partitions name as replicas but the metadata does not list
	// (Unavailable).
	Brokers []Broker
	// Topics and Partitions count every topic, internal ones included.
	Topics     int
	Partitions int
	// UnderReplicated counts partitions with fewer in-sync replicas than
	// replicas; Offline those without a leader.
	UnderReplicated int
	Offline         int
}

// Broker is one row of the Brokers tab.
type Broker struct {
	ID   int32
	Host string
	Port int32
	Rack string // "" without a rack
	// Version is this broker's version guess; "" when unknown (VersionErr
	// says why; an unavailable broker has neither).
	Version    string
	VersionErr error
	// Leaders counts the partitions the broker leads, Replicas those it
	// holds a replica of, and OutOfSync those whose ISR it is missing from.
	Leaders   int
	Replicas  int
	OutOfSync int
	// Unavailable marks a broker that partitions name as a replica but the
	// metadata does not list: it is down or was removed.
	Unavailable bool
}

// Addr is host:port, "" for an unavailable broker.
func (b Broker) Addr() string {
	if b.Unavailable || b.Host == "" {
		return ""
	}
	return net.JoinHostPort(b.Host, strconv.Itoa(int(b.Port)))
}

// brokerVersion is one broker's ApiVersions answer.
type brokerVersion struct {
	guess string
	err   error
}

// errNoVersion marks a broker that ApiVersions did not reach.
var errNoVersion = errors.New("no ApiVersions answer")

// Cluster implements ClusterAdmin. The metadata must load; a broker that
// does not answer ApiVersions only leaves its version unknown.
func (c *Client) Cluster(ctx context.Context) (*ClusterInfo, error) {
	var (
		wg     sync.WaitGroup
		md     kadm.Metadata
		mdErr  error
		avs    kadm.BrokersApiVersions
		avsErr error
	)
	wg.Go(func() { md, mdErr = c.adm.Metadata(ctx) })
	wg.Go(func() { avs, avsErr = c.adm.ApiVersions(ctx) })
	wg.Wait()
	if mdErr != nil {
		return nil, mdErr
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	versions := make(map[int32]brokerVersion, len(avs))
	for _, v := range avs.Sorted() {
		bv := brokerVersion{err: v.Err}
		if v.Err == nil {
			bv.guess = formatGuess(v.VersionGuess())
		}
		versions[v.NodeID] = bv
	}
	noVersion := errNoVersion
	if avsErr != nil {
		noVersion = avsErr
	}
	return summarize(md, versions, noVersion), nil
}

// summarize builds the cluster overview from a Metadata response and the
// brokers' version guesses; noVersion is the error of a broker without
// one.
func summarize(md kadm.Metadata, versions map[int32]brokerVersion, noVersion error) *ClusterInfo {
	info := &ClusterInfo{ID: md.Cluster, Controller: md.Controller, Topics: len(md.Topics)}
	if info.Controller < 0 {
		info.Controller = NoBroker
	}
	for _, b := range md.Brokers {
		br := Broker{ID: b.NodeID, Host: b.Host, Port: b.Port}
		if b.Rack != nil {
			br.Rack = *b.Rack
		}
		info.Brokers = append(info.Brokers, br)
	}
	slices.SortFunc(info.Brokers, func(a, b Broker) int { return int(a.ID) - int(b.ID) })
	byID := make(map[int32]*Broker, len(info.Brokers))
	for i := range info.Brokers {
		byID[info.Brokers[i].ID] = &info.Brokers[i]
	}
	// Brokers that partitions name but the metadata does not list.
	missing := map[int32]*Broker{}
	at := func(id int32) *Broker {
		if id < 0 {
			return nil
		}
		if b, ok := byID[id]; ok {
			return b
		}
		b, ok := missing[id]
		if !ok {
			b = &Broker{ID: id, Unavailable: true}
			missing[id] = b
		}
		return b
	}

	for _, td := range md.Topics {
		for _, pd := range td.Partitions {
			info.Partitions++
			if len(pd.ISR) < len(pd.Replicas) {
				info.UnderReplicated++
			}
			if pd.Leader < 0 {
				info.Offline++
			} else {
				at(pd.Leader).Leaders++
			}
			for _, r := range pd.Replicas {
				b := at(r)
				if b == nil {
					continue
				}
				b.Replicas++
				if !slices.Contains(pd.ISR, r) {
					b.OutOfSync++
				}
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(missing)) {
		info.Brokers = append(info.Brokers, *missing[id])
	}

	var guesses []string
	for i := range info.Brokers {
		b := &info.Brokers[i]
		if b.Unavailable {
			continue
		}
		v, ok := versions[b.ID]
		switch {
		case !ok:
			b.VersionErr = noVersion
		case v.err != nil:
			b.VersionErr = v.err
		default:
			b.Version = v.guess
			if !slices.Contains(guesses, v.guess) {
				guesses = append(guesses, v.guess)
			}
		}
		if b.VersionErr != nil && info.VersionErr == nil {
			info.VersionErr = b.VersionErr
		}
	}
	info.Version = strings.Join(guesses, ", ")
	if info.Version != "" {
		info.VersionErr = nil
	}
	return info
}
