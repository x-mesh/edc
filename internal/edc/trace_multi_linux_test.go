package edc

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestCaptureAttachmentsJoinTheProtocols(t *testing.T) {
	_, tracing := captureAttachments(&captureEventsObjects{}, "http", "redis", "dns")
	names := []string{}
	for _, hook := range tracing {
		names = append(names, hook.name)
	}
	for _, want := range []string{"fentry/tcp_sendmsg", "fexit/tcp_sendmsg", "fentry/tcp_recvmsg", "fexit/tcp_recvmsg", "fentry/__udp_enqueue_schedule_skb"} {
		if !slices.Contains(names, want) {
			t.Errorf("tracing %q has no %s", names, want)
		}
	}
	if len(names) != len(slices.Compact(slices.Sorted(slices.Values(names)))) {
		t.Errorf("tracing %q attaches a hook twice", names)
	}
}

func TestCaptureEventFilterJoinsTheProtocols(t *testing.T) {
	got := captureEventFilterFor(traceScope{protocol: "http", protocols: []string{"http", "postgres", "dns"}, tls: traceTLSAuto})
	want := captureEventFilter{dnsSent: true, tcpStatePort: 53, dnsTCP: true, httpMessages: true, tlsPlaintext: true,
		mysqlPort: 5432, mysqlResponseSize: postgresResponseCapture, mysqlTailSize: postgresTailCapture, allTCPDestroys: true}
	if got != want {
		t.Fatalf("filter = %+v, want %+v", got, want)
	}
}

// 여러 protocol을 함께 보면 BPF는 DB port 필터와 HTTP를 함께 켠다. DB가 아닌 socket에서 받은 HTTP도 놓치지 않아야
// 한다. Redis 6379를 흉내 낸 서버와 HTTP 서버에 한 번씩 요청해, 양쪽 event가 모두 나오는지 본다.
func TestTraceMultiCapturesHTTPAndRedisTogether(t *testing.T) {
	capabilities, err := effectiveCapabilities()
	if err != nil || missingCapabilities(bpfTraceCapabilities, capabilities) != "" {
		t.Skip("combined trace needs BPF and perf capabilities")
	}
	redis, err := net.Listen("tcp", "127.0.0.1:6379")
	if err != nil {
		t.Skipf("port 6379 is in use: %v", err)
	}
	defer redis.Close()
	go func() {
		for {
			conn, err := redis.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				reader := bufio.NewReader(conn)
				for {
					line, err := reader.ReadString('\n')
					if err != nil {
						return
					}
					if line == "PING\r\n" {
						_, _ = io.WriteString(conn, "+PONG\r\n")
					}
				}
			}()
		}
	}()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	defer server.Close()
	httpPort := server.Listener.Addr().(*net.TCPAddr).Port

	captureAttachedHook = func() {
		go func() {
			client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
			if response, err := client.Get(server.URL + "/multi"); err == nil {
				_, _ = io.ReadAll(response.Body)
				response.Body.Close()
			}
			conn, err := net.Dial("tcp", "127.0.0.1:6379")
			if err != nil {
				return
			}
			defer conn.Close()
			_, _ = io.WriteString(conn, "*1\r\n$4\r\nPING\r\n")
			_, _ = bufio.NewReader(conn).ReadString('\n')
		}()
	}
	t.Cleanup(func() { captureAttachedHook = nil })

	counts := map[string]int{}
	scope := traceScope{protocol: "http", protocols: []string{"http", "redis"}}
	if _, err := collectTraceEventsLive(scope, 3*time.Second, func(event captureEvent) error {
		switch traceProtocol(event) {
		case "http":
			if strings.HasSuffix(event.Source, ":"+strconv.Itoa(httpPort)) || strings.HasSuffix(event.Destination, ":"+strconv.Itoa(httpPort)) {
				counts[event.Event]++
			}
		case "redis":
			counts[event.Event]++
		}
		return nil
	}, nil); err != nil {
		t.Fatal(err)
	}
	// side를 정하지 않았으므로 client와 서버가 요청과 응답을 하나씩 본다.
	if counts[traceHTTPRequestEvent] != 2 || counts["http_2xx"] != 2 || counts[redisEventCommand] == 0 || counts[redisEventReply] == 0 {
		t.Fatalf("events = %v, want two HTTP requests and responses and a Redis command and reply", counts)
	}
}
