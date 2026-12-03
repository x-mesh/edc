package edc

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"net/url"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

// listenServe는 tailscaled가 Tailscale 주소의 포트로 받아 넘기는 곳 하나다. tailscale serve와 funnel이 만든다.
type listenServe struct {
	// Port는 tailnet 쪽 포트다. Kind는 https, http, tcp, tls(tailscaled가 TLS를 풀고 TCP로 넘김)다.
	Port int    `json:"port"`
	Kind string `json:"kind"`
	// Mount는 HTTP 처리기의 경로이고, Target은 proxy 주소, TCP 전달 주소, 파일 경로 가운데 하나다. 글자만 돌려주는 처리기는 text다.
	Mount  string `json:"mount,omitempty"`
	Target string `json:"target"`
	// Funnel이면 tailnet 밖 인터넷에서도 닿는다.
	Funnel bool `json:"funnel,omitempty"`
	// forwards는 Target이 이 호스트의 다른 소켓으로 넘기는 주소인지다. 파일과 text 처리기는 tailscaled가 직접 답한다.
	forwards bool
}

// tailscaleServeConfig는 ipn.ServeConfig에서 listen에 쓰는 필드다. TCP의 열쇠는 JSON에서 포트 숫자 문자열이다.
// Services(svc:)는 tailnet의 가상 주소로 받으므로 이 호스트 주소의 소켓과 맞출 수 없어 읽지 않는다.
type tailscaleServeConfig struct {
	TCP map[string]struct {
		HTTPS, HTTP              bool
		TCPForward, TerminateTLS string
	}
	Web map[string]struct {
		Handlers map[string]struct{ Path, Proxy, Text string }
	}
	AllowFunnel map[string]bool
	// Foreground는 --bg 없이 띄운 tailscale serve의 설정이다. 그 명령이 떠 있는 동안만 있다.
	Foreground map[string]*tailscaleServeConfig
}

// attachListenServe는 tailscaled가 있으면 serve 설정을 읽어 tailnet 쪽 소켓과 넘겨받는 소켓에 붙인다. Tailscale이 없거나
// tailscaled가 떠 있지 않으면 serve도 없으므로 아무것도 하지 않는다. 그 밖에 설정을 읽지 못하면 오류를 돌려주고 소켓은 그대로 둔다.
func attachListenServe(ctx context.Context, sockets []listenSocket) error {
	endpoint, ok, err := findTailscaleEndpoint(runtime.GOOS, "/")
	if !ok {
		return nil
	}
	if err != nil {
		return err
	}
	data, err := requestTailscaleLocalAPI(ctx, endpoint, "/localapi/v0/serve-config")
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Op == "dial" {
		return nil
	}
	if err != nil {
		return err
	}
	serves, err := parseTailscaleServe(data)
	if err != nil {
		return err
	}
	matchListenServe(sockets, serves)
	return nil
}

func parseTailscaleServe(data []byte) ([]listenServe, error) {
	var config *tailscaleServeConfig
	if err := json.Unmarshal(data, &config); err != nil {
		return nil, err
	}
	if config == nil {
		return nil, nil
	}
	configs := []*tailscaleServeConfig{config}
	for _, key := range slices.Sorted(maps.Keys(config.Foreground)) {
		if foreground := config.Foreground[key]; foreground != nil {
			configs = append(configs, foreground)
		}
	}
	var serves []listenServe
	add := func(serve listenServe) {
		// 한 포트에 SNI 이름이 여럿이면 같은 처리기가 되풀이된다. 한 이름에서라도 Funnel이면 인터넷에서 닿는다.
		index := slices.IndexFunc(serves, func(other listenServe) bool {
			other.Funnel = serve.Funnel
			return other == serve
		})
		if index < 0 {
			serves = append(serves, serve)
		} else {
			serves[index].Funnel = serves[index].Funnel || serve.Funnel
		}
	}
	for _, config := range configs {
		for _, key := range slices.Sorted(maps.Keys(config.TCP)) {
			port, err := strconv.Atoi(key)
			if err != nil || port <= 0 {
				continue
			}
			handler := config.TCP[key]
			// AllowFunnel과 Web의 열쇠는 "SNI 이름:포트"다. TCP 전달은 이름을 가리지 않으므로 그 포트의 어느 이름이든 Funnel이면 Funnel이다.
			suffix := ":" + key
			switch {
			case handler.TCPForward != "":
				funnel := false
				for hostPort, allowed := range config.AllowFunnel {
					funnel = funnel || allowed && strings.HasSuffix(hostPort, suffix)
				}
				kind := "tcp"
				if handler.TerminateTLS != "" {
					kind = "tls"
				}
				add(listenServe{Port: port, Kind: kind, Target: handler.TCPForward, Funnel: funnel, forwards: true})
			case handler.HTTPS || handler.HTTP:
				kind := "http"
				if handler.HTTPS {
					kind = "https"
				}
				for _, hostPort := range slices.Sorted(maps.Keys(config.Web)) {
					if !strings.HasSuffix(hostPort, suffix) {
						continue
					}
					handlers := config.Web[hostPort].Handlers
					for _, mount := range slices.Sorted(maps.Keys(handlers)) {
						handler := handlers[mount]
						add(listenServe{Port: port, Kind: kind, Mount: mount, Target: cmp.Or(handler.Proxy, handler.Path, "text"), Funnel: config.AllowFunnel[hostPort], forwards: handler.Proxy != ""})
					}
				}
			}
		}
	}
	return serves, nil
}

// tailscaleRanges는 Tailscale이 노드에 주는 주소 범위다. tailscaled는 serve 포트를 이 주소에서 연다.
var tailscaleRanges = []netip.Prefix{netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("fd7a:115c:a1e0::/48")}

func matchListenServe(sockets []listenSocket, serves []listenServe) {
	for index := range sockets {
		socket := &sockets[index]
		for _, serve := range serves {
			switch {
			case socket.Proto == "tcp" && socket.Port == serve.Port && listenTailscaleAddress(socket.Address):
				socket.Serve = append(socket.Serve, serve)
			case listenServeTargets(*socket, serve) && !slices.ContainsFunc(socket.ServedBy, func(other listenServe) bool { return other.Port == serve.Port }):
				socket.ServedBy = append(socket.ServedBy, serve)
			}
		}
	}
}

func listenSocketAddr(address string) (netip.Addr, bool) {
	addr, err := netip.ParseAddr(strings.Trim(address, "[]"))
	if err != nil {
		return netip.Addr{}, false
	}
	return addr.WithZone("").Unmap(), true
}

func listenTailscaleAddress(address string) bool {
	addr, ok := listenSocketAddr(address)
	return ok && slices.ContainsFunc(tailscaleRanges, func(prefix netip.Prefix) bool { return prefix.Contains(addr) })
}

// listenServeTargets는 serve가 이 소켓으로 넘기는지다. proxy는 "http://localhost:3000/", "localhost:3030", "3030"으로 적을 수
// 있고, 포트만 적으면 localhost다. TCP 전달은 "unix:/path"로 유닉스 소켓을 가리킬 수 있다.
func listenServeTargets(socket listenSocket, serve listenServe) bool {
	if !serve.forwards {
		return false
	}
	if path, ok := strings.CutPrefix(serve.Target, "unix:"); ok {
		return socket.Proto == "unix" && socket.Address == path
	}
	host, port := "localhost", serve.Target
	switch {
	case strings.Contains(serve.Target, "://"):
		parsed, err := url.Parse(serve.Target)
		if err != nil {
			return false
		}
		host, port = parsed.Hostname(), parsed.Port()
		if port == "" && strings.HasPrefix(parsed.Scheme, "https") {
			port = "443"
		} else if port == "" {
			port = "80"
		}
	case strings.Contains(serve.Target, ":"):
		var err error
		if host, port, err = net.SplitHostPort(serve.Target); err != nil {
			return false
		}
	}
	if socket.Proto != "tcp" || strconv.Itoa(socket.Port) != port {
		return false
	}
	if listenAnyAddress(socket.Address) == "*" {
		return true
	}
	address, ok := listenSocketAddr(socket.Address)
	if !ok {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return address.IsLoopback()
	}
	want, ok := listenSocketAddr(host)
	return ok && want == address
}

// listenServeLabel은 PROCESS 칸 뒤에 붙이는 serve다. tailnet 쪽 소켓은 넘기는 곳을, 넘겨받는 소켓은 tailnet 쪽 포트를 적는다.
func listenServeLabel(socket listenSocket) string {
	word := func(serves []listenServe, plain string) string {
		if slices.ContainsFunc(serves, func(serve listenServe) bool { return serve.Funnel }) {
			return "funnel"
		}
		return plain
	}
	if len(socket.Serve) > 0 {
		first := socket.Serve[0]
		target := first.Target
		if first.Mount != "" && first.Mount != "/" {
			target = first.Mount + " " + target
		}
		if hidden := len(socket.Serve) - 1; hidden > 0 {
			target += fmt.Sprintf(" +%d", hidden)
		}
		return " → " + word(socket.Serve, "serve") + " " + target
	}
	if len(socket.ServedBy) > 0 {
		ports := make([]string, 0, len(socket.ServedBy))
		for _, serve := range socket.ServedBy {
			ports = append(ports, ":"+strconv.Itoa(serve.Port))
		}
		return " ← " + word(socket.ServedBy, "tailnet") + " " + strings.Join(ports, ",")
	}
	return ""
}

// listenServeDetails는 소켓 상세 화면에 적는 serve 줄이다.
func listenServeDetails(socket listenSocket) []string {
	var lines []string
	for _, serve := range append(slices.Clone(socket.Serve), socket.ServedBy...) {
		scope := "tailnet"
		if serve.Funnel {
			scope = "funnel"
		}
		line := fmt.Sprintf(":%d %s %s", serve.Port, serve.Kind, scope)
		if serve.Mount != "" {
			line += " " + serve.Mount
		}
		lines = append(lines, T("listenbrowse.tailscale_serve", line+" → "+serve.Target))
	}
	return lines
}
