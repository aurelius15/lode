package tui

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/exp/golden"
	"github.com/charmbracelet/x/exp/teatest"

	"github.com/aurelius15/lode/internal/backend/kafka"
	"github.com/aurelius15/lode/internal/config"
)

// slowRefresh is the fixture with an auto-refresh that never fires during
// a test, so goldens show no lag trends.
func slowRefresh(t *testing.T, cfg *config.Config) *config.Config {
	t.Helper()
	if cfg == nil {
		cfg = loadFixture(t)
	}
	cfg.Defaults.Refresh = time.Hour
	return cfg
}

// openGroupsGolden opens events-stage on the Groups tab.
func openGroupsGolden(t *testing.T, opts Options, name string) *teatest.TestModel {
	t.Helper()
	opts.Config = slowRefresh(t, opts.Config)
	tm := openKafkaGolden(t, opts, name, "under-replicated")
	sendKeys(tm, "3")
	waitForAll(t, tm, "consumer groups · 3", "lag 5,222,101")
	return tm
}

var right = tea.KeyMsg{Type: tea.KeyRight}

func TestKafkaGroupsGolden(t *testing.T) {
	tm := openGroupsGolden(t, Options{}, "events-stage")
	sendKeys(tm, "j")
	waitForAll(t, tm, "MEMBERS", "billing-3")
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

func TestKafkaGroupDetailsGolden(t *testing.T) {
	tm := openGroupsGolden(t, Options{}, "events-stage")
	sendKeys(tm, "j")
	waitFor(t, tm, "MEMBERS")
	sendKeys(tm, "enter", "j")
	waitFor(t, tm, "ASSIGNED TO")
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

func TestKafkaResetScopeGolden(t *testing.T) {
	tm := openGroupsGolden(t, Options{}, "events-stage")
	sendKeys(tm, "o")
	waitFor(t, tm, "1/4 scope")
	tm.Send(right)
	waitFor(t, tm, "◂ orders.events ▸")
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

// toTarget opens the wizard on old-reporting, scope orders.events.
func toTarget(t *testing.T, tm *teatest.TestModel) {
	t.Helper()
	sendKeys(tm, "o")
	waitFor(t, tm, "1/4 scope")
	tm.Send(right)
	sendKeys(tm, "enter")
	waitFor(t, tm, "2/4 target")
}

func TestKafkaResetTargetGolden(t *testing.T) {
	tm := openGroupsGolden(t, Options{}, "events-stage")
	toTarget(t, tm)
	tm.Send(right)
	tm.Send(right)
	sendKeys(tm, "tab")
	tm.Send(paste("-15m"))
	waitFor(t, tm, "-15m")
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

// toDryRun runs a dry run of shift −500,000 on old-reporting's
// orders.events.
func toDryRun(t *testing.T, tm *teatest.TestModel) {
	t.Helper()
	toTarget(t, tm)
	for range 4 {
		tm.Send(right)
	}
	sendKeys(tm, "tab")
	tm.Send(paste("-500,000"))
	sendKeys(tm, "enter")
	waitForAll(t, tm, "3/4 dry run", "total delta -1,000,000")
}

func TestKafkaResetDryRunGolden(t *testing.T) {
	tm := openGroupsGolden(t, Options{}, "events-stage")
	toDryRun(t, tm)
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

func TestKafkaResetConfirmGolden(t *testing.T) {
	tm := openGroupsGolden(t, Options{}, "events-stage")
	toDryRun(t, tm)
	sendKeys(tm, "enter")
	waitFor(t, tm, "type old-reporting to reset")
	tm.Send(paste("old-rep"))
	waitFor(t, tm, "> old-rep")
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

func TestKafkaResetDoneGolden(t *testing.T) {
	tm := openGroupsGolden(t, Options{}, "events-stage")
	toDryRun(t, tm)
	sendKeys(tm, "enter")
	waitFor(t, tm, "type old-reporting to reset")
	tm.Send(paste("old-reporting"))
	sendKeys(tm, "enter")
	waitFor(t, tm, "✓ committed 2 offsets")
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

func TestKafkaResetNotEmptyGolden(t *testing.T) {
	tm := openGroupsGolden(t, Options{}, "events-stage")
	sendKeys(tm, "j")
	waitFor(t, tm, "MEMBERS")
	sendKeys(tm, "o")
	waitFor(t, tm, "Kafka resets only Empty groups")
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

func TestKafkaResetReadOnlyGolden(t *testing.T) {
	tm := openGroupsGolden(t, Options{Config: prodKafka(t, "")}, "events-prod")
	sendKeys(tm, "o")
	waitFor(t, tm, "offset reset is disabled")
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

// --- behaviour (synchronous) ---

func groupsModel(t *testing.T, opts Options, name string, w, h int) Model {
	t.Helper()
	opts.Config = slowRefresh(t, opts.Config)
	return drive(t, kafkaModel(t, opts, name, w, h), keyMsg("3"))
}

// spaces collapses runs of spaces, so table rows can be matched without
// their alignment.
var spaces = regexp.MustCompile(` {2,}`)

func mustContain(t *testing.T, m Model, what string, wants ...string) {
	t.Helper()
	v := view(m)
	flat := spaces.ReplaceAllString(v, " ")
	for _, w := range wants {
		if !strings.Contains(v, w) && !strings.Contains(flat, w) {
			t.Fatalf("%s: missing %q:\n%s", what, w, v)
		}
	}
}

func mustNotContain(t *testing.T, m Model, what string, nots ...string) {
	t.Helper()
	v := view(m)
	for _, n := range nots {
		if strings.Contains(v, n) {
			t.Fatalf("%s: unexpected %q:\n%s", what, n, v)
		}
	}
}

// rowOrder returns the groups in list order.
func rowOrder(m Model, ids ...string) []string {
	v := view(m)
	type pos struct {
		id string
		at int
	}
	var ps []pos
	for _, id := range ids {
		if i := strings.Index(v, " "+id+" "); i >= 0 {
			ps = append(ps, pos{id, i})
		}
	}
	for i := range ps {
		for j := i + 1; j < len(ps); j++ {
			if ps[j].at < ps[i].at {
				ps[i], ps[j] = ps[j], ps[i]
			}
		}
	}
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = p.id
	}
	return out
}

func TestKafkaGroupsTab(t *testing.T) {
	var copied string
	m := groupsModel(t, Options{Copy: func(s string) error { copied = s; return nil }}, "events-stage", 120, 30)
	// Sorted by lag, descending; the caught-up Empty group is hidden.
	mustContain(t, m, "list", "consumer groups · 3 · 1 idle hidden", "lag ▼", "5,222,101", "367,500", "1,204",
		"enter details", "o reset offsets", "a show idle")
	if got := fmt.Sprint(rowOrder(m, "old-reporting", "billing-consumer", "orders-indexer")); got != "[old-reporting billing-consumer orders-indexer]" {
		t.Fatalf("order %s", got)
	}
	mustNotContain(t, m, "list", "nightly-export")
	// Side panel: partitions without a commit show –, not 0.
	mustContain(t, m, "side panel", "state Empty · 0 members", "lag 5,222,101 · 1 topic · 3 partitions",
		"orders.events 0 1.00M 4.12M 3.12M", "orders.events 2 – 4.13M –")
	// A Stable group: members and assigned clients.
	m = drive(t, m, keyMsg("j"))
	mustContain(t, m, "billing-consumer", "state Stable · 3 members · range", "payments.events 0 1.02M 1.08M 60.0K", "MEMBERS",
		"billing-2 /10.0.4.18", "payments.events 2,3")
	m = drive(t, m, keyMsg("y"))
	if copied != "billing-consumer" {
		t.Fatalf("copied %q", copied)
	}
	// a shows idle groups (dimmed), a again hides them.
	m = drive(t, m, keyMsg("a"))
	mustContain(t, m, "a", "consumer groups · 4 · idle shown", "nightly-export", "a hide idle")
	m = drive(t, m, keyMsg("a"))
	mustNotContain(t, m, "a again", "nightly-export")
	// enter: the per-partition details; esc goes back.
	m = drive(t, m, keyMsg("enter"))
	mustContain(t, m, "details", "billing-consumer · Stable · 3 members · lag 367,500", "1,020,000", "1,080,000", "60,000",
		"payments.events p0", "ASSIGNED TO", "/10.0.4.17", "member billing-1-9f2c0001")
	m = drive(t, m, keyMsg("esc"))
	mustContain(t, m, "back", "consumer groups · 3")
}

// SPEC §6.6: the lag trend compares with the previous refresh.
func TestKafkaGroupsLagTrend(t *testing.T) {
	kf := newKafkaFakes()
	m := groupsModel(t, Options{OpenKafka: kf.open}, "events-stage", 120, 30)
	mustNotContain(t, m, "first load", "↑", "↓", "=")
	fk := kf.last(t, "events-stage")
	fk.SetGroupOffsets("billing-consumer", "payments.events", 0, 1_020_000, 1_090_000) // lag +10,000
	fk.SetGroupOffsets("old-reporting", "orders.events", 0, 1_100_000, 4_123_988)      // lag −100,000
	m = drive(t, m, keyMsg("r"))
	mustContain(t, m, "after r", "377,500 ↑", "5,122,101 ↓", "1,204 =")
	m = drive(t, m, keyMsg("r"))
	mustContain(t, m, "unchanged", "377,500 =", "5,122,101 =")
}

func TestKafkaResetWizard(t *testing.T) {
	kf := newKafkaFakes()
	m := groupsModel(t, Options{OpenKafka: kf.open}, "events-stage", 120, 30)
	fk := kf.last(t, "events-stage")

	// Step 1: a partition needs a topic.
	m = drive(t, m, keyMsg("o"))
	mustContain(t, m, "scope", "Reset offsets · old-reporting · 1/4 scope", "◂ all topics ▸")
	m = drive(t, m, keyMsg("tab"), tea.KeyMsg{Type: tea.KeyCtrlU}, paste("1"), keyMsg("enter"))
	mustContain(t, m, "partition without topic", "a single partition needs a topic")
	m = drive(t, m, tea.KeyMsg{Type: tea.KeyCtrlU}, paste("all"), keyMsg("enter"))
	mustContain(t, m, "target", "2/4 target", "scope: all topics", "◂ earliest ▸")
	// Step 2: values are validated.
	m = drive(t, m, right, right, right, right, keyMsg("tab"), paste("0"), keyMsg("enter"))
	mustContain(t, m, "shift 0", "shift: must not be 0")
	m = drive(t, m, tea.KeyMsg{Type: tea.KeyCtrlU}, paste("+100"), keyMsg("enter"))
	// Step 3: the dry run; all topics = only committed partitions.
	mustContain(t, m, "dry run", "3/4 dry run", "target shift +100", "orders.events 0 1,000,000 → 1,000,100 +100",
		"2 offsets · total delta +200", "nothing is committed yet")
	mustNotContain(t, m, "dry run", "skipped")
	if fk.Calls("ApplyReset") != 0 {
		t.Fatal("the dry run applied")
	}
	// b goes back to the target with the previous choice.
	m = drive(t, m, keyMsg("b"))
	mustContain(t, m, "back", "2/4 target", "◂ shift ±N ▸", "+100")
	m = drive(t, m, tea.KeyMsg{Type: tea.KeyLeft}, tea.KeyMsg{Type: tea.KeyLeft}, tea.KeyMsg{Type: tea.KeyLeft},
		tea.KeyMsg{Type: tea.KeyLeft}, keyMsg("enter"))
	mustContain(t, m, "earliest", "target earliest", "orders.events 0 1,000,000 → 0 -1,000,000", "total delta -3,000,000")
	// Step 4: the group name must be typed exactly; esc returns to the
	// dry run.
	m = drive(t, m, keyMsg("enter"))
	mustContain(t, m, "confirm", "4/4 confirm", "Reset offsets of old-reporting", "commits 2 new offsets: all topics → earliest",
		"type old-reporting to reset")
	m = drive(t, m, paste("old-reportin"), keyMsg("enter"))
	mustContain(t, m, "wrong name", "type old-reporting exactly")
	m = drive(t, m, keyMsg("esc"))
	mustContain(t, m, "esc", "3/4 dry run")
	mustNotContain(t, m, "esc", "type old-reporting")
	if fk.Calls("ApplyReset") != 0 {
		t.Fatal("applied without confirmation")
	}
	m = drive(t, m, keyMsg("enter"), paste("old-reporting"), keyMsg("enter"))
	mustContain(t, m, "done", "Reset offsets · old-reporting · done", "✓ committed 2 offsets for old-reporting",
		"reset 2 offsets of old-reporting (all topics → earliest)")
	if got := fmt.Sprint(fk.Committed("old-reporting")); got != "map[orders.events/0:0 orders.events/1:0 orders.events/2:-1]" {
		t.Fatalf("committed %s", got)
	}
	// Closing shows the refreshed list.
	m = drive(t, m, keyMsg("esc"))
	mustContain(t, m, "refreshed", "8,222,101 ↑")
}

// SPEC §6.6: a group that is not Empty is refused before step 1, with an
// explanation; a group that stops being Empty after the dry run is refused
// when applying.
func TestKafkaResetRefusesNonEmpty(t *testing.T) {
	kf := newKafkaFakes()
	m := groupsModel(t, Options{OpenKafka: kf.open}, "events-stage", 120, 30)
	fk := kf.last(t, "events-stage")
	m = drive(t, m, keyMsg("j"), keyMsg("o"))
	mustContain(t, m, "refusal", "billing-consumer is Stable with 3 members: Kafka resets only Empty groups — stop its consumers first")
	mustNotContain(t, m, "refusal", "1/4 scope")
	if fk.Calls("PlanReset") != 0 {
		t.Fatal("planned a reset of a Stable group")
	}

	m = drive(t, m, keyMsg("k"), keyMsg("o"), keyMsg("enter"), keyMsg("enter"))
	mustContain(t, m, "dry run", "3/4 dry run")
	fk.SetGroupState("old-reporting", kafka.StateStable, 2)
	m = drive(t, m, keyMsg("enter"), paste("old-reporting"), keyMsg("enter"))
	mustContain(t, m, "apply refused", "Reset offsets · old-reporting · failed",
		"reset failed: group old-reporting is Stable with 2 member(s)", "nothing was committed")
	if got := fmt.Sprint(fk.Committed("old-reporting")); got != "map[orders.events/0:1000000 orders.events/1:2000000 orders.events/2:-1]" {
		t.Fatalf("committed %s", got)
	}
}

// SPEC §7.1: no offset reset on read-only connections, and no hint for it.
func TestKafkaResetReadOnly(t *testing.T) {
	kf := newKafkaFakes()
	m := groupsModel(t, Options{Config: prodKafka(t, ""), OpenKafka: kf.open}, "events-prod", 120, 30)
	mustContain(t, m, "groups", "READ-ONLY", "enter details")
	mustNotContain(t, m, "hints", "reset offsets")
	m = drive(t, m, keyMsg("o"))
	mustContain(t, m, "refusal", "read-only connection: offset reset is disabled")
	mustNotContain(t, m, "refusal", "1/4 scope")
	m = drive(t, m, keyMsg("?"))
	mustNotContain(t, m, "help", "reset offsets")
	m = drive(t, m, keyMsg("esc"), keyMsg("enter"))
	mustNotContain(t, m, "details hints", "reset offsets")
	m = drive(t, m, keyMsg("o"))
	mustContain(t, m, "details refusal", "offset reset is disabled")
	fk := kf.last(t, "events-prod")
	if fk.Calls("PlanReset")+fk.Calls("ApplyReset") != 0 {
		t.Fatal("a reset reached the backend")
	}
}

// M5 review: the details view loads its group when the side panel had not
// (or failed to), and shows a failure instead of "loading…".
func TestKafkaGroupDetailsLoadInView(t *testing.T) {
	kf := newKafkaFakes()
	m := groupsModel(t, Options{OpenKafka: kf.open}, "events-stage", 120, 30)
	fk := kf.last(t, "events-stage")
	fk.SetErr(errors.New("broker down"))
	m = drive(t, m, keyMsg("j"), keyMsg("enter"))
	mustContain(t, m, "failed", "could not load the group: broker down")
	mustNotContain(t, m, "failed", "loading…")
	fk.SetErr(nil)
	m = drive(t, m, keyMsg("esc"), keyMsg("enter"))
	mustContain(t, m, "loaded", "billing-consumer · Stable · 3 members", "1,020,000")
}

// Leaving the tab stops the auto-refresh; coming back refreshes.
func TestKafkaGroupsRefreshOnShow(t *testing.T) {
	kf := newKafkaFakes()
	m := groupsModel(t, Options{OpenKafka: kf.open}, "events-stage", 120, 30)
	fk := kf.last(t, "events-stage")
	n := fk.Calls("Groups")
	m = drive(t, m, keyMsg("1"))
	if fk.Calls("Groups") != n {
		t.Fatal("refreshed while hidden")
	}
	_ = drive(t, m, keyMsg("3"))
	if fk.Calls("Groups") != n+1 {
		t.Fatalf("Groups calls %d, want %d", fk.Calls("Groups"), n+1)
	}
}
