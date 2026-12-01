package tui

import (
	"errors"
	"fmt"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/exp/golden"
	"github.com/muesli/termenv"

	"github.com/aurelius15/lode/internal/backend/kafka"
)

// TestKafkaBrokersGolden: the Brokers tab of events-stage, broker 2 (the
// controller) highlighted. The auto-refresh is an hour so nothing changes
// while the golden is taken.
func TestKafkaBrokersGolden(t *testing.T) {
	tm := openKafkaGolden(t, Options{Config: slowRefresh(t, nil)}, "events-stage", "under-replicated")
	sendKeys(tm, "4")
	waitForAll(t, tm, "brokers · 3 · cluster MkU3OEVBNTcwNTJENDM2Qk", "CLUSTER")
	sendKeys(tm, "j")
	waitFor(t, tm, "broker 2 · controller")
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

// brokersModel opens events-stage on the Brokers tab (auto-refresh an
// hour, so only r and showing the tab refresh).
func brokersModel(t *testing.T, opts Options, w, h int) Model {
	t.Helper()
	opts.Config = slowRefresh(t, opts.Config)
	return drive(t, kafkaModel(t, opts, "events-stage", w, h), keyMsg("4"))
}

func TestKafkaBrokersTab(t *testing.T) {
	var copied string
	m := brokersModel(t, Options{Copy: func(s string) error { copied = s; return nil }}, 120, 30)
	// The list: by id, the controller marked; the cluster's replication
	// health in the title.
	mustContain(t, m, "list", "brokers · 3 · cluster MkU3OEVBNTcwNTJENDM2Qk · 1 under-replicated",
		"id ▲", "host:port", "rack", "version", "leaders", "replicas",
		"1 localhost:9093 rack-a 3.9 23 64", "2 * localhost:9094 rack-b 3.9 21 63", "3 localhost:9095 rack-c 3.9 20 63",
		"r refresh", "y copy host:port")
	mustNotContain(t, m, "list", "· 0 offline", "offline ─")
	if got := fmt.Sprint(rowOrder(m, "localhost:9093", "localhost:9094", "localhost:9095")); got != "[localhost:9093 localhost:9094 localhost:9095]" {
		t.Fatalf("order %s", got)
	}
	// Side panel: the broker and the cluster.
	mustContain(t, m, "side panel", "broker 1 ─", "host localhost", "port 9093", "rack rack-a", "version 3.9",
		"leaders 23", "replicas 64", "out of sync 1", "CLUSTER", "id MkU3OEVBNTcwNTJENDM2Qk", "controller broker 2",
		"brokers 3", "topics 6", "partitions 64", "under-replicated 1", "offline 0")
	mustNotContain(t, m, "side panel", "broker 1 · controller")
	m = drive(t, m, keyMsg("j"))
	mustContain(t, m, "controller", "broker 2 · controller", "out of sync 0")
	// y copies host:port.
	m = drive(t, m, keyMsg("y"))
	if copied != "localhost:9094" {
		t.Fatalf("copied %q", copied)
	}
	// The filter matches any column.
	m = drive(t, m, keyMsg("/"), paste("rack-c"), keyMsg("enter"))
	mustContain(t, m, "filtered", "brokers · 1 of 3", "localhost:9095")
	mustNotContain(t, m, "filtered", "localhost:9093")
	// Help names the keys and the controller mark.
	m = drive(t, m, keyMsg("esc"), keyMsg("?"))
	mustContain(t, m, "help", "marks the controller", "copy the broker's host:port", "refresh now (auto every 1h0m0s)")
}

// Offline partitions, an unavailable broker and a broker without a version
// show up in the title, the list and the side panel.
func TestKafkaBrokersProblems(t *testing.T) {
	kf := newKafkaFakes()
	m := brokersModel(t, Options{OpenKafka: kf.open}, 120, 30)
	kf.last(t, "events-stage").SetCluster(func(in *kafka.ClusterInfo) {
		in.Offline = 2
		in.UnderReplicated = 5
		in.Brokers[0].Version, in.Brokers[0].VersionErr = "", errors.New("connection refused")
		in.Brokers = append(in.Brokers, kafka.Broker{ID: 4, Replicas: 2, OutOfSync: 2, Unavailable: true})
	})
	m = drive(t, m, keyMsg("r"))
	mustContain(t, m, "problems", "brokers · 4 · cluster MkU3OEVBNTcwNTJENDM2Qk · 5 under-replicated",
		"1 localhost:9093 rack-a – 23 64", "4 unavailable – – 0 2",
		"version –", "version: connection refused", "under-replicated 5", "offline 2")
	// The whole title where it fits.
	wide := drive(t, m, tea.WindowSizeMsg{Width: 200, Height: 30})
	mustContain(t, wide, "wide", "brokers · 4 · cluster MkU3OEVBNTcwNTJENDM2Qk · 5 under-replicated · 2 offline")
	m = drive(t, m, keyMsg("G"))
	mustContain(t, m, "unavailable broker", "broker 4 ─", "not in the cluster metadata: the broker is down or was",
		"out of sync 2")
	mustNotContain(t, m, "unavailable broker", "│ host ", "│ port ")
	m = drive(t, m, keyMsg("y"))
	mustContain(t, m, "copy", "broker 4 has no known address")
}

// A failed refresh keeps the last brokers and says why; a failed first
// load says it could not load them.
func TestKafkaBrokersRefreshFailure(t *testing.T) {
	kf := newKafkaFakes()
	m := brokersModel(t, Options{OpenKafka: kf.open}, 120, 30)
	fk := kf.last(t, "events-stage")
	fk.SetErr(errors.New("broker down"))
	m = drive(t, m, keyMsg("r"))
	mustContain(t, m, "failed", "refresh failed: broker down", "localhost:9094", "brokers · 3")
	fk.SetErr(nil)
	m = drive(t, m, keyMsg("r"))
	mustNotContain(t, m, "recovered", "refresh failed")

	kf = newKafkaFakes()
	m = kafkaModel(t, Options{Config: slowRefresh(t, nil), OpenKafka: kf.open}, "events-stage", 120, 30)
	kf.last(t, "events-stage").SetErr(errors.New("broker down"))
	m = drive(t, m, keyMsg("4"))
	mustContain(t, m, "first load", "could not load brokers: broker down", "could not load brokers — r retries")
}

// SPEC §8: a hidden tab is not refreshed; showing it refreshes at once.
func TestKafkaBrokersRefreshOnShow(t *testing.T) {
	kf := newKafkaFakes()
	m := brokersModel(t, Options{OpenKafka: kf.open}, 120, 30)
	fk := kf.last(t, "events-stage")
	m = drive(t, m, keyMsg("j"))
	n := fk.Calls("Cluster")
	m = drive(t, m, keyMsg("1"), keyMsg("3"))
	if fk.Calls("Cluster") != n {
		t.Fatal("refreshed while hidden")
	}
	m = drive(t, m, keyMsg("4"))
	if fk.Calls("Cluster") != n+1 {
		t.Fatalf("Cluster calls %d, want %d", fk.Calls("Cluster"), n+1)
	}
	mustContain(t, m, "selection kept", "broker 2 · controller")
}

// The Brokers tab never binds the hand-off and switcher keys.
func TestKafkaBrokersFreeKeys(t *testing.T) {
	m := brokersModel(t, Options{}, 120, 30)
	mustNotContain(t, m, "hints", "u ", "k kcat", "ctrl+o")
	m = drive(t, m, keyMsg("?"))
	mustNotContain(t, m, "help", "kcat", "usql")
}

// TestKafkaBrokersViewFitsTerminal renders the Brokers tab with colours
// at several sizes and checks every line is exactly the terminal width.
func TestKafkaBrokersViewFitsTerminal(t *testing.T) {
	lipgloss.SetColorProfile(termenv.TrueColor)
	t.Cleanup(func() { lipgloss.SetColorProfile(termenv.Ascii) })
	for _, sz := range [][2]int{{80, 24}, {99, 30}, {120, 30}, {200, 50}} {
		w, h := sz[0], sz[1]
		kf := newKafkaFakes()
		m := brokersModel(t, Options{OpenKafka: kf.open}, w, h)
		checkFits(t, fmtSize(w, h, "brokers"), m, w, h)
		checkFits(t, fmtSize(w, h, "brokers+help"), drive(t, m, keyMsg("?")), w, h)
		checkFits(t, fmtSize(w, h, "brokers+filter"), drive(t, m, keyMsg("/"), paste("rack")), w, h)
		checkFits(t, fmtSize(w, h, "brokers+nopanel"), drive(t, m, keyMsg("v")), w, h)
		kf.last(t, "events-stage").SetCluster(func(in *kafka.ClusterInfo) {
			in.Offline, in.UnderReplicated = 2, 5
			in.ID = "a-much-longer-cluster-id-than-kafka-generates-0123456789"
			in.Brokers[0].Host = "b-1.events.example.internal.with.a.long.name"
			in.Brokers[0].VersionErr = errors.New("a long error message that has to wrap in the side panel of the brokers tab")
			in.Brokers = append(in.Brokers, kafka.Broker{ID: 4, Unavailable: true})
		})
		m = drive(t, m, keyMsg("r"))
		checkFits(t, fmtSize(w, h, "brokers+problems"), m, w, h)
		checkFits(t, fmtSize(w, h, "brokers+unavailable"), drive(t, m, keyMsg("G")), w, h)
		ro := drive(t, kafkaModel(t, Options{Config: slowRefresh(t, prodKafka(t, ""))}, "events-prod", w, h), keyMsg("4"))
		checkFits(t, fmtSize(w, h, "brokers read-only"), ro, w, h)
	}
}
