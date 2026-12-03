package edc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// checkTailscale은 tailscaled LocalAPI의 상태다. Err가 있으면 소켓은 있지만 상태를 읽지 못한 것이고, 판정하지 않는다.
type checkTailscale struct {
	Source       string
	Err          error
	BackendState string
	IPs          []string
	Health       []string
	Expired      bool
	KeyExpiry    *time.Time
	// ExitNode는 exit node를 쓰는 중인지이고, ExitOnline은 그 노드가 살아 있는지다.
	ExitNode, ExitOnline bool
}

// tailscaleEndpoint는 LocalAPI에 붙는 곳이다. macOS standalone 앱은 localhost TCP와 토큰을 쓴다.
type tailscaleEndpoint struct {
	network, address, token string
}

// LocalAPI는 Host가 이 값이나 빈 값인 요청만 받는다.
const tailscaleLocalAPIHost = "local-tailscaled.sock"

const (
	checkTailscaleTimeout     = time.Second
	checkTailscaleKeyWarn     = 7 * 24 * time.Hour
	checkTailscaleBodyLimit   = 4 << 20
	checkTailscaleHealthShown = 2
)

func readCheckTailscale(ctx context.Context, goos string) *checkTailscale {
	endpoint, ok, err := findTailscaleEndpoint(goos, "/")
	if !ok {
		return nil
	}
	status := &checkTailscale{Source: endpoint.address}
	if err != nil {
		status.Err = err
		return status
	}
	// StatusWithoutPeers와 같은 요청이다. 공식 클라이언트가 이 호출만 stable API로 둔다.
	data, err := requestTailscaleLocalAPI(ctx, endpoint, "/localapi/v0/status?peers=false")
	if err == nil {
		err = parseTailscaleStatus(data, status)
	}
	status.Err = err
	return status
}

// findTailscaleEndpoint는 tailscale CLI가 찾는 순서를 따른다. ok가 false면 Tailscale이 없는 호스트다.
// macOS App Store 앱은 lsof로 IPNExtension의 파일을 찾아야 해서 읽지 않는다.
func findTailscaleEndpoint(goos, root string) (tailscaleEndpoint, bool, error) {
	socket := "/var/run/tailscale/tailscaled.sock"
	if goos == "darwin" {
		socket = "/var/run/tailscaled.socket"
	}
	if _, err := os.Stat(filepath.Join(root, socket)); err == nil {
		return tailscaleEndpoint{network: "unix", address: filepath.Join(root, socket)}, true, nil
	}
	if goos != "darwin" {
		return tailscaleEndpoint{}, false, nil
	}
	shared := filepath.Join(root, "Library/Tailscale")
	port, err := os.Readlink(filepath.Join(shared, "ipnport"))
	if err != nil {
		return tailscaleEndpoint{}, false, nil
	}
	endpoint := tailscaleEndpoint{network: "tcp", address: net.JoinHostPort("127.0.0.1", port)}
	if _, err := strconv.Atoi(port); err != nil {
		return endpoint, true, fmt.Errorf("ipnport %q is not a port", port)
	}
	// sameuserproof 파일은 admin 그룹만 읽을 수 있다.
	token, err := os.ReadFile(filepath.Join(shared, "sameuserproof-"+port))
	if err != nil {
		return endpoint, true, err
	}
	endpoint.token = strings.TrimSpace(string(token))
	return endpoint, true, nil
}

func requestTailscaleLocalAPI(ctx context.Context, endpoint tailscaleEndpoint, path string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, checkTailscaleTimeout)
	defer cancel()
	transport := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, endpoint.network, endpoint.address)
	}}
	defer transport.CloseIdleConnections()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+tailscaleLocalAPIHost+path, nil)
	if err != nil {
		return nil, err
	}
	if endpoint.token != "" {
		request.SetBasicAuth("", endpoint.token)
	}
	response, err := (&http.Client{Transport: transport}).Do(request)
	if err != nil {
		// url.Error는 요청 URL을 앞에 붙인다. 요약 한 줄에는 접속 오류만 남긴다.
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return nil, err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, checkTailscaleBodyLimit+1))
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("LocalAPI %s: %s", response.Status, infoSingleLine(string(data[:min(len(data), 200)])))
	}
	if len(data) > checkTailscaleBodyLimit {
		return nil, fmt.Errorf("LocalAPI %s is larger than 4 MiB", path)
	}
	return data, nil
}

// parseTailscaleStatus는 ipnstate.Status에서 판정에 쓰는 필드만 읽는다. 이 JSON은 버전마다 필드가 바뀔 수 있어 없는 필드는 판정하지 않는다.
func parseTailscaleStatus(data []byte, status *checkTailscale) error {
	var raw struct {
		BackendState string
		TailscaleIPs []string
		Health       []string
		Self         *struct {
			Expired   bool
			KeyExpiry *time.Time
		}
		ExitNodeStatus *struct{ Online bool }
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	status.BackendState, status.IPs, status.Health = raw.BackendState, raw.TailscaleIPs, raw.Health
	if raw.Self != nil {
		status.Expired, status.KeyExpiry = raw.Self.Expired, raw.Self.KeyExpiry
	}
	if raw.ExitNodeStatus != nil {
		status.ExitNode, status.ExitOnline = true, raw.ExitNodeStatus.Online
	}
	return nil
}

// checkTailscaleIssues는 network 결과에 더할 Tailscale 판정이다. Stopped와 Starting은 의도한 상태이거나 잠깐 지나가는 상태라 판정하지 않는다.
// NeedsLogin과 NeedsMachineAuth에서는 Health가 같은 내용을 되풀이하므로 상태만 적는다.
func checkTailscaleIssues(status *checkTailscale, now time.Time, issues *checkIssues) bool {
	if status == nil || status.Err != nil {
		return false
	}
	before := len(issues.lines)
	switch status.BackendState {
	case "NeedsLogin", "NeedsMachineAuth":
		issues.add(StatusWarn, T("check.network.tailscale_login", status.BackendState))
	case "Running":
		// control 서버가 online 여부를 모르거나 알릴 권한이 없을 때도 Online은 false로 온다. 그래서 fail이 아니라 warn이다.
		if status.ExitNode && !status.ExitOnline {
			issues.add(StatusWarn, T("check.network.tailscale_exit_offline"))
		}
		switch {
		case status.Expired:
			issues.add(StatusWarn, T("check.network.tailscale_key_expired"))
		case status.KeyExpiry != nil && status.KeyExpiry.Sub(now) < checkTailscaleKeyWarn:
			issues.add(StatusWarn, T("check.network.tailscale_key_expiring", status.KeyExpiry.Local().Format("2006-01-02 15:04")))
		}
		if health := checkTailscaleProblems(status.Health); len(health) > 0 {
			// health 메시지는 한 문장씩 길어서 두 개만 보이고 나머지는 개수로 적는다.
			shown := make([]string, 0, checkTailscaleHealthShown)
			for _, message := range health[:min(len(health), checkTailscaleHealthShown)] {
				shown = append(shown, infoSingleLine(message))
			}
			text := strings.Join(shown, "; ")
			if hidden := len(health) - len(shown); hidden > 0 {
				text += fmt.Sprintf(" +%d", hidden)
			}
			issues.add(StatusWarn, T("check.network.tailscale_health", len(health), text))
		}
	}
	return len(issues.lines) > before
}

// checkTailscaleProblems는 Health에서 연결 문제가 아닌 메시지를 뺀다. LocalAPI의 Health는 severity 없이 문장만 주므로 문장 앞부분으로 고른다.
// 새 버전 알림(updateAvailableWarnable, SeverityLow)은 한 버전만 뒤처져도 뜨고,
// accept-routes 알림(healthmsg.WarnAcceptRoutesOff)은 subnet route를 일부러 받지 않는 서버에서 늘 뜬다.
func checkTailscaleProblems(health []string) []string {
	problems := make([]string, 0, len(health))
	for _, message := range health {
		if !strings.HasPrefix(message, "An update from version ") && !strings.HasPrefix(message, "Some peers are advertising routes but --accept-routes is false") {
			problems = append(problems, message)
		}
	}
	return problems
}

// checkTailscaleSummary는 판정이 없을 때 요약 뒤에 붙이는 상태다.
func checkTailscaleSummary(status *checkTailscale) string {
	if status == nil {
		return ""
	}
	if status.Err != nil {
		if errors.Is(status.Err, fs.ErrPermission) {
			// macOS standalone 앱에서는 port가 아니라 토큰 파일을 읽지 못한 것이다.
			path := status.Source
			var pathErr *fs.PathError
			if errors.As(status.Err, &pathErr) {
				path = pathErr.Path
			}
			return T("check.network.tailscale_unreadable", path)
		}
		return T("check.network.tailscale_unreachable", infoSingleLine(status.Err.Error()))
	}
	state := strings.TrimSpace(strings.Join(append([]string{status.BackendState}, status.IPs[:min(len(status.IPs), 1)]...), " "))
	if state == "" {
		return ""
	}
	return T("check.network.tailscale_state", state)
}
