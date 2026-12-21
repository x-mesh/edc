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

const (
	tcpEarlyCloseFIN = "fin"
	tcpEarlyCloseRST = "rst"
)

// tcpEarlyClose는 handshake 뒤 첫 데이터 전에 상대가 연결을 닫은 방식과 그때까지 걸린 시간이다. Kind가 비면 닫지 않았다.
type tcpEarlyClose struct {
	Kind  string
	After time.Duration
}

func (early tcpEarlyClose) closed() bool { return early.Kind != "" }

func (early tcpEarlyClose) afterText() string {
	if early.After < 10*time.Millisecond {
		return early.After.Round(10 * time.Microsecond).String()
	}
	return early.After.Round(time.Millisecond).String()
}

func (early tcpEarlyClose) kindText() string {
	if early.Kind == tcpEarlyCloseRST {
		return "RST"
	}
	return "FIN"
}

// watchTCPEarlyClose는 아무것도 보내지 않고 window 동안 한 byte를 기다린다. 보내지 않아야 상대 protocol을 건드리지 않고,
// 요청을 받고서야 닫는 정상 서비스와 섞이지 않는다. byte가 오거나 시간이 다 되면 상대가 연결을 유지한 것이다.
// ctx가 끝나 멈춘 읽기는 판단하지 않는다.
func watchTCPEarlyClose(ctx context.Context, connection net.Conn, window time.Duration) tcpEarlyClose {
	started := time.Now()
	if err := connection.SetReadDeadline(started.Add(window)); err != nil {
		return tcpEarlyClose{}
	}
	stop := context.AfterFunc(ctx, func() { _ = connection.SetReadDeadline(time.Now()) })
	defer stop()
	_, err := connection.Read(make([]byte, 1))
	switch {
	case err == nil || ctx.Err() != nil:
		return tcpEarlyClose{}
	case errors.Is(err, io.EOF):
		return tcpEarlyClose{Kind: tcpEarlyCloseFIN, After: time.Since(started)}
	case errors.Is(err, syscall.ECONNRESET):
		return tcpEarlyClose{Kind: tcpEarlyCloseRST, After: time.Since(started)}
	default:
		return tcpEarlyClose{}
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
	result.Metrics["closed_early"] = early.Kind
	result.Metrics["closed_after_ms"] = early.After.Milliseconds()
	return result
}

// probeTCPKept는 probeTCP에 조기 종료 관찰을 더한다. 연결 직후 닫힌 연결은 실패로 돌려준다.
func probeTCPKept(ctx context.Context, address string) Result {
	var early tcpEarlyClose
	result := probeTCPInspect(ctx, address, func(connection net.Conn, _ time.Duration) {
		early = watchTCPEarlyClose(ctx, connection, tcpEarlyCloseWindow)
	})
	if result.Error == nil && early.closed() {
		result = withTCPEarlyClose(result, early)
	}
	return result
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
