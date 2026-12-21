package edc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// earlyCloseServer는 연결을 받을 때마다 serve를 부르는 loopback listener다.
func earlyCloseServer(t *testing.T, serve func(*net.TCPConn)) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			go serve(connection.(*net.TCPConn))
		}
	}()
	return listener.Addr().String()
}

func closeAtOnce(connection *net.TCPConn) { connection.Close() }

func resetAtOnce(connection *net.TCPConn) {
	_ = connection.SetLinger(0)
	connection.Close()
}

// closeAfter는 delay 뒤에 데이터 없이 닫는다. 시간 제한보다 늦게 오는 FIN을 흉내 낸다.
func closeAfter(delay time.Duration) func(*net.TCPConn) {
	return func(connection *net.TCPConn) {
		time.Sleep(delay)
		connection.Close()
	}
}

func stayQuiet(connection *net.TCPConn) {
	defer connection.Close()
	_, _ = connection.Read(make([]byte, 1))
}

func sendBanner(connection *net.TCPConn) {
	defer connection.Close()
	_, _ = connection.Write([]byte("SSH-2.0-test\r\n"))
	_, _ = connection.Read(make([]byte, 1))
}

func TestWatchTCPEarlyCloseTellsAClosedConnectionFromALiveOne(t *testing.T) {
	for _, row := range []struct {
		name  string
		serve func(*net.TCPConn)
		kind  tcpEarlyCloseKind
	}{
		{"FIN before any data", closeAtOnce, tcpEarlyCloseFIN},
		{"RST before any data", resetAtOnce, tcpEarlyCloseRST},
		{"silent server keeps the connection", stayQuiet, ""},
		{"server that speaks first", sendBanner, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			// 서버는 client의 connect가 끝난 뒤에 닫는다. 바로 보낸 RST가 connect보다 먼저 닿으면 Linux에서 Dial이 실패한다.
			dialed := make(chan struct{})
			var once sync.Once
			release := func() { once.Do(func() { close(dialed) }) }
			defer release()
			address := earlyCloseServer(t, func(connection *net.TCPConn) {
				<-dialed
				row.serve(connection)
			})
			connection, err := net.Dial("tcp", address)
			if err != nil {
				t.Fatal(err)
			}
			defer connection.Close()
			release()
			early := watchTCPEarlyClose(context.Background(), connection, tcpEarlyCloseWindow)
			if early.Kind != row.kind {
				t.Fatalf("kind = %q, want %q", early.Kind, row.kind)
			}
			if early.closed() && early.After >= tcpEarlyCloseWindow {
				t.Fatalf("after = %s, want less than the window", early.After)
			}
		})
	}
}

// Ctrl-C로 멈춘 관찰은 상대가 닫은 것이 아니므로 조기 종료로 세지 않는다.
func TestWatchTCPEarlyCloseIgnoresACancelledWatch(t *testing.T) {
	address := earlyCloseServer(t, stayQuiet)
	connection, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(20*time.Millisecond, cancel)
	started := time.Now()
	if early := watchTCPEarlyClose(ctx, connection, time.Minute); !early.cut() {
		t.Fatalf("early = %+v, want a cut watch", early)
	}
	if waited := time.Since(started); waited > 5*time.Second {
		t.Fatalf("the watch waited %s after the cancel", waited)
	}
}

func TestTCPCheckFailsAConnectionClosedBeforeAnyData(t *testing.T) {
	closed := checkTCPWithProtocol(context.Background(), earlyCloseServer(t, closeAtOnce), identifyFlag{}, debugFlag{}, false)
	if closed.Status != StatusFail || closed.Error == nil || closed.Error.Kind != "closed_early" {
		t.Fatalf("closed result = %+v", closed)
	}
	if closed.Metrics["closed_early"] != string(tcpEarlyCloseFIN) || len(closed.Warnings) == 0 {
		t.Fatalf("closed metrics = %v, warnings = %v", closed.Metrics, closed.Warnings)
	}
	live := checkTCPWithProtocol(context.Background(), earlyCloseServer(t, stayQuiet), identifyFlag{}, debugFlag{}, false)
	if live.Status == StatusFail || live.Error != nil {
		t.Fatalf("live result = %+v", live)
	}
	if _, ok := live.Metrics["closed_early"]; ok {
		t.Fatalf("live metrics = %v, want no closed_early", live.Metrics)
	}
}

func TestDiagnoseTCPJudgesConnectionsClosedBeforeAnyData(t *testing.T) {
	address := earlyCloseServer(t, closeAtOnce)
	host, port, _ := net.SplitHostPort(address)
	target := diagnoseTarget{input: address, host: host, port: port, address: address}
	options := tcpDiagnoseOptions{common: commonOptions{timeout: time.Second}, count: 2}
	var rows []Result
	result := diagnoseTCP(context.Background(), target, options, func(row Result) { rows = append(rows, row) })
	if result.Status != StatusFail || result.Metrics["verdict"] != diagnoseVerdictClosedEarly {
		t.Fatalf("result = %s %v: %s", result.Status, result.Metrics["verdict"], result.Summary)
	}
	if !strings.Contains(result.Next, "edc listen --tcp") {
		t.Fatalf("next = %q", result.Next)
	}
	attemptRows := 0
	for _, row := range rows {
		if strings.HasPrefix(row.Probe, "attempt") {
			attemptRows++
			if row.Status != StatusWarn {
				t.Fatalf("attempt row = %s %s", row.Status, row.Summary)
			}
		}
	}
	if attemptRows != options.count {
		t.Fatalf("attempt rows = %d, want %d", attemptRows, options.count)
	}
	encoded, err := json.Marshal(result.Metrics)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"closed_early":"fin"`, `"closed_after_ms"`, `"closed_early":2`} {
		if !strings.Contains(string(encoded), key) {
			t.Fatalf("metrics JSON lacks %s: %s", key, encoded)
		}
	}
}

// 일부만 닫힌 실행의 문장은 연결된 수가 아니라 닫힌 수를 센다.
func TestDiagnoseClosedEarlyMessageCountsTheClosedAttempts(t *testing.T) {
	kept := diagnoseTestAttempt(1, diagnoseOutcomeConnected, 40001)
	closed := kept
	closed.EarlyClose = tcpEarlyClose{Kind: tcpEarlyCloseRST, After: 12 * time.Millisecond}
	facts := diagnoseFacts{attempts: []diagnoseAttempt{kept, kept, closed}}
	code, status := diagnoseVerdict(facts)
	if code != diagnoseVerdictClosedEarly || status != StatusWarn {
		t.Fatalf("verdict = %s %s", code, status)
	}
	message := diagnoseVerdictMessage(code, facts, facts.totals())
	for _, want := range []string{"closed 1 of 3", "RST ×1", "12ms"} {
		if !strings.Contains(message, want) {
			t.Fatalf("message lacks %q: %s", want, message)
		}
	}
}

// -w는 proxy가 대신 받은 handshake에서 멈추지 않고, 연결이 유지될 때까지 기다린다.
func TestWaitTCPKeepsWaitingWhileConnectionsCloseAtOnce(t *testing.T) {
	address := earlyCloseServer(t, closeAtOnce)
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	attempts := 0
	result := waitTCP(ctx, address, time.Second, 100*time.Millisecond, func(int, Result) { attempts++ })
	if result.Status != StatusFail || result.Error == nil || result.Error.Kind != "closed_early" {
		t.Fatalf("result = %s %+v", result.Status, result.Error)
	}
	if attempts < 2 {
		t.Fatalf("attempts = %d, want the wait to go on", attempts)
	}
}

// 시간 제한이 관찰을 끊으면 연결이 유지됐는지 모르므로 통과시키지 않는다.
func TestTCPCheckWatchesPastTheTimeLimit(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	quiet := checkTCPWithProtocol(ctx, earlyCloseServer(t, stayQuiet), identifyFlag{}, debugFlag{}, false)
	if quiet.Status == StatusFail {
		t.Fatalf("silent server = %s %+v, want it kept", quiet.Status, quiet.Error)
	}
	late, cancelLate := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancelLate()
	closed := checkTCPWithProtocol(late, earlyCloseServer(t, closeAfter(150*time.Millisecond)), identifyFlag{}, debugFlag{}, false)
	if closed.Error == nil || closed.Error.Kind != "closed_early" {
		t.Fatalf("a FIN after the time limit = %s %+v, want closed_early", closed.Status, closed.Error)
	}
}

// -w의 시도 제한은 connect만 제한한다. 그보다 긴 관찰을 마친 조용한 서버는 연결된 것이다.
func TestWaitTCPWatchesPastTheAttemptLimit(t *testing.T) {
	address := earlyCloseServer(t, stayQuiet)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	result := waitTCP(ctx, address, 100*time.Millisecond, 50*time.Millisecond, func(int, Result) {})
	if result.Status == StatusFail {
		t.Fatalf("result = %s %+v, want connected", result.Status, result.Error)
	}
}

// 시도 제한이 지난 뒤 관찰 창 안에 온 FIN도 준비되지 않은 연결이다.
func TestWaitTCPCatchesACloseAfterTheAttemptLimit(t *testing.T) {
	address := earlyCloseServer(t, closeAfter(150*time.Millisecond))
	ctx, cancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
	defer cancel()
	result := waitTCP(ctx, address, 50*time.Millisecond, 50*time.Millisecond, func(int, Result) {})
	if result.Status != StatusFail || result.Error == nil || result.Error.Kind != "closed_early" {
		t.Fatalf("result = %s %+v, want closed_early", result.Status, result.Error)
	}
}

// FIN과 RST는 ctx가 끝난 뒤에 읽혀도 닫힘이다. 닫힘 없이 끊긴 읽기만 cut이다.
func TestClassifyTCPEarlyClosePrefersACloseOverACancel(t *testing.T) {
	reset := &net.OpError{Op: "read", Net: "tcp", Err: os.NewSyscallError("read", syscall.ECONNRESET)}
	timeout := fmt.Errorf("read: %w", os.ErrDeadlineExceeded)
	for _, row := range []struct {
		err       error
		cancelled bool
		want      tcpEarlyCloseKind
	}{
		{io.EOF, true, tcpEarlyCloseFIN},
		{reset, true, tcpEarlyCloseRST},
		{timeout, true, tcpEarlyCloseCut},
		{timeout, false, ""},
		{nil, true, ""},
		{errors.New("other"), false, ""},
	} {
		if got := classifyTCPEarlyClose(row.err, row.cancelled); got != row.want {
			t.Errorf("classify(%v, %v) = %q, want %q", row.err, row.cancelled, got, row.want)
		}
	}
}

// -w 전체 제한이 관찰을 끊으면 연결로 치지 않는다.
func TestWaitTCPDoesNotStopOnAWatchCutByTheLimit(t *testing.T) {
	address := earlyCloseServer(t, stayQuiet)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	result := waitTCP(ctx, address, time.Second, 50*time.Millisecond, func(int, Result) {})
	if result.Status != StatusFail {
		t.Fatalf("result = %s, want a failure when the limit cuts the watch", result.Status)
	}
}

func TestTCPEarlyCloseKindText(t *testing.T) {
	for kind, want := range map[tcpEarlyCloseKind]string{tcpEarlyCloseFIN: "FIN", tcpEarlyCloseRST: "RST", tcpEarlyCloseCut: "", "": ""} {
		if got := (tcpEarlyClose{Kind: kind}).kindText(); got != want {
			t.Errorf("kindText(%q) = %q, want %q", kind, got, want)
		}
	}
}

// cut은 닫힘이 아니므로 조기 종료로 세지 않고, 유지로도 보지 않는다.
func TestTCPEarlyCloseStatesDoNotOverlap(t *testing.T) {
	for _, row := range []struct {
		kind                tcpEarlyCloseKind
		kept, closed, isCut bool
	}{
		{"", true, false, false},
		{tcpEarlyCloseFIN, false, true, false},
		{tcpEarlyCloseRST, false, true, false},
		{tcpEarlyCloseCut, false, false, true},
	} {
		early := tcpEarlyClose{Kind: row.kind}
		if early.kept() != row.kept || early.closed() != row.closed || early.cut() != row.isCut {
			t.Errorf("%q: kept=%v closed=%v cut=%v", row.kind, early.kept(), early.closed(), early.cut())
		}
	}
	attempt := diagnoseTestAttempt(1, diagnoseOutcomeConnected, 40001)
	attempt.EarlyClose = tcpEarlyClose{Kind: tcpEarlyCloseCut}
	if totals := (diagnoseFacts{attempts: []diagnoseAttempt{attempt}}).totals(); totals.closedEarly() != 0 {
		t.Fatalf("a cut watch counted as closed early: %+v", totals)
	}
}
