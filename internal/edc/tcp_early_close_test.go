package edc

import (
	"context"
	"encoding/json"
	"net"
	"strings"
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
		kind  string
	}{
		{"FIN before any data", closeAtOnce, tcpEarlyCloseFIN},
		{"RST before any data", resetAtOnce, tcpEarlyCloseRST},
		{"silent server keeps the connection", stayQuiet, ""},
		{"server that speaks first", sendBanner, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			address := earlyCloseServer(t, row.serve)
			connection, err := net.Dial("tcp", address)
			if err != nil {
				t.Fatal(err)
			}
			defer connection.Close()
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
	if early := watchTCPEarlyClose(ctx, connection, time.Minute); early.closed() {
		t.Fatalf("early = %+v, want none", early)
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
	if closed.Metrics["closed_early"] != tcpEarlyCloseFIN || len(closed.Warnings) == 0 {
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
