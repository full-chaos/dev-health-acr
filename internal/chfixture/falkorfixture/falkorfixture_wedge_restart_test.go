package falkorfixture

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/chfixture"
	"github.com/full-chaos/dev-health-acr/internal/chfixture/startterm"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

const wedgeRestartPrefix = "falkordb-fixture: server wedged, restarting once"

var (
	wedgeRestartLine = regexp.MustCompile(`^falkordb-fixture: server wedged, restarting once attempt=2 graph=\S+ served_try=\d+ silent=\S+ elapsed=\S+$`)
	wedgeWonLine     = "falkordb-fixture: restart won attempt=2"
)

// events is one ordered record of logs, creates and terminates, so a cell can assert order, not only counts.
type events struct{ list []string }

func (e *events) add(f string, a ...any) { e.list = append(e.list, fmt.Sprintf(f, a...)) }

func (e *events) index(sub string) int {
	for i, l := range e.list {
		if strings.Contains(l, sub) {
			return i
		}
	}
	return -1
}

func (e *events) count(sub string) int {
	n := 0
	for _, l := range e.list {
		if strings.Contains(l, sub) {
			n++
		}
	}
	return n
}

type eventT struct{ ev *events }

func (eventT) Helper()                   {}
func (t eventT) Logf(f string, a ...any) { t.ev.add("log: "+f, a...) }

type eventContainer struct {
	testcontainers.Container
	ev      *events
	name    string
	termErr error
}

func (c *eventContainer) Terminate(context.Context, ...testcontainers.TerminateOption) error {
	c.ev.add("terminate %s", c.name)
	return c.termErr
}

func wedgeErr(diag string) error {
	return &chfixture.ServerWedgedError{
		Graph: "acr_ready_probe_7", InFlight: "CREATE INDEX", ServedTry: 2, Tries: 9,
		Silent: 12 * time.Second, Elapsed: 80 * time.Second, Diagnostics: diag,
		Err: fmt.Errorf("w: %w: PING: i/o timeout", chfixture.ErrServerWedged),
	}
}

func unreachableErr() error {
	return &chfixture.PortUnreachableError{Port: "32785", Tries: 7, Elapsed: 12 * time.Second,
		Err: fmt.Errorf("w: %w: PING: i/o timeout", chfixture.ErrPublishedPortUnreachable)}
}

// scripted returns a create that answers errs in order (nil = serving); more creates than errs is a test failure.
func scripted(t *testing.T, ev *events, errs ...error) (startFunc, *int) {
	calls := new(int)
	return func(context.Context, testcontainers.GenericContainerRequest) (testcontainers.Container, error) {
		*calls++
		n := *calls
		ev.add("create %d", n)
		if n > len(errs) {
			t.Errorf("create %d: more starts than the script holds", n)
			return &eventContainer{ev: ev, name: fmt.Sprintf("c%d", n)}, errors.New("unscripted start")
		}
		return &eventContainer{ev: ev, name: fmt.Sprintf("c%d", n)}, errs[n-1]
	}, calls
}

func run(create startFunc, ev *events) (testcontainers.Container, error) {
	return startRetrying(context.Background(), eventT{ev}, "falkordb/falkordb", nil, create)
}

func TestWedgeRestartsOnceAndHandsBackTheSecondContainer(t *testing.T) {
	ev := &events{}
	create, calls := scripted(t, ev, wedgeErr("diag"), nil)
	got, err := run(create, ev)
	if err != nil || *calls != 2 {
		t.Fatalf("one wedge must give one restart that serves: err=%v calls=%d events=%v", err, *calls, ev.list)
	}
	if c, ok := got.(*eventContainer); !ok || c.name != "c2" {
		t.Fatalf("the second container must be handed back: %#v", got)
	}
	if ev.count("terminate c1") != 1 || ev.count("terminate c2") != 0 {
		t.Fatalf("the wedged container is terminated once, the serving one never: %v", ev.list)
	}
}

func TestWedgeTwiceFailsWithTheWedgeClassAndNeverStartsAThird(t *testing.T) {
	ev := &events{}
	create, calls := scripted(t, ev, wedgeErr("diag one"), wedgeErr("diag two"), wedgeErr("diag three"))
	_, err := run(create, ev)
	if *calls != 2 {
		t.Fatalf("a second wedge must not start a third container: calls=%d events=%v", *calls, ev.list)
	}
	var wedged *chfixture.ServerWedgedError
	if err == nil || !errors.Is(err, chfixture.ErrServerWedged) || !errors.As(err, &wedged) {
		t.Fatalf("the second wedge must fail with the wedge class: %v", err)
	}
	if !strings.Contains(err.Error(), "restarted once") || !strings.Contains(err.Error(), "diag two") {
		t.Fatalf("the failure must say the restart happened and keep the second diagnostics: %v", err)
	}
	if ev.count("terminate c2") != 1 {
		t.Fatalf("the second wedged container must be terminated: %v", ev.list)
	}
}

func TestWedgeDiagnosticsAreLoggedBeforeTheRestart(t *testing.T) {
	ev := &events{}
	create, _ := scripted(t, ev, wedgeErr("THREAD-STACKS-MARKER"), nil)
	if _, err := run(create, ev); err != nil {
		t.Fatal(err)
	}
	logged, term, second := ev.index("THREAD-STACKS-MARKER"), ev.index("terminate c1"), ev.index("create 2")
	if logged < 0 || second < 0 || term < 0 || !(logged < second) {
		t.Fatalf("the stack trace must be logged before the second create: %v", ev.list)
	}
}

func TestWedgeRestartIsLoud(t *testing.T) {
	ev := &events{}
	create, _ := scripted(t, ev, wedgeErr("diag"), nil)
	if _, err := run(create, ev); err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, l := range ev.list {
		if strings.HasPrefix(l, "log: "+wedgeRestartPrefix) {
			lines = append(lines, strings.TrimPrefix(l, "log: "))
		}
	}
	if len(lines) != 1 || !wedgeRestartLine.MatchString(lines[0]) {
		t.Fatalf("exactly one restart line matching %s: %v", wedgeRestartLine, ev.list)
	}
	if ev.count("log: "+wedgeWonLine) != 1 {
		t.Fatalf("a restart that wins must say so: %v", ev.list)
	}

	ev2 := &events{}
	create2, _ := scripted(t, ev2, wedgeErr("a"), wedgeErr("b"))
	_, _ = run(create2, ev2)
	if ev2.count("log: "+wedgeRestartPrefix) != 1 || ev2.count(wedgeWonLine) != 0 {
		t.Fatalf("a lost restart keeps its restart line and prints no won line: %v", ev2.list)
	}
}

func TestWedgeRestartNeedsACleanTerminate(t *testing.T) {
	ev := &events{}
	var calls int
	_, err := run(func(context.Context, testcontainers.GenericContainerRequest) (testcontainers.Container, error) {
		calls++
		return &eventContainer{ev: ev, name: "c1", termErr: errors.New("daemon refused terminate")}, wedgeErr("diag")
	}, ev)
	if calls != 1 || err == nil || !strings.Contains(err.Error(), "daemon refused terminate") || ev.count(wedgeRestartPrefix) != 0 {
		t.Fatalf("a failed cleanup is returned, not restarted over: calls=%d err=%v events=%v", calls, err, ev.list)
	}
}

func TestOneRestartAcrossUnreachableAndWedge(t *testing.T) {
	for name, tc := range map[string]struct {
		first, second error
		wantSecond    error
		wantFirstText string
	}{
		"unreachable then wedge": {unreachableErr(), wedgeErr("diag"), chfixture.ErrServerWedged, chfixture.ErrPublishedPortUnreachable.Error()},
		"wedge then unreachable": {wedgeErr("diag"), unreachableErr(), chfixture.ErrPublishedPortUnreachable, chfixture.ErrServerWedged.Error()},
	} {
		t.Run(name, func(t *testing.T) {
			ev := &events{}
			create, calls := scripted(t, ev, tc.first, tc.second, nil)
			_, err := run(create, ev)
			if *calls != 2 || err == nil || !errors.Is(err, tc.wantSecond) {
				t.Fatalf("one restart in total across both classes: calls=%d err=%v", *calls, err)
			}
			if !strings.Contains(err.Error(), tc.wantFirstText) || !strings.Contains(err.Error(), "restarted once") {
				t.Fatalf("the failure must name the first class and the restart: %v", err)
			}
		})
	}
}

func TestWedgeRestartUsesWhatIsLeftOfTheBudgetUnderTheFloor(t *testing.T) {
	run := func(spent time.Duration) (budgets []time.Duration, calls int, ev *events, err error) {
		ev = &events{}
		strategy := func(d time.Duration) wait.Strategy { budgets = append(budgets, d); return nil }
		create, n := scripted(t, ev, wedgeErr("diag"), nil)
		slow := func(ctx context.Context, r testcontainers.GenericContainerRequest) (testcontainers.Container, error) {
			if *n == 0 {
				time.Sleep(spent)
			}
			return create(ctx, r)
		}
		_, err = startRetryingWithin(context.Background(), eventT{ev}, "falkordb/falkordb", nil, slow, strategy, 2*time.Second, time.Second)
		return budgets, *n, ev, err
	}

	budgets, calls, ev, err := run(300 * time.Millisecond)
	if err != nil || calls != 2 || len(budgets) != 2 || budgets[0] != 2*time.Second || budgets[1] > 2*time.Second-300*time.Millisecond || budgets[1] < time.Second {
		t.Fatalf("with at least the floor left the wedge restart gets what is left, never more: budgets=%v calls=%d err=%v", budgets, calls, err)
	}
	if ev.count(wedgeRestartPrefix) != 1 {
		t.Fatalf("the restart line is printed: %v", ev.list)
	}

	_, calls, ev, err = run(1500 * time.Millisecond)
	if calls != 1 || err == nil || !errors.Is(err, chfixture.ErrServerWedged) || !strings.Contains(err.Error(), "no restart") {
		t.Fatalf("with less than the floor left there is no restart and the wedge class stays: calls=%d err=%v", calls, err)
	}
	if ev.count(wedgeRestartPrefix) != 0 {
		t.Fatalf("no restart line when no restart happens: %v", ev.list)
	}
}

func TestRestartedStartIsNeverStartedAgainByTheImageRetry(t *testing.T) {
	for name, first := range map[string]error{
		"wedge":       wedgeErr("diag"),
		"unreachable": unreachableErr(),
	} {
		t.Run(name, func(t *testing.T) {
			var calls int
			create := func(context.Context, testcontainers.GenericContainerRequest) (testcontainers.Container, error) {
				calls++
				switch calls {
				case 1:
					return &fakeContainer{}, first
				case 2:
					return &fakeContainer{}, imageMissing()
				}
				return &fakeContainer{}, nil
			}
			strategy := func(time.Duration) wait.Strategy { return nil }
			_, err := startServingWithin(context.Background(), eventT{&events{}}, "falkordb/falkordb", nil, create, strategy, 10*time.Second, time.Second)
			if calls != 2 {
				t.Fatalf("a readiness restart that was used ends the start, even when the replacement finds no image: creates=%d err=%v", calls, err)
			}
			if err == nil || !startterm.ImageMissingAtCreate(err) || !strings.Contains(err.Error(), "restarted once") {
				t.Fatalf("the replacement's failure class is kept and the restart is named: %v", err)
			}
		})
	}
}

func fakeClock(t *testing.T) (advance func(time.Duration), now func() time.Time) {
	cur := time.Unix(1_700_000_000, 0)
	prev := clockNow
	clockNow = func() time.Time { return cur }
	t.Cleanup(func() { clockNow = prev })
	return func(d time.Duration) { cur = cur.Add(d) }, func() time.Time { return cur }
}

// TestRestartBudgetIsTheTimeLeftToOneDeadlineFromTheFirstCreate: the budget a restart gets and the floor check are
// both deadline - now, taken after the replacement request is built, so the setup time of the replacement and the
// time the first start took are never promised twice. Fake clock: no real sleep.
func TestRestartBudgetIsTheTimeLeftToOneDeadlineFromTheFirstCreate(t *testing.T) {
	const total, floor = 100 * time.Second, 50 * time.Second
	for name, first := range map[string]error{"wedge": wedgeErr("diag"), "unreachable": unreachableErr()} {
		t.Run(name, func(t *testing.T) {
			advance, now := fakeClock(t)
			began := now()
			armed := false
			slowOpt := func(*testcontainers.ContainerRequest) {
				if armed {
					advance(5 * time.Second)
				}
			}
			var budgets []time.Duration
			var strategyAt []time.Time
			strategy := func(d time.Duration) wait.Strategy {
				budgets = append(budgets, d)
				strategyAt = append(strategyAt, now())
				return nil
			}
			var calls int
			create := func(context.Context, testcontainers.GenericContainerRequest) (testcontainers.Container, error) {
				calls++
				if calls == 1 {
					advance(20 * time.Second)
					armed = true
					return &fakeContainer{}, first
				}
				return &fakeContainer{}, nil
			}
			_, err := startRetryingWithin(context.Background(), eventT{&events{}}, "falkordb/falkordb", []Option{slowOpt}, create, strategy, total, floor)
			deadline := began.Add(total)
			if err != nil || calls != 2 || len(budgets) != 2 {
				t.Fatalf("calls=%d budgets=%v err=%v", calls, budgets, err)
			}
			if want := deadline.Sub(strategyAt[1]); budgets[1] != want || budgets[1] != 75*time.Second {
				t.Fatalf("the restart budget must be deadline - now (%s), got %s", want, budgets[1])
			}
			if strategyAt[1].Add(budgets[1]).After(deadline) {
				t.Fatalf("the restart wait ends after the one deadline: %s + %s > %s", strategyAt[1].Sub(began), budgets[1], total)
			}
		})
	}
}

func TestRestartFloorIsCheckedAgainstTheSameDeadlineAfterTheReplacementIsBuilt(t *testing.T) {
	const total, floor = 100 * time.Second, 50 * time.Second
	for name, first := range map[string]error{"wedge": wedgeErr("diag"), "unreachable": unreachableErr()} {
		t.Run(name, func(t *testing.T) {
			advance, _ := fakeClock(t)
			armed := false
			slowOpt := func(*testcontainers.ContainerRequest) {
				if armed {
					advance(15 * time.Second)
				}
			}
			var calls int
			create := func(context.Context, testcontainers.GenericContainerRequest) (testcontainers.Container, error) {
				calls++
				advance(40 * time.Second)
				armed = true
				return &fakeContainer{}, first
			}
			strategy := func(time.Duration) wait.Strategy { return nil }
			ev := &events{}
			_, err := startRetryingWithin(context.Background(), eventT{ev}, "falkordb/falkordb", []Option{slowOpt}, create, strategy, total, floor)
			if calls != 1 || err == nil || !strings.Contains(err.Error(), "no restart") {
				t.Fatalf("45s left after the replacement is built is under the 50s floor: calls=%d err=%v", calls, err)
			}
			if ev.count("restarting once") != 0 {
				t.Fatalf("no restart line when no restart happens: %v", ev.list)
			}
		})
	}
}
