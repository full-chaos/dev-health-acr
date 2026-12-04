package chfixture

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"sort"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
	tcexec "github.com/testcontainers/testcontainers-go/exec"
	"github.com/testcontainers/testcontainers-go/wait"
)

const (
	falkorServeBudget   = 2 * time.Minute
	falkorServeTryLimit = 3 * time.Second
	falkorServePoll     = 250 * time.Millisecond
)

// FalkorReady is the wait strategy for a FalkorDB container. A host-mapped port is open as soon as the container
// network is up, before the server answers, so a bare listening-port wait reports ready while the first command
// still hangs. This strategy returns only after the server answers PING and GRAPH.LIST on the mapped port, logs
// every failed try, and fails with the last error when the budget ends. It also creates an index on a throwaway
// graph, the command the adapter's schema bootstrap issues first, and deletes that graph on every path.
func FalkorReady() wait.Strategy {
	return FalkorReadyWithin(falkorServeBudget)
}

// FalkorReadyWithin is FalkorReady with an explicit budget.
func FalkorReadyWithin(budget time.Duration) wait.Strategy {
	return falkorServing{budget: budget}
}

// ErrPublishedPortUnreachable marks a failed wait where the server answered PING inside the container for a
// sustained time while the host-mapped port never answered. A fresh container gets a new port mapping, so this is
// the one readiness failure a caller may retry; every other failure is a hard fail.
var ErrPublishedPortUnreachable = errors.New("server answers inside the container but the published port never did")

// PortUnreachableError is the ErrPublishedPortUnreachable failure with the facts the fixture's log line reports.
type PortUnreachableError struct {
	Port    string
	Tries   int
	Elapsed time.Duration
	Err     error
}

func (e *PortUnreachableError) Error() string        { return e.Err.Error() }
func (e *PortUnreachableError) Unwrap() error        { return e.Err }
func (e *PortUnreachableError) Is(target error) bool { return target == ErrPublishedPortUnreachable }

// ErrServerWedged marks a failed wait where the server answered PING on the mapped port and then stopped answering
// both there and inside the container, and was still silent when the budget ended or after falkorWedgeAfter of silence.
// A server that recovers before then passes; this error names the state and carries the diagnostics. A caller may start
// one fresh container over it: the stall is the server's, and a new server starts clean.
var ErrServerWedged = errors.New("server answered and then stopped answering on the mapped port and inside the container")

// ServerWedgedError is the ErrServerWedged failure. Graph and InFlight name the probe graph and the statement that got
// no reply on the last try the server answered PING; Diagnostics holds what WaitUntilReady read from the container.
type ServerWedgedError struct {
	Graph       string
	InFlight    string
	ServedTry   int
	Tries       int
	Silent      time.Duration
	Elapsed     time.Duration
	Err         error
	Diagnostics string
}

func (e *ServerWedgedError) Error() string {
	if e.Diagnostics == "" {
		return e.Err.Error()
	}
	return e.Err.Error() + "\n" + e.Diagnostics
}
func (e *ServerWedgedError) Unwrap() error        { return e.Err }
func (e *ServerWedgedError) Is(target error) bool { return target == ErrServerWedged }

const falkorUnreachableAfter = 10 * time.Second

// falkorWedgeAfter is how long a server that served and then went silent everywhere is given before the wait names
// it stalled and returns, so a caller that restarts a stalled server still has budget left to do it. A wait whose
// budget is shorter never reaches it. It is a variable only so a test can shorten it.
var falkorWedgeAfter = 40 * time.Second

type falkorServing struct {
	budget time.Duration
	// zero means the package default; set only by tests that need a shorter clock.
	tryLimit, poll, unreachableAfter time.Duration
}

func orDefault(d, def time.Duration) time.Duration {
	if d == 0 {
		return def
	}
	return d
}

func (f falkorServing) WaitUntilReady(ctx context.Context, target wait.StrategyTarget) error {
	host, err := target.Host(ctx)
	if err != nil {
		return fmt.Errorf("falkordb ready: host: %w", err)
	}
	port, err := target.MappedPort(ctx, "6379/tcp")
	if err != nil {
		return fmt.Errorf("falkordb ready: mapped port: %w", err)
	}
	inside := func(ctx context.Context) error {
		code, out, err := target.Exec(ctx, []string{"redis-cli", "ping"})
		if err != nil {
			return fmt.Errorf("exec redis-cli ping: %w", err)
		}
		body, _ := io.ReadAll(io.LimitReader(out, 4096))
		if code != 0 || !strings.Contains(string(body), "PONG") {
			return fmt.Errorf("redis-cli ping inside the container: exit %d, output %q", code, strings.TrimSpace(string(body)))
		}
		return nil
	}
	tryLimit := orDefault(f.tryLimit, falkorServeTryLimit)
	err = awaitFalkorServingInside(ctx, net.JoinHostPort(host, port.Port()), f.budget, tryLimit, orDefault(f.poll, falkorServePoll), orDefault(f.unreachableAfter, falkorUnreachableAfter), inside, log.Printf)
	var wedged *ServerWedgedError
	if errors.As(err, &wedged) {
		wedged.Diagnostics = diagnoseFalkorContainer(target, tryLimit, true)
	}
	return err
}

const (
	falkorLogTail = 4096
	// falkorStackCap bounds the kept STACK TRACE section; falkorLogTail is far too small for every thread's stack.
	falkorStackCap     = 32 << 10
	falkorStackMarker  = "------ STACK TRACE ------"
	falkorLogReadLimit = 8 << 20
)

// DiagnoseFalkorContainer reads the same state as a stalled wait reports, for a test whose FalkorDB failed a command
// after the start passed, so the failure says whether the server exited, was killed or is still up. It never takes
// the crash report: the server may not be stalled.
func DiagnoseFalkorContainer(target wait.StrategyTarget) string {
	return diagnoseFalkorContainer(target, falkorServeTryLimit, false)
}

// diagnoseFalkorContainer reads what a stalled server leaves behind: the image, the container state, the main
// process status and per-thread state and wait channel, and the tail of the container log. Each read has its own
// deadline and a failed read is reported in place, so a stalled daemon cannot hold the failure back. On the stall
// verdict (wedged) it also reads each thread's blocking syscall and then takes the server's crash report, whose
// STACK TRACE section names the lock every thread waits on; wchan alone only says "futex".
func diagnoseFalkorContainer(target wait.StrategyTarget, stepLimit time.Duration, wedged bool) string {
	var lines []string
	step := func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.Background(), stepLimit)
	}

	ctx, cancel := step()
	info, err := target.Inspect(ctx)
	cancel()
	switch {
	case err != nil:
		lines = append(lines, fmt.Sprintf("container inspect: unavailable: %v", err))
	default:
		image := ""
		if info.Config != nil {
			image = info.Config.Image
		}
		lines = append(lines, fmt.Sprintf("container image: %s (image id %s)", image, info.Image))
		if st := info.State; st != nil {
			lines = append(lines, fmt.Sprintf("container state: status=%s running=%t paused=%t restarting=%t oom_killed=%t dead=%t pid=%d exit=%d started=%s error=%q",
				st.Status, st.Running, st.Paused, st.Restarting, st.OOMKilled, st.Dead, st.Pid, st.ExitCode, st.StartedAt, st.Error))
		} else {
			lines = append(lines, "container state: unavailable: inspect carried no state")
		}
	}

	execRead := func(label string, cmd []string, keep func(string) bool) []string {
		ctx, cancel := step()
		defer cancel()
		code, out, err := target.Exec(ctx, cmd, tcexec.Multiplexed())
		if err != nil {
			lines = append(lines, fmt.Sprintf("%s: unavailable: %v", label, err))
			return nil
		}
		body, _ := io.ReadAll(io.LimitReader(out, falkorLogTail))
		var kept []string
		for _, l := range strings.Split(strings.TrimSpace(string(body)), "\n") {
			if keep == nil || keep(l) {
				kept = append(kept, "  "+l)
			}
		}
		lines = append(lines, fmt.Sprintf("%s (exit %d):", label, code))
		lines = append(lines, kept...)
		return kept
	}
	status := execRead("/proc/1/status", []string{"cat", "/proc/1/status"}, func(l string) bool {
		return strings.HasPrefix(l, "Name:") || strings.HasPrefix(l, "State:") || strings.HasPrefix(l, "Threads:") || strings.HasPrefix(l, "VmRSS:")
	})
	execRead("threads of pid 1 (tid state wchan comm)", []string{"sh", "-c", `for t in /proc/1/task/*; do printf '%s %s %s %s\n' "${t##*/}" "$(sed 's/.*) //' "$t/stat" | cut -d' ' -f1)" "$(cat "$t/wchan" 2>/dev/null)" "$(cat "$t/comm")"; done`}, nil)
	if wedged {
		// syscall number and raw arguments only: for futex the first argument is the lock address, so threads that
		// wait on one lock share it. A ptrace-denied read prints its own error in place.
		execRead("blocking syscall of each thread of pid 1 (tid nr args)", []string{"sh", "-c", `for t in /proc/1/task/*; do printf '%s %s\n' "${t##*/}" "$(cat "$t/syscall" 2>&1)"; done`}, nil)
	}

	ctx, cancel = step()
	rc, err := target.Logs(ctx)
	if err != nil {
		cancel()
		lines = append(lines, fmt.Sprintf("container log: unavailable: %v", err))
	} else {
		body, readErr := readTail(rc, falkorLogTail)
		_ = rc.Close()
		cancel()
		lines = append(lines, fmt.Sprintf("container log (last %d bytes):", len(body)), strings.TrimRight(string(body), "\n"))
		if readErr != nil {
			lines = append(lines, fmt.Sprintf("container log: read stopped: %v", readErr))
		}
	}
	if wedged {
		lines = append(lines, falkorCrashStacks(target, stepLimit, status)...)
	}
	return strings.Join(lines, "\n")
}

// falkorCrashStacks sends SIGSEGV to pid 1 of the stalled server's own container (target is that container, so the
// exec runs in its pid namespace) and keeps only the STACK TRACE section of the crash report the server logs: frames
// and thread names, never the INFO, CLIENT LIST or CONFIG sections that follow it. It is taken only on the stall
// verdict, after every other read, and only when pid 1 is redis-server; the test fails on that verdict anyway.
func falkorCrashStacks(target wait.StrategyTarget, stepLimit time.Duration, status []string) []string {
	name := ""
	for _, l := range status {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), "Name:"); ok {
			name = strings.TrimSpace(v)
		}
	}
	if name != "redis-server" {
		return []string{fmt.Sprintf("crash report: not taken: pid 1 is %q, not redis-server", name)}
	}
	ctx, cancel := context.WithTimeout(context.Background(), stepLimit)
	code, _, err := target.Exec(ctx, []string{"sh", "-c", "kill -SEGV 1"}, tcexec.Multiplexed())
	cancel()
	if err != nil || code != 0 {
		return []string{fmt.Sprintf("crash report: SIGSEGV to pid 1 failed: exit %d: %v", code, err)}
	}
	waitFor := 3 * stepLimit
	ended := time.Now().Add(waitFor)
	section, complete := "", false
	for {
		section, complete = readFalkorStackSection(target, stepLimit)
		if complete || !time.Now().Before(ended) {
			break
		}
		time.Sleep(stepLimit / 12)
	}
	if section == "" {
		return []string{fmt.Sprintf("crash report: no STACK TRACE section in the log %s after SIGSEGV to pid 1", waitFor)}
	}
	head := "crash report (STACK TRACE section, every thread):"
	if !complete {
		head = fmt.Sprintf("crash report (STACK TRACE section, no section end within %s):", waitFor)
	}
	if len(section) > falkorStackCap {
		section = section[:falkorStackCap] + fmt.Sprintf("\n(cut at %d bytes)", falkorStackCap)
	}
	return []string{head, section}
}

// readFalkorStackSection reads the container log and returns the text from the STACK TRACE marker to the next
// section header, and whether that header was there.
func readFalkorStackSection(target wait.StrategyTarget, stepLimit time.Duration) (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), stepLimit)
	defer cancel()
	rc, err := target.Logs(ctx)
	if err != nil {
		return "", false
	}
	defer func() { _ = rc.Close() }()
	body, _ := io.ReadAll(io.LimitReader(rc, falkorLogReadLimit))
	log := string(body)
	at := strings.Index(log, falkorStackMarker)
	if at < 0 {
		return "", false
	}
	rest := log[at:]
	if end := strings.Index(rest[len(falkorStackMarker):], "\n------ "); end >= 0 {
		return strings.TrimRight(rest[:len(falkorStackMarker)+end], "\n"), true
	}
	return strings.TrimRight(rest, "\n"), false
}

func awaitFalkorServing(ctx context.Context, addr string, budget, tryLimit, poll time.Duration, logf func(string, ...any)) error {
	return awaitFalkorServingInside(ctx, addr, budget, tryLimit, poll, 0, nil, logf)
}

// awaitFalkorServingInside probes addr from the runner. When inside is set, every failed try also asks the server
// from inside the container, so a dead published port is told apart from a server that is not up, and a server that
// answered PING and then went silent everywhere is told apart from both. unreachableAfter is how long either state
// must hold: a dead published port ends the wait early with ErrPublishedPortUnreachable; a silent server is named
// ErrServerWedged when the budget ends or after falkorWedgeAfter of silence.
func awaitFalkorServingInside(ctx context.Context, addr string, budget, tryLimit, poll, unreachableAfter time.Duration, inside func(context.Context) error, logf func(string, ...any)) error {
	began := time.Now()
	deadline := began.Add(budget)
	graph, err := probeGraphName()
	if err != nil {
		return err
	}
	defer deleteProbeGraph(newFalkorClient(addr, tryLimit), graph, tryLimit, logf)
	var last error
	var history []string
	var insideOKSince, silentSince time.Time
	servedTry, inFlight := 0, ""
	for try := 1; ; try++ {
		tryBegan := time.Now()
		last = probeFalkor(ctx, addr, graph, tryLimit)
		if last == nil {
			logf("falkordb serving on %s after %dms, %d tries", addr, time.Since(began).Milliseconds(), try)
			return nil
		}
		line := fmt.Sprintf("try %d at %dms: %v", try, time.Since(began).Milliseconds(), last)
		if inside != nil {
			insideCtx, cancel := context.WithTimeout(ctx, tryLimit)
			insideErr := inside(insideCtx)
			cancel()
			var pingStep *pingStepError
			hostPingFailed := errors.As(last, &pingStep)
			if !hostPingFailed {
				servedTry, inFlight = try, probeStatement(last)
			}
			if insideErr == nil && hostPingFailed {
				line += "; inside the container: answers PING"
				if insideOKSince.IsZero() {
					insideOKSince = time.Now()
				}
			} else if insideErr == nil {
				line += "; inside the container: answers PING; host PING answered"
				insideOKSince = time.Time{}
			} else {
				line += fmt.Sprintf("; inside the container: %v", insideErr)
				insideOKSince = time.Time{}
			}
			if servedTry > 0 && hostPingFailed && insideErr != nil {
				if silentSince.IsZero() {
					silentSince = tryBegan
				}
			} else {
				silentSince = time.Time{}
			}
		}
		history = append(history, line)
		logf("falkordb not serving on %s yet (%s)", addr, line)
		if ctx.Err() != nil {
			return fmt.Errorf("falkordb not serving on %s: %w (last probe error: %v)", addr, ctx.Err(), last)
		}
		if inside != nil && !insideOKSince.IsZero() && time.Since(insideOKSince) >= unreachableAfter {
			_, port, _ := net.SplitHostPort(addr)
			return &PortUnreachableError{Port: port, Tries: try, Elapsed: time.Since(began).Round(time.Millisecond), Err: fmt.Errorf("falkordb not serving on %s after %s: %w: %w\n%s", addr, time.Since(began).Round(time.Millisecond), ErrPublishedPortUnreachable, last, summarizeTries(history))}
		}
		budgetEnds := time.Now().Add(poll).After(deadline)
		if inside != nil && !silentSince.IsZero() && time.Since(silentSince) >= unreachableAfter && (budgetEnds || time.Since(silentSince) >= falkorWedgeAfter) {
			silent, elapsed := time.Since(silentSince).Round(time.Millisecond), time.Since(began).Round(time.Millisecond)
			ended := fmt.Sprintf("when the %s budget ended", budget)
			if !budgetEnds {
				ended = fmt.Sprintf("after %s of silence inside the %s budget", silent, budget)
			}
			return &ServerWedgedError{Graph: graph, InFlight: inFlight, ServedTry: servedTry, Tries: try, Silent: silent, Elapsed: elapsed,
				Err: fmt.Errorf("falkordb on %s stopped answering after it served and was still silent %s: try %d answered PING, then %s got no reply; host PING and the in-container ping have both failed for the last %s (%d tries, %s elapsed): %w: %w\n%s",
					addr, ended, servedTry, inFlight, silent, try, elapsed, ErrServerWedged, last, summarizeTries(history))}
		}
		if budgetEnds {
			return fmt.Errorf("falkordb not serving on %s within %s: %w\n%s", addr, budget, last, summarizeTries(history))
		}
		select {
		case <-ctx.Done():
		case <-time.After(poll):
		}
	}
}

func summarizeTries(history []string) string {
	const edge = 5
	if len(history) <= 2*edge {
		return strings.Join(history, "\n")
	}
	skipped := fmt.Sprintf("... %d tries omitted ...", len(history)-2*edge)
	return strings.Join(append(append(append([]string{}, history[:edge]...), skipped), history[len(history)-edge:]...), "\n")
}

func newFalkorClient(addr string, tryLimit time.Duration) *redis.Client {
	return redis.NewClient(&redis.Options{Addr: addr, MaxRetries: -1, Protocol: 2, DisableIdentity: true, DialTimeout: tryLimit, ReadTimeout: tryLimit, WriteTimeout: tryLimit, Dialer: loopbackDialer(tryLimit)})
}

// loopbackDialer dials every address the host name resolves to, IPv4 first, each for its share of the try, so a
// name that resolves to ::1 and 127.0.0.1 cannot park the whole try on one dead family.
func loopbackDialer(tryLimit time.Duration) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, _, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, err
		}
		sort.SliceStable(ips, func(i, j int) bool { return ips[i].IP.To4() != nil && ips[j].IP.To4() == nil })
		var errs []error
		for _, ip := range ips {
			dctx, cancel := context.WithTimeout(ctx, tryLimit/time.Duration(len(ips)))
			conn, err := (&net.Dialer{}).DialContext(dctx, "tcp", net.JoinHostPort(ip.String(), port))
			cancel()
			if err == nil {
				return conn, nil
			}
			errs = append(errs, err)
		}
		return nil, errors.Join(errs...)
	}
}

// probeStepError marks a probe whose PING was answered and which then failed at the named statement.
type probeStepError struct {
	statement string
	err       error
}

func (e *probeStepError) Error() string { return e.err.Error() }
func (e *probeStepError) Unwrap() error { return e.err }

func probeStatement(err error) string {
	var step *probeStepError
	if errors.As(err, &step) {
		return step.statement
	}
	return "no statement"
}

const probeIndexStatement = "CREATE INDEX FOR (n:ReadyProbe) ON (n.k)"

// readTail reads r to the end and returns its last n bytes.
func readTail(r io.Reader, n int) ([]byte, error) {
	tail := make([]byte, 0, 2*n)
	buf := make([]byte, 32<<10)
	for {
		k, err := r.Read(buf)
		tail = append(tail, buf[:k]...)
		if len(tail) > n {
			tail = append(tail[:0], tail[len(tail)-n:]...)
		}
		if err == io.EOF {
			return tail, nil
		}
		if err != nil {
			return tail, err
		}
	}
}

// pingStepError marks a probe that failed at the PING step (dial, write or read of PING), as opposed to a later
// command; only a host-side PING that never answers can mean the published port is dead.
type pingStepError struct{ err error }

func (e *pingStepError) Error() string { return e.err.Error() }
func (e *pingStepError) Unwrap() error { return e.err }

func probeGraphName() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("falkordb ready: probe graph name: %w", err)
	}
	return "acr_ready_probe_" + hex.EncodeToString(b[:]), nil
}

func deleteProbeGraph(client *redis.Client, graph string, tryLimit time.Duration, logf func(string, ...any)) {
	defer func() { _ = client.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), tryLimit)
	defer cancel()
	if err := client.Do(ctx, "GRAPH.DELETE", graph).Err(); err != nil && !strings.Contains(err.Error(), "empty key") {
		logf("falkordb probe graph %s not deleted: %v", graph, err)
	}
}

// falkorIndexTryFactor is how many tries long the first index command may run. A fresh server builds its first graph
// and index on this command (CHAOS-14810: a CI server went silent for good right after a 3s try cut this command
// off mid-build), so the probe lets it finish instead of closing the connection under it.
const falkorIndexTryFactor = 6

func probeFalkor(ctx context.Context, addr, graph string, tryLimit time.Duration) error {
	client := newFalkorClient(addr, tryLimit)
	defer func() { _ = client.Close() }()
	tryCtx, cancel := context.WithTimeout(ctx, tryLimit)
	defer cancel()
	if err := client.Ping(tryCtx).Err(); err != nil {
		return &pingStepError{err: fmt.Errorf("PING: %w", err)}
	}
	if err := client.Do(tryCtx, "GRAPH.LIST").Err(); err != nil {
		return &probeStepError{statement: "GRAPH.LIST", err: fmt.Errorf("GRAPH.LIST: %w", err)}
	}
	indexLimit := falkorIndexTryFactor * tryLimit
	indexClient := newFalkorClient(addr, indexLimit)
	defer func() { _ = indexClient.Close() }()
	indexCtx, indexCancel := context.WithTimeout(ctx, indexLimit)
	defer indexCancel()
	if err := indexClient.Do(indexCtx, "GRAPH.QUERY", graph, probeIndexStatement).Err(); err != nil && !alreadyIndexed(err) {
		return &probeStepError{statement: fmt.Sprintf("GRAPH.QUERY %s %q", graph, probeIndexStatement), err: fmt.Errorf("GRAPH.QUERY CREATE INDEX: %w", err)}
	}
	return nil
}

// alreadyIndexed reports the error a repeated CREATE INDEX gets when an earlier try executed but its reply was lost;
// the adapter's schema bootstrap treats the same error as success.
func alreadyIndexed(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "already indexed") || strings.Contains(msg, "already exists")
}
