package chfixture

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	tcexec "github.com/testcontainers/testcontainers-go/exec"
)

// wedgingServer answers PING and GRAPH.LIST until the first GRAPH.QUERY arrives; from then on every connection, old
// or new, is accepted and never answered, until thaw is closed, after which it answers again; once thawed, the index
// command fails until indexReadyAt.
type wedgingServer struct {
	addr         string
	wedged       atomic.Bool
	thaw         chan struct{}
	indexReadyAt atomic.Int64
}

func newWedgingServer(t *testing.T) *wedgingServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &wedgingServer{addr: ln.Addr().String(), thaw: make(chan struct{})}
	var mu sync.Mutex
	var conns []net.Conn
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, c)
			mu.Unlock()
			go s.serve(c)
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, c := range conns {
			_ = c.Close()
		}
	})
	return s
}

func (s *wedgingServer) frozen() bool {
	if !s.wedged.Load() {
		return false
	}
	select {
	case <-s.thaw:
		return false
	default:
		return true
	}
}

func (s *wedgingServer) serve(c net.Conn) {
	buf := make([]byte, 4096)
	for {
		n, err := c.Read(buf)
		if err != nil {
			return
		}
		req := strings.ToUpper(string(buf[:n]))
		if strings.Contains(req, "GRAPH.QUERY") {
			s.wedged.CompareAndSwap(false, true)
		}
		if s.frozen() {
			continue
		}
		switch {
		case strings.Contains(req, "PING"):
			_, _ = c.Write([]byte("+PONG\r\n"))
		case strings.Contains(req, "GRAPH.LIST"):
			_, _ = c.Write([]byte("*0\r\n"))
		case strings.Contains(req, "GRAPH.QUERY") && time.Now().UnixNano() < s.indexReadyAt.Load():
			_, _ = c.Write([]byte("-ERR Index not ready\r\n"))
		case strings.Contains(req, "GRAPH.QUERY"):
			_, _ = c.Write([]byte("*1\r\n$18\r\nIndices created: 1\r\n"))
		case strings.Contains(req, "GRAPH.DELETE"):
			_, _ = c.Write([]byte("+Graph removed\r\n"))
		case strings.Contains(req, "HELLO"), strings.Contains(req, "CLIENT"):
			_, _ = c.Write([]byte("-ERR unknown command\r\n"))
		}
	}
}

func insideNoReply(context.Context) error {
	return errors.New("exec redis-cli ping: context deadline exceeded")
}

func TestAwaitFalkorServingNamesAServerThatStopsAnsweringAfterItServed(t *testing.T) {
	s := newWedgingServer(t)
	var pl probeLog
	began := time.Now()
	err := awaitFalkorServingInside(context.Background(), s.addr, 1500*time.Millisecond, 100*time.Millisecond, 20*time.Millisecond, 300*time.Millisecond, insideNoReply, pl.logf)
	if !errors.Is(err, ErrServerWedged) {
		t.Fatalf("a server that answered PING and then went silent on the port and inside must be named as stalled: %v", err)
	}
	if errors.Is(err, ErrPublishedPortUnreachable) {
		t.Fatalf("a stalled server is not a dead published port: %v", err)
	}
	if took := time.Since(began); took < 1400*time.Millisecond || took > 5*time.Second {
		t.Fatalf("a stalled server keeps the whole budget, so a recovery inside it would still pass: %s", took)
	}
	var wedged *ServerWedgedError
	if !errors.As(err, &wedged) {
		t.Fatalf("the error must carry the stall facts: %T", err)
	}
	wantStatement := `GRAPH.QUERY ` + wedged.Graph + ` "CREATE INDEX FOR (n:ReadyProbe) ON (n.k)"`
	if !strings.HasPrefix(wedged.Graph, "acr_ready_probe_") || wedged.InFlight != wantStatement || wedged.ServedTry != 1 {
		t.Fatalf("graph=%q inFlight=%q servedTry=%d", wedged.Graph, wedged.InFlight, wedged.ServedTry)
	}
	if wedged.Silent < 300*time.Millisecond {
		t.Fatalf("the stall must be reported only after the silence window, got %s", wedged.Silent)
	}
	for _, want := range []string{"stopped answering after it served and was still silent when the 1.5s budget ended", "try 1 answered PING", wantStatement, "PING", "inside the container: exec redis-cli ping: context deadline exceeded"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the error must carry %q: %v", want, err)
		}
	}
}

func TestAwaitFalkorServingNeverCallsANeverServedServerStalled(t *testing.T) {
	addr := silentListener(t)
	var pl probeLog
	err := awaitFalkorServingInside(context.Background(), addr, 700*time.Millisecond, 100*time.Millisecond, 20*time.Millisecond, 200*time.Millisecond, insideNoReply, pl.logf)
	if err == nil || errors.Is(err, ErrServerWedged) {
		t.Fatalf("a server that never answered PING is not up, not stalled: %v", err)
	}
	if !strings.Contains(err.Error(), "within 700ms") {
		t.Fatalf("a server that never answered must use the whole budget: %v", err)
	}
}

func TestAwaitFalkorServingCallsASilentPortWithALiveInsideServerUnreachableEvenAfterItServed(t *testing.T) {
	s := newWedgingServer(t)
	var pl probeLog
	err := awaitFalkorServingInside(context.Background(), s.addr, 20*time.Second, 100*time.Millisecond, 20*time.Millisecond, 300*time.Millisecond, func(context.Context) error { return nil }, pl.logf)
	if !errors.Is(err, ErrPublishedPortUnreachable) || errors.Is(err, ErrServerWedged) {
		t.Fatalf("a server that answers inside is not stalled, whatever the port does: %v", err)
	}
}

func TestAwaitFalkorServingAcceptsAServerWhoseSilenceEndsInsideTheWindow(t *testing.T) {
	s := newWedgingServer(t)
	go func() {
		for !s.wedged.Load() {
			time.Sleep(5 * time.Millisecond)
		}
		time.Sleep(250 * time.Millisecond)
		close(s.thaw)
	}()
	var pl probeLog
	if err := awaitFalkorServingInside(context.Background(), s.addr, 20*time.Second, 100*time.Millisecond, 20*time.Millisecond, 2*time.Second, insideNoReply, pl.logf); err != nil {
		t.Fatalf("a server that answers again before the silence window ends must be accepted: %v\n%s", err, strings.Join(pl.lines, "\n"))
	}
}

func TestAwaitFalkorServingAcceptsAServerThatRecoversAfterASilenceLongerThanTheWindow(t *testing.T) {
	s := newWedgingServer(t)
	go func() {
		for !s.wedged.Load() {
			time.Sleep(5 * time.Millisecond)
		}
		time.Sleep(800 * time.Millisecond)
		close(s.thaw)
	}()
	var pl probeLog
	if err := awaitFalkorServingInside(context.Background(), s.addr, 5*time.Second, 100*time.Millisecond, 20*time.Millisecond, 300*time.Millisecond, insideNoReply, pl.logf); err != nil {
		t.Fatalf("a server that recovers inside the budget must pass, however long it was silent: %v\n%s", err, strings.Join(pl.lines, "\n"))
	}
}

func TestAwaitFalkorServingDoesNotCallAServerStalledWhenItAnswersPINGAgainBeforeTheBudgetEnds(t *testing.T) {
	s := newWedgingServer(t)
	s.indexReadyAt.Store(time.Now().Add(time.Hour).UnixNano())
	go func() {
		for !s.wedged.Load() {
			time.Sleep(5 * time.Millisecond)
		}
		time.Sleep(500 * time.Millisecond)
		close(s.thaw)
	}()
	var pl probeLog
	err := awaitFalkorServingInside(context.Background(), s.addr, 1500*time.Millisecond, 100*time.Millisecond, 20*time.Millisecond, 300*time.Millisecond, insideNoReply, pl.logf)
	if err == nil || errors.Is(err, ErrServerWedged) {
		t.Fatalf("a silence that ended before the budget did must not make the final verdict a stall: %v\n%s", err, strings.Join(pl.lines, "\n"))
	}
	if !strings.Contains(err.Error(), "CREATE INDEX") {
		t.Fatalf("the hard fail must carry the index error: %v", err)
	}
}

func TestAwaitFalkorServingDoesNotCallAServerThatStillAnswersInsideStalled(t *testing.T) {
	s := newWedgingServer(t)
	var calls atomic.Int32
	inside := func(ctx context.Context) error {
		if calls.Add(1)%2 == 0 {
			return nil
		}
		return insideNoReply(ctx)
	}
	var pl probeLog
	err := awaitFalkorServingInside(context.Background(), s.addr, 1500*time.Millisecond, 100*time.Millisecond, 20*time.Millisecond, 300*time.Millisecond, inside, pl.logf)
	if err == nil || errors.Is(err, ErrServerWedged) || errors.Is(err, ErrPublishedPortUnreachable) {
		t.Fatalf("a server that keeps answering inside the container is not stalled: %v", err)
	}
	if !strings.Contains(err.Error(), "within 1.5s") {
		t.Fatalf("the generic budget failure must be returned: %v", err)
	}
}

func TestAwaitFalkorServingDoesNotCallASilenceShorterThanTheWindowAStall(t *testing.T) {
	s := newWedgingServer(t)
	var pl probeLog
	err := awaitFalkorServingInside(context.Background(), s.addr, 700*time.Millisecond, 100*time.Millisecond, 20*time.Millisecond, 5*time.Second, insideNoReply, pl.logf)
	if err == nil || errors.Is(err, ErrServerWedged) {
		t.Fatalf("a silence shorter than the window at the budget end is not named a stall: %v", err)
	}
	if !strings.Contains(err.Error(), "within 700ms") {
		t.Fatalf("the generic budget failure must be returned: %v", err)
	}
}

func TestAwaitFalkorServingNeverCallsAServerThatStillAnswersPINGStalled(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	var deleted atomic.Int32
	far := time.Now().Add(time.Hour)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go serveFakeRESP(c, time.Time{}, far, &deleted)
		}
	}()
	var pl probeLog
	err = awaitFalkorServingInside(context.Background(), ln.Addr().String(), 1500*time.Millisecond, 100*time.Millisecond, 20*time.Millisecond, 300*time.Millisecond, insideNoReply, pl.logf)
	if err == nil || errors.Is(err, ErrServerWedged) {
		t.Fatalf("a server whose host PING still answers is not stalled, whatever the inside probe says: %v", err)
	}
	if !strings.Contains(err.Error(), "CREATE INDEX") || !strings.Contains(err.Error(), "within 1.5s") {
		t.Fatalf("the hard fail must carry the index error after the whole budget: %v", err)
	}
}

type stalledTarget struct {
	host, port string
	hangExec   bool
	inspectErr error
	// pid1Name is the Name line of /proc/1/status; empty means redis-server.
	pid1Name string
	// crashLog is appended to the container log once pid 1 got SIGSEGV.
	crashLog string
	killed   atomic.Int32
}

func (s *stalledTarget) Host(context.Context) (string, error) { return s.host, nil }
func (s *stalledTarget) Ports(context.Context) (network.PortMap, error) {
	return nil, errors.New("not used")
}

func (s *stalledTarget) MappedPort(context.Context, string) (network.Port, error) {
	return network.ParsePort(s.port + "/tcp")
}

func (s *stalledTarget) Inspect(context.Context) (*container.InspectResponse, error) {
	if s.inspectErr != nil {
		return nil, s.inspectErr
	}
	// Assigned, not composite-literal fields: the image-pin scan reads every `Image:` literal as a container image.
	info := &container.InspectResponse{Config: &container.Config{}, State: &container.State{Status: "running", Running: true, Pid: 4242, StartedAt: "2026-10-25T00:44:46Z"}}
	info.Image = "sha256:1111"
	info.Config.Image = "falkordb/falkordb@sha256:ad09"
	return info, nil
}

func (s *stalledTarget) Logs(context.Context) (io.ReadCloser, error) {
	log := strings.Repeat("x", 2<<20) + "\n1:M * Ready to accept connections tcp\n"
	if s.killed.Load() > 0 {
		log += s.crashLog
	}
	return io.NopCloser(strings.NewReader(log)), nil
}

func (s *stalledTarget) Exec(ctx context.Context, cmd []string, _ ...tcexec.ProcessOption) (int, io.Reader, error) {
	if s.hangExec {
		<-ctx.Done()
		return 0, nil, ctx.Err()
	}
	switch cmd[0] {
	case "redis-cli":
		<-ctx.Done()
		return 0, nil, ctx.Err()
	case "cat":
		name := s.pid1Name
		if name == "" {
			name = "redis-server"
		}
		return 0, bytes.NewBufferString("Name:\t" + name + "\nUmask:\t0022\nState:\tS (sleeping)\nThreads:\t9\nVmRSS:\t12345 kB\n"), nil
	}
	script := strings.Join(cmd, " ")
	switch {
	case strings.Contains(script, "kill -SEGV 1"):
		s.killed.Add(1)
		return 0, bytes.NewBufferString(""), nil
	case strings.Contains(script, "/syscall"):
		return 0, bytes.NewBufferString("1 202 0x55d0c0de1000 0x80 0x2 0x0 0x0 0x0 0x7ffd 0x7f01\n7 202 0x55d0c0de1000 0x80 0x2 0x0 0x0 0x0 0x7ffd 0x7f02\n"), nil
	default:
		return 0, bytes.NewBufferString("1 S do_epoll_wait redis-server\n7 S futex_wait_queue redis-server\n"), nil
	}
}

func (s *stalledTarget) State(context.Context) (*container.State, error) {
	return &container.State{Status: "running", Running: true}, nil
}

func (s *stalledTarget) CopyFileFromContainer(context.Context, string) (io.ReadCloser, error) {
	return nil, errors.New("not used")
}

func TestFalkorReadyReportsTheContainerStateOfAStalledServer(t *testing.T) {
	s := newWedgingServer(t)
	host, port, _ := net.SplitHostPort(s.addr)
	err := falkorServing{budget: 2 * time.Second, tryLimit: 200 * time.Millisecond, poll: 20 * time.Millisecond, unreachableAfter: 500 * time.Millisecond}.WaitUntilReady(context.Background(), &stalledTarget{host: host, port: port})
	if !errors.Is(err, ErrServerWedged) {
		t.Fatalf("want a stalled-server failure: %v", err)
	}
	for _, want := range []string{
		"container image: falkordb/falkordb@sha256:ad09 (image id sha256:1111)",
		"container state: status=running running=true paused=false",
		"pid=4242",
		"/proc/1/status (exit 0):", "State:\tS (sleeping)", "Threads:\t9", "VmRSS:\t12345 kB",
		"threads of pid 1 (tid state wchan comm) (exit 0):", "7 S futex_wait_queue redis-server",
		"container log (last 4096 bytes):", "Ready to accept connections tcp",
		`"CREATE INDEX FOR (n:ReadyProbe) ON (n.k)"`,
	} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the failure must carry %q:\n%v", want, err)
		}
	}
	if strings.Contains(err.Error(), "Umask") {
		t.Fatalf("only the named /proc/1/status lines are kept:\n%v", err)
	}
}

func TestFalkorReadyStillFailsInBoundedTimeWhenTheDiagnosticReadsHang(t *testing.T) {
	s := newWedgingServer(t)
	host, port, _ := net.SplitHostPort(s.addr)
	began := time.Now()
	err := falkorServing{budget: 2 * time.Second, tryLimit: 200 * time.Millisecond, poll: 20 * time.Millisecond, unreachableAfter: 500 * time.Millisecond}.WaitUntilReady(context.Background(), &stalledTarget{host: host, port: port, hangExec: true, inspectErr: errors.New("daemon busy")})
	if !errors.Is(err, ErrServerWedged) {
		t.Fatalf("want a stalled-server failure: %v", err)
	}
	for _, want := range []string{"container inspect: unavailable: daemon busy", "/proc/1/status: unavailable: context deadline exceeded", "threads of pid 1 (tid state wchan comm): unavailable"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("a failed read must be reported in place, missing %q:\n%v", want, err)
		}
	}
	if took := time.Since(began); took > 6*time.Second {
		t.Fatalf("diagnostics must be bounded per read: %s", took)
	}
}

func TestAwaitFalkorServingNamesAStalledServerAfterTheWedgeWindowInsideALongBudget(t *testing.T) {
	prev := falkorWedgeAfter
	falkorWedgeAfter = 600 * time.Millisecond
	t.Cleanup(func() { falkorWedgeAfter = prev })
	s := newWedgingServer(t)
	var pl probeLog
	began := time.Now()
	err := awaitFalkorServingInside(context.Background(), s.addr, 30*time.Second, 100*time.Millisecond, 20*time.Millisecond, 300*time.Millisecond, insideNoReply, pl.logf)
	if !errors.Is(err, ErrServerWedged) {
		t.Fatalf("a stalled server must be named once the wedge window passes: %v", err)
	}
	if took := time.Since(began); took > 10*time.Second {
		t.Fatalf("a stalled server must not hold the whole 30s budget: %s", took)
	}
	if !strings.Contains(err.Error(), "of silence inside the 30s budget") {
		t.Fatalf("the early verdict must say it came before the budget ended: %v", err)
	}
}

// CHAOS-14810: a first index command that takes longer than one try must be waited for, not cut off.
func TestAwaitFalkorServingWaitsOutASlowFirstIndexCommandInsteadOfCuttingItOff(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	var cutOff atomic.Int32
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				buf := make([]byte, 4096)
				for {
					n, err := c.Read(buf)
					if err != nil {
						cutOff.Add(1)
						return
					}
					req := strings.ToUpper(string(buf[:n]))
					switch {
					case strings.Contains(req, "PING"):
						_, _ = c.Write([]byte("+PONG\r\n"))
					case strings.Contains(req, "GRAPH.LIST"):
						_, _ = c.Write([]byte("*0\r\n"))
					case strings.Contains(req, "GRAPH.QUERY"):
						time.Sleep(250 * time.Millisecond)
						_, _ = c.Write([]byte("*1\r\n$18\r\nIndices created: 1\r\n"))
					case strings.Contains(req, "GRAPH.DELETE"):
						_, _ = c.Write([]byte("+Graph removed\r\n"))
					case strings.Contains(req, "HELLO"), strings.Contains(req, "CLIENT"):
						_, _ = c.Write([]byte("-ERR unknown command\r\n"))
					}
				}
			}()
		}
	}()
	var pl probeLog
	if err := awaitFalkorServing(context.Background(), ln.Addr().String(), 10*time.Second, 100*time.Millisecond, 20*time.Millisecond, pl.logf); err != nil {
		t.Fatalf("a first index command slower than one try must finish: %v", err)
	}
	for _, line := range pl.lines {
		if strings.Contains(line, "not serving") {
			t.Fatalf("the probe must not fail a try over a slow index command: %v", pl.lines)
		}
	}
}

// fakeCrashLog is what redis-server logs on SIGSEGV: the STACK TRACE section, then sections the failure must not
// carry (INFO and CONFIG can hold the server's environment and settings).
const fakeCrashLog = "\n1:M 04 Dec 2026 14:35:00.000 # Received SIGSEGV, killed by PID: 99\n" +
	"\n------ STACK TRACE ------\nEIP:\n/lib/libc.so.6(+0x9a1b2)[0x7f00]\n\n" +
	"38 redis-server *\n/var/lib/falkordb/bin/falkordb.so(Index_Construct+0x10)[0x7f01]\n" +
	"\n------ STACK TRACE DONE ------\n\n------ INFO OUTPUT ------\nexecutable:/usr/local/bin/redis-server\nFAKE_ENV=must-not-print\n"

func stalledWait(t *testing.T, target *stalledTarget) error {
	t.Helper()
	s := newWedgingServer(t)
	target.host, target.port, _ = net.SplitHostPort(s.addr)
	err := falkorServing{budget: 2 * time.Second, tryLimit: 200 * time.Millisecond, poll: 20 * time.Millisecond, unreachableAfter: 500 * time.Millisecond}.WaitUntilReady(context.Background(), target)
	if !errors.Is(err, ErrServerWedged) {
		t.Fatalf("want a stalled-server failure: %v", err)
	}
	return err
}

func TestFalkorReadyTakesEveryThreadStackOfAStalledServerAndOnlyThatSection(t *testing.T) {
	target := &stalledTarget{crashLog: fakeCrashLog}
	err := stalledWait(t, target)
	if got := target.killed.Load(); got != 1 {
		t.Fatalf("the stall verdict must send pid 1 exactly one SIGSEGV, got %d", got)
	}
	for _, want := range []string{
		"blocking syscall of each thread of pid 1 (tid nr args) (exit 0):", "7 202 0x55d0c0de1000",
		"crash report (STACK TRACE section, every thread):", "------ STACK TRACE ------",
		"38 redis-server *", "falkordb.so(Index_Construct+0x10)",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the stall failure must carry %q:\n%v", want, err)
		}
	}
	for _, never := range []string{"INFO OUTPUT", "FAKE_ENV", "STACK TRACE DONE"} {
		if strings.Contains(err.Error(), never) {
			t.Fatalf("only the STACK TRACE section is kept, found %q:\n%v", never, err)
		}
	}
}

func TestFalkorReadyNamesAMissingStackTraceSectionLoudly(t *testing.T) {
	target := &stalledTarget{}
	err := stalledWait(t, target)
	if target.killed.Load() != 1 || !strings.Contains(err.Error(), "crash report: no STACK TRACE section in the log") {
		t.Fatalf("a crash report that never came must be named, killed=%d:\n%v", target.killed.Load(), err)
	}
}

func TestFalkorReadyCutsALongStackTraceSection(t *testing.T) {
	target := &stalledTarget{crashLog: "\n------ STACK TRACE ------\n" + strings.Repeat("/var/lib/falkordb/bin/falkordb.so(f+0x1)[0x1]\n", 4000) + "\n------ STACK TRACE DONE ------\n"}
	err := stalledWait(t, target)
	if !strings.Contains(err.Error(), "(cut at 32768 bytes)") || len(err.Error()) > 64<<10 {
		t.Fatalf("the kept section must be cut at 32 KiB, failure is %d bytes", len(err.Error()))
	}
}

func TestFalkorReadySendsNoSignalWhenPid1IsNotRedis(t *testing.T) {
	target := &stalledTarget{pid1Name: "sh", crashLog: fakeCrashLog}
	err := stalledWait(t, target)
	if target.killed.Load() != 0 || !strings.Contains(err.Error(), `crash report: not taken: pid 1 is "sh", not redis-server`) {
		t.Fatalf("no signal unless pid 1 is redis-server, killed=%d:\n%v", target.killed.Load(), err)
	}
}

func TestDiagnoseFalkorContainerNeverSignalsTheServer(t *testing.T) {
	target := &stalledTarget{crashLog: fakeCrashLog}
	got := DiagnoseFalkorContainer(target)
	if target.killed.Load() != 0 || strings.Contains(got, "crash report") || strings.Contains(got, "blocking syscall") {
		t.Fatalf("outside the stall verdict the server is only read, killed=%d:\n%s", target.killed.Load(), got)
	}
	if !strings.Contains(got, "threads of pid 1 (tid state wchan comm) (exit 0):") {
		t.Fatalf("the read-only diagnostics must stay:\n%s", got)
	}
}
