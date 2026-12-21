package edc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"syscall"
	"time"
)

// tcpEarlyCloseWindow는 handshake 뒤에 상대가 데이터 없이 연결을 닫는지 지켜보는 시간이다. 투명 proxy, VPN, SSH
// redirector는 목적지 대신 handshake를 받고, 자기 뒤쪽 connect가 실패한 뒤에야 연결을 닫는다. 같은 LAN의 SSH
// redirector는 수 ms 안에 닫았고, 먼 jump host 뒤쪽 connect는 수백 ms가 걸릴 수 있다. 연결된 시도마다 이만큼 늘어나므로
// 그 사이에서 정했다. 이보다 늦게 닫거나 뒤쪽이 응답하지 않아 연결을 붙든 proxy는 잡지 못한다.
const tcpEarlyCloseWindow = 300 * time.Millisecond

// tcpEarlyCloseKind는 관찰 결과다. 빈 값은 상대가 연결을 유지했다는 뜻이고, fin과 rst는 상대가 그 방식으로 닫았다는 뜻이다.
// cut은 window가 끝나기 전에 ctx가 끝나 관찰을 마치지 못했다는 뜻이라, 연결이 유지됐는지 모른다.
type tcpEarlyCloseKind string

const (
	tcpEarlyCloseFIN tcpEarlyCloseKind = "fin"
	tcpEarlyCloseRST tcpEarlyCloseKind = "rst"
	tcpEarlyCloseCut tcpEarlyCloseKind = "cut"
)

// tcpEarlyClose는 handshake 뒤 첫 데이터 전의 관찰 결과와, 상대가 닫았다면 그때까지 걸린 시간이다.
type tcpEarlyClose struct {
	Kind  tcpEarlyCloseKind
	After time.Duration
}

func (early tcpEarlyClose) kept() bool { return early.Kind == "" }

func (early tcpEarlyClose) closed() bool {
	return early.Kind == tcpEarlyCloseFIN || early.Kind == tcpEarlyCloseRST
}

func (early tcpEarlyClose) cut() bool { return early.Kind == tcpEarlyCloseCut }

func (early tcpEarlyClose) afterText() string {
	if early.After < 10*time.Millisecond {
		return early.After.Round(10 * time.Microsecond).String()
	}
	return early.After.Round(time.Millisecond).String()
}

func (early tcpEarlyClose) kindText() string {
	switch early.Kind {
	case tcpEarlyCloseRST:
		return "RST"
	case tcpEarlyCloseFIN:
		return "FIN"
	default:
		return ""
	}
}

// watchTCPEarlyClose는 아무것도 보내지 않고 window 동안 한 byte를 기다린다. 보내지 않아야 상대 protocol을 건드리지 않고,
// 요청을 받고서야 닫는 정상 서비스와 섞이지 않는다. byte가 오거나 시간이 다 되면 상대가 연결을 유지한 것이다.
// ctx가 끝나 멈춘 읽기는 FIN이나 RST가 아니라 timeout을 돌려주므로, 닫힘을 먼저 보고 남은 경우만 cut으로 둔다.
func watchTCPEarlyClose(ctx context.Context, connection net.Conn, window time.Duration) tcpEarlyClose {
	started := time.Now()
	if err := connection.SetReadDeadline(started.Add(window)); err != nil {
		return tcpEarlyClose{}
	}
	stop := context.AfterFunc(ctx, func() { _ = connection.SetReadDeadline(time.Now()) })
	defer stop()
	_, err := connection.Read(make([]byte, 1))
	kind := classifyTCPEarlyClose(err, ctx.Err() != nil)
	if kind == tcpEarlyCloseFIN || kind == tcpEarlyCloseRST {
		return tcpEarlyClose{Kind: kind, After: time.Since(started)}
	}
	return tcpEarlyClose{Kind: kind}
}

// classifyTCPEarlyClose는 관찰 읽기의 결과를 판정한다. FIN과 RST는 ctx가 끝났어도 상대가 실제로 닫은 것이므로 먼저 본다.
func classifyTCPEarlyClose(err error, cancelled bool) tcpEarlyCloseKind {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, io.EOF):
		return tcpEarlyCloseFIN
	case errors.Is(err, syscall.ECONNRESET):
		return tcpEarlyCloseRST
	case cancelled:
		return tcpEarlyCloseCut
	default:
		return ""
	}
}

// withTCPEarlyClose는 tcp check 결과를 실패로 바꾼다. 연결은 됐지만 쓸 수 없는 연결이므로, port가 열렸다고 믿는 script가
// exit code로 알 수 있어야 한다.
func withTCPEarlyClose(result Result, early tcpEarlyClose) Result {
	message := T("observe.probe.tcp_closed_early", early.kindText(), early.afterText())
	result.Status = StatusFail
	result.Summary += ", " + message
	result.Error = &DiagnosticError{Kind: "closed_early", Message: message}
	result.Warnings = append(result.Warnings, T("observe.probe.tcp_closed_early_causes"))
	if result.Metrics == nil {
		result.Metrics = map[string]interface{}{}
	}
	result.Metrics["closed_early"] = string(early.Kind)
	result.Metrics["closed_after_ms"] = early.After.Milliseconds()
	return result
}

// withTCPWatchCut는 시간 제한이 관찰을 끊은 tcp check 결과를 실패로 바꾼다. proxy가 받은 handshake도 이렇게 끊기면
// 열렸다고 볼 근거가 없으므로 통과시키지 않는다.
func withTCPWatchCut(result Result) Result {
	message := T("observe.probe.tcp_watch_cut")
	result.Status = StatusFail
	result.Summary += ", " + message
	result.Error = &DiagnosticError{Kind: "timeout", Message: message}
	return result
}

// judgeTCPEarlyClose는 조기 종료 관찰 결과를 연결된 tcp check 결과에 반영한다.
func judgeTCPEarlyClose(result Result, early tcpEarlyClose) Result {
	switch {
	case result.Error != nil:
		return result
	case early.closed():
		return withTCPEarlyClose(result, early)
	case early.cut():
		return withTCPWatchCut(result)
	default:
		return result
	}
}

// probeTCPKept는 probeTCP에 조기 종료 관찰을 더한다. 연결 직후 닫힌 연결은 실패로 돌려준다. dial은 connect만 제한하고
// 관찰은 watch가 끝날 때만 끊긴다. 시도 하나의 제한이 300ms보다 짧아도 조용한 정상 서버를 열렸다고 볼 수 있어야 한다.
func probeTCPKept(dial, watch context.Context, address string) Result {
	var early tcpEarlyClose
	result := probeTCPInspect(dial, address, func(connection net.Conn, _ time.Duration) {
		early = watchTCPEarlyClose(watch, connection, tcpEarlyCloseWindow)
	})
	return judgeTCPEarlyClose(result, early)
}

func tcpEarlyCloseCounts(fin, rst int) string {
	switch {
	case fin > 0 && rst > 0:
		return fmt.Sprintf("FIN ×%d, RST ×%d", fin, rst)
	case rst > 0:
		return fmt.Sprintf("RST ×%d", rst)
	default:
		return fmt.Sprintf("FIN ×%d", fin)
	}
}
