package edc

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	tea "charm.land/bubbletea/v2"
)

const (
	topGroupMinTimeout   = 3 * time.Second
	topGroupLineLimit    = 1 << 20
	topGroupRetryMin     = time.Second
	topGroupRetryMax     = 30 * time.Second
	topGroupParallel     = 32
	topGroupDialTimeout  = 5 * time.Second
	topGroupIdleMin      = 15 * time.Second
	topGroupIdleCount    = 3
	topGroupStateOK      = "ok"
	topGroupStateDown    = "unreachable"
	topGroupStateAuth    = "unauthorized"
	topGroupStateNotUp   = "not_ready"
	topGroupStateSchema  = "schema_mismatch"
	topGroupStateInvalid = "invalid"
)

type topGroupOptions struct {
	group, inventoryPath, tokenFile, caFile string
	port                                    int
	interval                                time.Duration
	count                                   int
	json                                    bool
	jsonPath                                string
	top                                     int
	rank                                    topView
	noHeader                                bool
	interactive                             bool
	version                                 string
	// history는 --since, --from, --to로 serve가 기록한 구간을 읽는다는 뜻이다.
	history  bool
	from, to time.Time
	limit    int
	// step이 0보다 크면 serve가 이 길이의 구간마다 묶은 평균과 최대를 읽는다.
	step time.Duration
	// local은 serve 없이 이 머신을 프로세스 안에서 측정한 행을 더한다. group이 비어 있으면 이 행만 보인다.
	local bool
	// localHistory는 --local 기록 DB의 후보다. nil이면 topGroupLocalHistoryPaths를 쓴다. 시험이 바꾼다.
	localHistory []string
	// endpoint는 호스트의 주소를 scheme://host:port로 만든다. 시험이 httptest 서버로 바꾼다.
	endpoint func(host remoteHost, secure bool, port int) string
	stdout   io.Writer
	stderr   io.Writer
}

// topGroupResult는 호스트 하나의 상태다. Sample은 상태가 ok일 때만 있다.
type topGroupResult struct {
	Host    string          `json:"host"`
	State   string          `json:"state"`
	Detail  string          `json:"detail,omitempty"`
	Sample  *topServeSample `json:"sample,omitempty"`
	metrics topGroupMetrics
}

// topGroupMetrics는 표에 쓰는 지표다. 없거나 null인 값은 nil이라 표에 "-"로 나온다.
type topGroupMetrics struct {
	CPUUser   *float64      `json:"cpu_user_pct"`
	CPUSystem *float64      `json:"cpu_system_pct"`
	Memory    *float64      `json:"memory_pct"`
	Load      *float64      `json:"load1"`
	DiskRead  *float64      `json:"disk_read_bytes_per_s"`
	DiskWrite *float64      `json:"disk_write_bytes_per_s"`
	NetIn     *float64      `json:"net_in_bytes_per_s"`
	NetOut    *float64      `json:"net_out_bytes_per_s"`
	DiskSpace *topDiskSpace `json:"disk_space"`
}

func (metrics topGroupMetrics) cpu() *float64 {
	if metrics.CPUUser == nil || metrics.CPUSystem == nil {
		return nil
	}
	total := *metrics.CPUUser + *metrics.CPUSystem
	return &total
}

type topGroupTarget struct {
	name     string
	endpoint string
}

type topGroupClient struct {
	http  *http.Client
	token string
	// streamQuery는 /v1/stream 뒤에 붙는다. 대화형 화면이 상세 보기의 process 목록을 받으려고 쓴다.
	streamQuery string
}

// topGroupEndpoint는 Target의 마지막 "@" 뒤를 호스트로 쓴다. CA 파일을 줄 때만 https다.
func topGroupEndpoint(host remoteHost, secure bool, port int) string {
	address := host.Target
	if address == "" {
		address = host.Name
	}
	if at := strings.LastIndex(address, "@"); at >= 0 {
		address = address[at+1:]
	}
	scheme := "http"
	if secure {
		scheme = "https"
	}
	return scheme + "://" + net.JoinHostPort(address, strconv.Itoa(port))
}

func newTopGroupClient(caFile, token string) (topGroupClient, error) {
	// 환경의 proxy를 거치지 않는다. token이 호스트가 아닌 곳으로 새지 않게 한다.
	transport := &http.Transport{
		DialContext:         (&net.Dialer{Timeout: topGroupDialTimeout}).DialContext,
		TLSHandshakeTimeout: topGroupDialTimeout,
	}
	if caFile != "" {
		data, err := os.ReadFile(caFile)
		if err != nil {
			return topGroupClient{}, errors.New(T("topgroup.error.ca_read", caFile, err))
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(data) {
			return topGroupClient{}, errors.New(T("topgroup.error.ca_empty", caFile))
		}
		transport.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	}
	client := &http.Client{
		Transport: transport,
		// 다른 주소로 넘어가면 Authorization 헤더가 따라가므로 따르지 않는다.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return topGroupClient{http: client, token: token}, nil
}

func (client topGroupClient) get(ctx context.Context, address, accept string) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+client.token)
	request.Header.Set("Accept", accept)
	return client.http.Do(request)
}

func topGroupDownDetail(err error) string {
	var timeout net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &timeout) && timeout.Timeout()) {
		return T("topgroup.detail.timeout")
	}
	var wrapped *url.Error
	if errors.As(err, &wrapped) {
		err = wrapped.Err
	}
	return err.Error()
}

func topGroupStatusResult(name string, status int) topGroupResult {
	switch status {
	case http.StatusUnauthorized:
		return topGroupResult{Host: name, State: topGroupStateAuth}
	case http.StatusServiceUnavailable:
		return topGroupResult{Host: name, State: topGroupStateNotUp}
	}
	return topGroupResult{Host: name, State: topGroupStateInvalid, Detail: T("topgroup.detail.status", status)}
}

// topGroupDecode는 응답 본문 하나를 호스트의 상태로 바꾼다.
func topGroupDecode(name string, body []byte) topGroupResult {
	var probe struct {
		SchemaVersion int `json:"schema_version"`
	}
	if json.Unmarshal(body, &probe) != nil {
		return topGroupResult{Host: name, State: topGroupStateInvalid, Detail: T("topgroup.detail.decode")}
	}
	if probe.SchemaVersion != topServeSchemaVersion {
		return topGroupResult{Host: name, State: topGroupStateSchema, Detail: T("topgroup.detail.schema", probe.SchemaVersion, topServeSchemaVersion)}
	}
	var sample topServeSample
	var metrics topGroupMetrics
	if json.Unmarshal(body, &sample) != nil || json.Unmarshal(body, &metrics) != nil || sample.Time.IsZero() {
		return topGroupResult{Host: name, State: topGroupStateInvalid, Detail: T("topgroup.detail.decode")}
	}
	result := topGroupResult{Host: name, State: topGroupStateOK, Sample: &sample, metrics: metrics}
	if metrics.DiskSpace != nil && len(metrics.DiskSpace.Stalled) > 0 {
		result.Detail = T("topgroup.detail.disk_stalled", strings.Join(metrics.DiskSpace.Stalled, ", "))
	}
	return result
}

func topGroupSortName(rank topView) string {
	if rank == topViewMemory {
		return "mem"
	}
	return "cpu"
}

// fetch는 GET /v1/sample로 호스트 하나를 한 번 묻는다. 어느 실패도 다른 전송으로 넘어가지 않는다.
func (client topGroupClient) fetch(ctx context.Context, target topGroupTarget, timeout time.Duration, top int, rank topView) topGroupResult {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	address := target.endpoint + topServeSamplePath
	if top > 0 {
		address += "?" + url.Values{"top": {strconv.Itoa(top)}, "sort": {topGroupSortName(rank)}}.Encode()
	}
	response, err := client.get(ctx, address, "application/json")
	if err != nil {
		return topGroupResult{Host: target.name, State: topGroupStateDown, Detail: topGroupDownDetail(err)}
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return topGroupStatusResult(target.name, response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, topServeBodyLimit+1))
	if err != nil {
		return topGroupResult{Host: target.name, State: topGroupStateDown, Detail: topGroupDownDetail(err)}
	}
	if len(body) > topServeBodyLimit {
		return topGroupResult{Host: target.name, State: topGroupStateInvalid, Detail: T("topgroup.detail.too_large", topServeBodyLimit)}
	}
	return topGroupDecode(target.name, body)
}

func (client topGroupClient) fetchAll(ctx context.Context, targets []topGroupTarget, timeout time.Duration, top int, rank topView) []topGroupResult {
	results := make([]topGroupResult, len(targets))
	slots := make(chan struct{}, topGroupParallel)
	var group sync.WaitGroup
	for index, target := range targets {
		group.Add(1)
		slots <- struct{}{}
		go func() {
			defer group.Done()
			defer func() { <-slots }()
			results[index] = client.fetch(ctx, target, timeout, top, rank)
		}()
	}
	group.Wait()
	return results
}

// readTopGroupStream은 SSE 줄을 읽어 sample 이벤트마다 emit을 부른다. 한 줄이나 한 이벤트의 data가 topGroupLineLimit을 넘으면 오류로 끝난다.
func readTopGroupStream(reader io.Reader, emit func(data []byte)) error {
	lines := bufio.NewScanner(reader)
	lines.Buffer(make([]byte, 0, 64<<10), topGroupLineLimit)
	var event string
	var data []byte
	var hasData bool
	for lines.Scan() {
		line := lines.Text()
		switch {
		case line == "":
			if event == topServeEvent && hasData {
				emit(data)
			}
			event, data, hasData = "", nil, false
		case strings.HasPrefix(line, ":"):
		default:
			field, value, _ := strings.Cut(line, ":")
			value = strings.TrimPrefix(value, " ")
			switch field {
			case "event":
				event = value
			case "data":
				if len(data)+len(value) >= topGroupLineLimit {
					return fmt.Errorf("%s", T("topgroup.detail.too_large", topGroupLineLimit))
				}
				if hasData {
					data = append(data, '\n')
				}
				data, hasData = append(data, value...), true
			}
		}
	}
	return lines.Err()
}

// topGroupRetryDelay는 재연결 전 기다리는 시간이다. 1초에서 두 배씩 30초까지 늘고, sample을 받으면 1초로 돌아간다.
func topGroupRetryDelay(previous time.Duration, received bool) time.Duration {
	if received || previous < topGroupRetryMin {
		return topGroupRetryMin
	}
	return min(previous*2, topGroupRetryMax)
}

// follow는 호스트 하나의 /v1/stream을 끊기면 다시 열며 따라간다. ctx가 끝나면 돌아온다.
func (client topGroupClient) follow(ctx context.Context, index int, target topGroupTarget, idle time.Duration, send func(tea.Msg)) {
	var delay time.Duration
	for ctx.Err() == nil {
		received := client.streamOnce(ctx, index, target, idle, send)
		delay = topGroupRetryDelay(delay, received)
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// topGroupIdleLimit은 sample 없이 기다리는 상한이다. 절전이나 끊긴 망에서는 연결이 반쯤 열린 채 읽기가 끝나지 않는다.
func topGroupIdleLimit(interval time.Duration) time.Duration {
	limit := topGroupIdleCount * interval
	if limit < topGroupIdleMin {
		limit = topGroupIdleMin
	}
	return limit
}

// streamOnce는 stream 하나를 끝까지 읽는다. idle 동안 sample 이벤트가 없으면 이 요청만 닫고 unreachable로 알린다.
func (client topGroupClient) streamOnce(parent context.Context, index int, target topGroupTarget, idle time.Duration, send func(tea.Msg)) (received bool) {
	report := func(result topGroupResult) { send(topGroupResultMsg{index: index, result: result, at: time.Now()}) }
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	var idled atomic.Bool
	timer := time.AfterFunc(idle, func() {
		idled.Store(true)
		cancel()
	})
	defer timer.Stop()
	idleResult := topGroupResult{Host: target.name, State: topGroupStateDown, Detail: T("topgroup.detail.idle", idle)}
	response, err := client.get(ctx, target.endpoint+topServeStreamPath+client.streamQuery, "text/event-stream")
	if err != nil {
		if idled.Load() && parent.Err() == nil {
			report(idleResult)
		} else if ctx.Err() == nil {
			report(topGroupResult{Host: target.name, State: topGroupStateDown, Detail: topGroupDownDetail(err)})
		}
		return false
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		report(topGroupStatusResult(target.name, response.StatusCode))
		return false
	}
	err = readTopGroupStream(response.Body, func(data []byte) {
		received = true
		timer.Reset(idle)
		report(topGroupDecode(target.name, data))
	})
	if idled.Load() && parent.Err() == nil {
		report(idleResult)
		return received
	}
	if ctx.Err() != nil {
		return received
	}
	detail := T("topgroup.detail.stream_ended")
	if err != nil {
		detail = topGroupDownDetail(err)
	}
	report(topGroupResult{Host: target.name, State: topGroupStateDown, Detail: detail})
	return received
}

func runTopGroup(options topGroupOptions) int {
	stdout, stderr := options.stdout, options.stderr
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	options.stderr = stderr
	if options.interactive && (options.json || options.count != 0 || !isTerminal(os.Stdin) || !isTerminal(os.Stdout) || os.Getenv("TERM") == "dumb") {
		fmt.Fprintln(stderr, T("topnav.invalid"))
		return 2
	}
	var hosts []remoteHost
	if options.group != "" {
		var ok, local bool
		if hosts, local, ok = topGroupHosts(options, stderr); !ok {
			return 2
		}
		options.local = options.local || local
	}
	var token string
	var err error
	if options.group != "" {
		tokenFile := options.tokenFile
		if tokenFile == "" {
			tokenFile = topServeTokenPath()
		}
		if token, err = readTopServeToken(tokenFile); err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
	} else if token, err = newTopGroupLocalToken(); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	client, err := newTopGroupClient(options.caFile, token)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	endpoint := options.endpoint
	if endpoint == nil {
		endpoint = topGroupEndpoint
	}
	targets := make([]topGroupTarget, len(hosts))
	for index, host := range hosts {
		targets[index] = topGroupTarget{name: host.Name, endpoint: endpoint(host, options.caFile != "", options.port)}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	live := !options.history && !options.json && options.count == 0 && (liveTerminal() || options.interactive)
	if options.local {
		historyPaths := options.localHistory
		if historyPaths == nil {
			historyPaths = topGroupLocalHistoryPaths()
		}
		local, err := startTopGroupLocal(ctx, token, options.interval, options.history, historyPaths, stderr)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		defer local.stop()
		targets = append(targets, local.target)
		if options.group == "" {
			options.group = topGroupLocalName
		}
		if !options.history && !live {
			local.waitReady(ctx, 3*options.interval+3*time.Second)
		}
	}
	run := runTopGroupRounds
	if options.history {
		run = runTopGroupHistory
	}
	if live {
		return runTopGroupLive(ctx, options, client, targets)
	}
	if options.json && options.jsonPath != "-" {
		file, err := os.OpenFile(options.jsonPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		code := run(ctx, options, client, targets, file)
		if err := file.Close(); err != nil && code == 0 {
			fmt.Fprintln(stderr, T("topgroup.error.write", err))
			return 1
		}
		return code
	}
	return run(ctx, options, client, targets, stdout)
}

// topGroupHosts는 inventory에서 group의 호스트와 group_options의 local을 읽는다. 실패하면 이유를 쓰고 ok가 false다.
func topGroupHosts(options topGroupOptions, stderr io.Writer) (hosts []remoteHost, local, ok bool) {
	inventoryPath := options.inventoryPath
	if inventoryPath == "" {
		cwd, err := os.Getwd()
		if err != nil {
			fmt.Fprintln(stderr, err)
			return nil, false, false
		}
		configDir := remoteConfigDir()
		path, found := discoverRemoteInventory(cwd, configDir)
		if !found {
			fmt.Fprintln(stderr, remoteInventoryNotFound(cwd, configDir))
			return nil, false, false
		}
		inventoryPath = path
	}
	inventory, err := loadRemoteInventory(inventoryPath)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return nil, false, false
	}
	hosts, err = hostsForRemoteGroup(inventory, options.group)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return nil, false, false
	}
	if len(hosts) == 0 {
		fmt.Fprintln(stderr, T("topgroup.error.no_hosts", options.group))
		return nil, false, false
	}
	return hosts, inventory.Options[options.group].Local, true
}

// runTopGroupRounds는 주기마다 모든 호스트에 한 번씩 묻고 표나 JSON 줄로 쓴다. 마지막 주기에서 모두 ok면 0이고, 결과를 쓰지 못하면 1이다.
func runTopGroupRounds(ctx context.Context, options topGroupOptions, client topGroupClient, targets []topGroupTarget, writer io.Writer) int {
	timeout := options.interval
	if timeout < topGroupMinTimeout {
		timeout = topGroupMinTimeout
	}
	encoder := json.NewEncoder(writer)
	var results []topGroupResult
	for round := 0; options.count == 0 || round < options.count; round++ {
		started := time.Now()
		results = client.fetchAll(ctx, targets, timeout, options.top, options.rank)
		if ctx.Err() != nil {
			return 0
		}
		var err error
		if options.json {
			for _, result := range results {
				if err = encoder.Encode(result); err != nil {
					break
				}
			}
		} else {
			err = writeTopGroupTable(writer, results, !options.noHeader)
		}
		if err != nil {
			fmt.Fprintln(options.stderr, T("topgroup.error.write", err))
			return 1
		}
		if options.count != 0 && round+1 == options.count {
			break
		}
		wait := time.NewTimer(options.interval - time.Since(started))
		select {
		case <-ctx.Done():
			wait.Stop()
			return 0
		case <-wait.C:
		}
	}
	for _, result := range results {
		if result.State != topGroupStateOK {
			return 1
		}
	}
	return 0
}

func topGroupCell(value *float64, format string) string {
	if value == nil {
		return "-"
	}
	return fmt.Sprintf(format, *value)
}

func topGroupPair(first, second *float64) string {
	if first == nil || second == nil {
		return "-"
	}
	return formatRate(*first) + "/" + formatRate(*second)
}

// topGroupDiskSpaceCell은 남은 용량과 남은 비율이다. 다른 칸처럼 공백 없는 한 낱말로 써서 표를 낱말로 나눠 읽을 수 있다.
// 마운트는 길이가 정해지지 않아 칸을 따로 둔다. 이전 serve는 값을 보내지 않아 "-"다.
func topGroupDiskSpaceCell(space *topDiskSpace) string {
	if space == nil {
		return "-"
	}
	return fmt.Sprintf("%s/%.0f%%", strings.ReplaceAll(formatSizeShort(space.FreeBytes), " ", ""), space.FreePct)
}

func topGroupDiskMountCell(space *topDiskSpace) string {
	if space == nil {
		return "-"
	}
	return topGroupTextCell(space.Mount)
}

// topGroupCells는 호스트 한 줄의 칸이다. 표와 대화형 목록이 같은 칸 모양을 쓴다.
func topGroupCells(metrics topGroupMetrics) []string {
	return []string{
		topGroupCell(metrics.cpu(), "%.1f"), topGroupCell(metrics.Memory, "%.1f"), topGroupCell(metrics.Load, "%.2f"),
		topGroupPair(metrics.DiskRead, metrics.DiskWrite), topGroupDiskSpaceCell(metrics.DiskSpace), topGroupDiskMountCell(metrics.DiskSpace),
		topGroupPair(metrics.NetIn, metrics.NetOut),
	}
}

func writeTopGroupTable(writer io.Writer, results []topGroupResult, header bool) error {
	rows := make([][]string, 0, len(results)+1)
	if header {
		rows = append(rows, []string{T("topgroup.column.host"), T("topgroup.column.state"), T("topgroup.column.cpu"), T("topgroup.column.mem"),
			T("topgroup.column.load"), T("topgroup.column.disk"), T("topgroup.column.disk_free"), T("topgroup.column.disk_free_mount"), T("topgroup.column.net"), T("topgroup.column.detail")})
	}
	for _, result := range results {
		cells := topGroupCells(result.metrics)
		row := append([]string{viewSanitize(result.Host), T("topgroup.state." + result.State)}, cells...)
		rows = append(rows, append(row, viewSanitize(result.Detail)))
	}
	return writeTopGroupRows(writer, rows)
}

// writeTopGroupRows는 표를 쓴다. 앞의 두 칸(호스트, 상태)은 왼쪽, 마지막 칸(DETAIL)을 뺀 나머지는 오른쪽에 맞춘다.
func writeTopGroupRows(writer io.Writer, rows [][]string) error {
	var widths []int
	for _, row := range rows {
		for column, cell := range row {
			if column >= len(widths) {
				widths = append(widths, 0)
			}
			widths[column] = max(widths[column], liveWidth(cell))
		}
	}
	var out bytes.Buffer
	for _, row := range rows {
		for column, cell := range row {
			switch {
			case column == len(row)-1:
				out.WriteString(cell)
			case column < 2:
				out.WriteString(padRight(cell, widths[column]) + "  ")
			default:
				out.WriteString(padLeft(cell, widths[column]) + "  ")
			}
		}
		out.WriteString("\n")
	}
	lines := strings.Split(out.String(), "\n")
	for index, line := range lines {
		lines[index] = strings.TrimRight(line, " ")
	}
	_, err := io.WriteString(writer, strings.Join(lines, "\n"))
	return err
}
