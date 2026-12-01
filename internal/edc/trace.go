package edc

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"os/signal"
	"runtime"
	"runtime/debug"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	traceGroupBySource  = "source"
	traceGroupByTarget  = "target"
	traceGroupByPort    = "port"
	traceGroupByProcess = "process"
	traceGroupByEvent   = "event"
	traceGroupByPath    = "path"
)

// traceProtocolSpec은 trace가 protocol마다 다르게 보여 주는 부분이다. 수집, filter, group 묶기는 protocol과 상관없이 같다.
type traceProtocolSpec struct {
	// groupColumns는 group 행에서 traffic 열 뒤, LAST 앞에 붙는 열이다.
	groupColumns []traceGroupColumn
	// hideTraffic은 byte 열과 traffic 줄을 뺀다. DNS는 질의 수와 응답 시간이 byte보다 쓸모 있다.
	hideTraffic bool
	// hiddenViews는 이 protocol에서 의미가 없는 group 보기다. DNS 서버 port는 늘 53이라 port 보기는 한 행뿐이다.
	hiddenViews []string
	// extraViews는 이 protocol에만 있는 group 보기다. Tab 순서에서 공통 보기 뒤에 온다.
	extraViews []string
	// linuxOnly는 macOS가 관측하지 못하는 protocol이다. macOS의 network statistics는 payload를 주지 않는다.
	linuxOnly bool
	// scrollLabels는 스크롤 행의 목적지 칸과 event 칸이다. nil이면 목적지와 event 이름을 쓴다.
	scrollLabels func(event captureEvent) (string, string)
	// serverSide는 --side server로 로컬 서버 쪽을 볼 수 있는 protocol이다.
	serverSide bool
	// prerequisites는 수집 전에 확인할 조건이다. nil이면 확인할 것이 없다. ARP는 netlink만 쓰므로 eBPF 권한이 필요 없다.
	prerequisites func() error
	newSummarizer func() traceSummarizer
}

type traceProtocolView struct {
	selectorLabel string
}

type traceProtocolRunner func([]string) int

type traceProtocolRegistration struct {
	name string
	view traceProtocolView
	spec traceProtocolSpec
	run  traceProtocolRunner
}

// traceGroupColumn은 group 행의 protocol 전용 열이다. 전체 화면은 좁은 title을, 끝난 뒤 출력하는 표는 긴 title을 쓴다.
type traceGroupColumn struct {
	screenTitle string
	reportTitle string
	width       int
	value       func(group traceGroupSummary) string
}

// traceSummarizer는 --group-by 없이 끝난 trace의 기본 요약을 쌓는다. 행의 단위가 protocol마다 다르다.
type traceSummarizer interface {
	observe(event captureEvent)
	summarize(summary captureSummary, duration time.Duration) traceReport
}

// traceReport의 print는 detail이 false면 process와 상대별로 묶은 행을, true면 연결이나 flow마다 한 행을 쓴다.
type traceReport interface{ print(detail bool) }

var traceProtocolRegistry = []traceProtocolRegistration{
	{name: "tcp", view: traceProtocolView{selectorLabel: "tcp"}, spec: traceProtocolSpec{
		scrollLabels: traceTCPScrollLabels,
		groupColumns: []traceGroupColumn{
			{screenTitle: "CON", reportTitle: "CONNECT", width: 3, value: func(group traceGroupSummary) string { return strconv.FormatUint(group.Connect, 10) }},
			{screenTitle: "RET", reportTitle: "RETRANS", width: 3, value: func(group traceGroupSummary) string { return traceOptional(group.Retransmissions, "%d") }},
			{screenTitle: "RST", reportTitle: "RESET", width: 3, value: func(group traceGroupSummary) string { return traceOptional(group.Resets, "%d") }},
		},
		prerequisites: captureEventsPrerequisites, newSummarizer: func() traceSummarizer { return newTCPTraceSummarizer() },
	}},
	{name: "udp", view: traceProtocolView{selectorLabel: "udp"}, spec: traceProtocolSpec{prerequisites: captureEventsPrerequisites, newSummarizer: func() traceSummarizer { return newUDPTraceSummarizer() }}},
	{name: "dns", view: traceProtocolView{selectorLabel: "dns"}, spec: traceProtocolSpec{
		groupColumns: traceDNSGroupColumns, hideTraffic: true, hiddenViews: []string{traceGroupByPort},
		scrollLabels: traceDNSScrollLabels, serverSide: true, prerequisites: captureEventsPrerequisites, newSummarizer: func() traceSummarizer { return newDNSTraceSummarizer() },
	}},
	{name: "arp", view: traceProtocolView{selectorLabel: "arp"}, spec: traceProtocolSpec{
		groupColumns: traceNeighborGroupColumns, hideTraffic: true, hiddenViews: []string{traceGroupByPort, traceGroupByProcess},
		scrollLabels: traceNeighborScrollLabels, newSummarizer: func() traceSummarizer { return newNeighborTraceSummarizer("arp") },
	}},
	{name: "ndp", view: traceProtocolView{selectorLabel: "ndp"}, spec: traceProtocolSpec{
		groupColumns: traceNeighborGroupColumns, hideTraffic: true, hiddenViews: []string{traceGroupByPort, traceGroupByProcess},
		scrollLabels: traceNeighborScrollLabels, newSummarizer: func() traceSummarizer { return newNeighborTraceSummarizer("ndp") },
	}},
	{name: "http", view: traceProtocolView{selectorLabel: "http"}, spec: traceProtocolSpec{
		groupColumns: traceHTTPGroupColumns, hideTraffic: true, extraViews: []string{traceGroupByPath},
		scrollLabels: traceHTTPScrollLabels, serverSide: true, prerequisites: httpTracePrerequisites, newSummarizer: func() traceSummarizer { return newHTTPTraceSummarizer() },
	}},
	// 평문 MySQL만 본다. TLS 안의 packet은 kernel에서 암호문이다.
	{name: "mysql", view: traceProtocolView{selectorLabel: "mysql"}, spec: traceProtocolSpec{
		groupColumns: traceMySQLGroupColumns, hideTraffic: true,
		scrollLabels: traceMySQLScrollLabels, serverSide: true, prerequisites: httpTracePrerequisites, newSummarizer: func() traceSummarizer { return newMySQLTraceSummarizer() },
	}},
	// 평문 ClickHouse native protocol(TCP 9000)만 본다. TLS(9440) 안의 packet은 kernel에서 암호문이다.
	{name: "clickhouse", view: traceProtocolView{selectorLabel: "clickhouse"}, spec: traceProtocolSpec{
		groupColumns: traceClickHouseGroupColumns(func(group traceGroupSummary) *traceClickHouseCounts { return group.ClickHouse }), hideTraffic: true, linuxOnly: true,
		scrollLabels: traceClickHouseScrollLabels, serverSide: true, prerequisites: httpTracePrerequisites, newSummarizer: func() traceSummarizer { return newClickHouseTraceSummarizer() },
	}},
	// 평문 PostgreSQL v3 protocol만 본다. TLS와 GSSAPI 암호화 연결은 postgres_tls 한 줄만 남는다.
	{name: "postgres", view: traceProtocolView{selectorLabel: "postgres"}, spec: traceProtocolSpec{
		groupColumns: tracePostgresGroupColumns, hideTraffic: true,
		scrollLabels: tracePostgresScrollLabels, serverSide: true, prerequisites: httpTracePrerequisites, newSummarizer: func() traceSummarizer { return newPostgresTraceSummarizer() },
	}},
	// 평문 RESP(Redis 6379)만 본다. TLS 연결의 byte는 암호문이라 framing을 찾지 못하고 버린다.
	{name: "redis", view: traceProtocolView{selectorLabel: "redis"}, spec: traceProtocolSpec{
		groupColumns: traceRedisGroupColumns, hideTraffic: true,
		scrollLabels: traceRedisScrollLabels, serverSide: true, prerequisites: httpTracePrerequisites, newSummarizer: func() traceSummarizer { return newRedisTraceSummarizer() },
	}},
	{name: "io", view: traceProtocolView{selectorLabel: "io"}, spec: traceProtocolSpec{linuxOnly: true, prerequisites: ioTracePrerequisites}, run: runIOTrace},
	// unix socket 파일 하나를 본다. 목적지는 늘 그 경로라서 port와 target 보기는 한 행뿐이다. source는 상대 process다.
	{name: "socket", view: traceProtocolView{selectorLabel: "socket"}, spec: traceProtocolSpec{
		hiddenViews: []string{traceGroupByPort, traceGroupByTarget}, linuxOnly: true,
		scrollLabels: traceSocketScrollLabels, prerequisites: socketTracePrerequisites, newSummarizer: func() traceSummarizer { return newSocketTraceSummarizer() },
	}},
	// kernel이 버린 패킷이다. event 칸은 버린 이유다. process는 패킷에 local socket이 있을 때만 붙는다.
	{name: "drop", view: traceProtocolView{selectorLabel: "drop"}, spec: traceProtocolSpec{
		hideTraffic: true, linuxOnly: true,
		scrollLabels: traceDropScrollLabels, prerequisites: dropTracePrerequisites, newSummarizer: func() traceSummarizer { return newDropTraceSummarizer() },
	}},
	{name: "sched", view: traceProtocolView{selectorLabel: "sched"}, spec: traceProtocolSpec{hideTraffic: true, hiddenViews: []string{traceGroupBySource, traceGroupByTarget, traceGroupByPort}}, run: runTraceSched},
	// process의 exec, exit, signal이다. 주소와 port가 없어 process와 event 보기만 뜻이 있다.
	{name: "exec", view: traceProtocolView{selectorLabel: "exec"}, spec: traceProtocolSpec{hideTraffic: true, hiddenViews: []string{traceGroupBySource, traceGroupByTarget, traceGroupByPort}, linuxOnly: true, prerequisites: execTracePrerequisites}, run: runTraceExec},
	// process와 syscall별 호출 수와 시간이다. event를 하나씩 내지 않고 kernel 안에서 모아 끝날 때 한 번 출력한다.
	{name: "syscall", view: traceProtocolView{selectorLabel: "syscall"}, spec: traceProtocolSpec{hideTraffic: true, hiddenViews: []string{traceGroupBySource, traceGroupByTarget, traceGroupByPort}, linuxOnly: true, prerequisites: syscallTracePrerequisites}, run: runTraceSyscall},
	// capability 검사, 자격 변경, module 적재다. 검사는 kernel 안에서 세고, 거부와 변경과 적재는 하나씩 출력한다.
	{name: "priv", view: traceProtocolView{selectorLabel: "priv"}, spec: traceProtocolSpec{hideTraffic: true, hiddenViews: []string{traceGroupBySource, traceGroupByTarget, traceGroupByPort}, linuxOnly: true, prerequisites: privTracePrerequisites}, run: runTracePriv},
	// 메모리를 할당하던 task가 회수와 throttle로 멈춘 시간이다. syscall처럼 kernel 안에서 모아 끝날 때 한 번 출력한다.
	{name: "reclaim", view: traceProtocolView{selectorLabel: "reclaim"}, spec: traceProtocolSpec{hideTraffic: true, hiddenViews: []string{traceGroupBySource, traceGroupByTarget, traceGroupByPort}, linuxOnly: true, prerequisites: reclaimTracePrerequisites}, run: runTraceReclaim},
	// CPU마다 일정한 간격으로 stack을 샘플링한다. event가 아니라 끝날 때 함수별 요약과 folded stack을 한 번 낸다.
	{name: "cpu", view: traceProtocolView{selectorLabel: "cpu"}, spec: traceProtocolSpec{hideTraffic: true, hiddenViews: []string{traceGroupBySource, traceGroupByTarget, traceGroupByPort}, linuxOnly: true, prerequisites: cpuTracePrerequisites}, run: runTraceCPU},
	// kernel lock 경합과 사용자 futex 기다림이다. kernel 안에서 모아 끝날 때 lock과 주소별로 한 번 출력한다.
	{name: "lock", view: traceProtocolView{selectorLabel: "lock"}, spec: traceProtocolSpec{hideTraffic: true, hiddenViews: []string{traceGroupBySource, traceGroupByTarget, traceGroupByPort}, linuxOnly: true, prerequisites: lockTracePrerequisites}, run: runTraceLock},
}

var traceProtocols = traceProtocolSpecs(traceProtocolRegistry)

func traceProtocolSpecs(registry []traceProtocolRegistration) map[string]traceProtocolSpec {
	specs := make(map[string]traceProtocolSpec, len(registry))
	for _, protocol := range registry {
		if protocol.name == "" {
			panic("trace protocol name is required")
		}
		if _, exists := specs[protocol.name]; exists {
			panic("trace protocol is already registered: " + protocol.name)
		}
		specs[protocol.name] = protocol.spec
	}
	return specs
}

func registerTraceProtocol(protocol traceProtocolRegistration) {
	if protocol.name == "" {
		panic("trace protocol name is required")
	}
	if _, exists := traceProtocols[protocol.name]; exists {
		panic("trace protocol is already registered: " + protocol.name)
	}
	traceProtocolRegistry = append(traceProtocolRegistry, protocol)
	traceProtocols[protocol.name] = protocol.spec
}

func traceProtocolRegistrationFor(name string) (traceProtocolRegistration, bool) {
	for _, protocol := range traceProtocolRegistry {
		if protocol.name == name {
			return protocol, true
		}
	}
	return traceProtocolRegistration{}, false
}

func traceProtocolSelectItems() []selectItem {
	items := make([]selectItem, 0, len(traceProtocolRegistry))
	for _, protocol := range traceProtocolRegistry {
		label := protocol.view.selectorLabel
		if label == "" {
			label = protocol.name
		}
		items = append(items, selectItem{label: label, value: protocol.name})
	}
	return items
}

func traceProtocolPrerequisites(protocol string) error {
	if protocol == "dns" && runtime.GOOS == "darwin" {
		return httpTracePrerequisites()
	}
	if check := traceProtocols[protocol].prerequisites; check != nil {
		return check()
	}
	return nil
}

// traceGroupViews는 protocol이 쓰는 보기를 Tab 순서로 돌려준다. 첫 값은 event 스크롤이다.
func traceGroupViews(protocol string) []string {
	hidden := traceProtocols[protocol].hiddenViews
	views := slices.DeleteFunc(slices.Clone(traceGroupCycle), func(view string) bool { return slices.Contains(hidden, view) })
	return append(views, traceProtocols[protocol].extraViews...)
}

func traceScrollLabels(event captureEvent) (string, string) {
	if labels := traceProtocols[traceProtocol(event)].scrollLabels; labels != nil {
		return labels(event)
	}
	return traceEventDestinationLabel(event), event.Event
}

func traceTCPScrollLabels(event captureEvent) (string, string) {
	switch event.Event {
	case "tcp_sample":
		parts := []string{"sample"}
		if event.TCPValid&1 != 0 {
			parts = append(parts, fmt.Sprintf("rtt=%dus", event.RTTUS))
		}
		if event.TCPValid&4 != 0 {
			parts = append(parts, fmt.Sprintf("cwnd=%d", event.CWND))
		}
		if event.TCPValid&32 != 0 {
			parts = append(parts, fmt.Sprintf("lost=%d", event.Lost))
		}
		if event.TCPValid&64 != 0 && event.ZeroWindow != 0 {
			parts = append(parts, "zwin")
		}
		return traceEventDestinationLabel(event), strings.Join(parts, " ")
	case "tcp_app_accept":
		label := fmt.Sprintf("app accept=%.3fms", float64(event.AcceptLatencyNS)/float64(time.Millisecond))
		if event.AcceptQueueMax != 0 {
			label += fmt.Sprintf(" q=%d/%d", event.AcceptQueueUsed, event.AcceptQueueMax)
		}
		return traceEventDestinationLabel(event), label
	default:
		return traceEventDestinationLabel(event), event.Event
	}
}

// traceScope는 collector가 모을 범위다. server는 --side server로 로컬 서버 쪽을 볼 때 켠다.
type traceScope struct {
	process   string
	tlsKeylog string
	protocol  string
	// protocols는 한 수집에서 함께 볼 protocol이다. 비어 있으면 protocol 하나만 본다.
	protocols     []string
	interfaceName string
	server        bool
	// side는 --side 값이다. trace http는 비어 있으면 두 쪽을 모두 본다. trace dns는 server만 쓴다.
	side string
	// payload가 꺼져 있으면 message 앞부분을 event에 붙이지 않는다. 화면은 event를 최대 10,000건 보관한다.
	payload bool
	// payloadAll은 --payload=all이다. 이어지는 조각까지 받아 message 전체를 event에 붙인다.
	payloadAll bool
	// http2Payload는 사용자가 준 --payload다. 전체 화면은 payload를 늘 켜지만, HTTP/2 event를 본문이 끝날 때까지 붙잡으면
	// streaming 응답의 행이 끝날 때까지 나오지 않으므로 사용자가 고른 경우에만 붙잡는다.
	http2Payload bool
	showSecrets  bool
	implicitTLS  bool
	progressive  bool
	// keepGzip이면 gzip message의 원본 byte를 event에 붙인다. 전체 화면의 상세 보기가 본문을 풀 때 쓴다.
	keepGzip bool
	// tls는 --tls 값이다. 비어 있지 않으면 OpenSSL과 GnuTLS uprobe로 HTTPS 평문을 본다. tlsFinder의 targets가 붙일
	// 파일이다.
	tls       traceTLSMode
	tlsFinder *traceTLSFinder
	port      uint16
	// httpPort는 trace clickhouse가 HTTP interface로 볼 port다. 0이면 기본값을 쓴다.
	httpPort uint16
	// socketPath는 trace socket이 볼 unix socket 파일이다.
	socketPath string
	// dropReasons는 trace drop이 event로 볼 이유 이름이다. 비어 있으면 모든 이유를 본다.
	dropReasons []string
}

func (scope traceScope) protocolList() []string {
	if len(scope.protocols) != 0 {
		return scope.protocols
	}
	return []string{scope.protocol}
}

// wants는 이 수집이 protocol의 레코드를 해석하는지다.
func (scope traceScope) wants(protocol string) bool {
	return slices.Contains(scope.protocolList(), protocol)
}

// databaseProtocol은 DB 레코드를 해석할 protocol이다. DB protocol은 같은 레코드 형식을 port 필터 하나로 받으므로 한
// 수집에 하나뿐이다.
func (scope traceScope) databaseProtocol() string {
	for _, protocol := range scope.protocolList() {
		if traceDatabaseProtocol(protocol) {
			return protocol
		}
	}
	return ""
}

func (options tcpTraceOptions) scope(protocol string) traceScope {
	return traceScope{process: options.process, tlsKeylog: options.tlsKeylog, interfaceName: options.interfaceName, protocol: protocol, server: options.side == traceServerSide, side: options.side, payload: options.payload != "", payloadAll: options.payload == tracePayloadAll, http2Payload: options.payload != "",
		showSecrets: options.showSecrets, tls: options.tls, implicitTLS: options.implicitTLS, progressive: options.progressive, tlsFinder: options.tlsFinder, port: uint16(options.port), httpPort: uint16(options.httpPort), socketPath: options.socketPath, dropReasons: splitDropReasons(options.dropReasons)}
}

func applyTraceHTTPDefaults(options *tcpTraceOptions) {
	if !options.tlsExplicit {
		options.tls, options.implicitTLS = traceTLSAuto, true
	}
	if !options.payloadExplicit && options.jsonPath == "" && options.groupBy == "" {
		options.payload = tracePayloadAll
	}
}

// tracePayloadMode는 --payload 값이다. 값 없이 쓰면 message마다 앞 4KiB를, all이면 message 전체를 본다.
type tracePayloadMode string

const (
	tracePayloadHead tracePayloadMode = "head"
	tracePayloadAll  tracePayloadMode = "all"
)

func (mode *tracePayloadMode) String() string {
	if mode == nil {
		return ""
	}
	return string(*mode)
}

func (mode *tracePayloadMode) Set(value string) error {
	switch value {
	case "true":
		*mode = tracePayloadHead
	case "false":
		*mode = ""
	case string(tracePayloadAll):
		*mode = tracePayloadAll
	default:
		return errors.New(T("cli.trace.payload_value"))
	}
	return nil
}

// IsBoolFlag가 있어야 flag package가 값 없는 --payload를 받는다. 그래서 값은 --payload=all처럼 붙여 써야 한다.
func (mode *tracePayloadMode) IsBoolFlag() bool { return true }

// traceTLSMode는 trace http --tls 값이다. 값 없이 쓰면 실행 중인 process가 적재한 libssl과 SSL 심볼을 내보내는 실행
// 파일을 찾고, --tls=<경로>면 그 파일 하나에만 붙인다. 비어 있으면 HTTPS 평문을 보지 않는다.
type traceTLSMode string

const traceTLSAuto traceTLSMode = "auto"

func (mode *traceTLSMode) String() string {
	if mode == nil {
		return ""
	}
	return string(*mode)
}

func (mode *traceTLSMode) Set(value string) error {
	switch value {
	case "true":
		*mode = traceTLSAuto
	case "false":
		*mode = ""
	case "":
		return errors.New(T("cli.trace.tls_value"))
	default:
		*mode = traceTLSMode(value)
	}
	return nil
}

// --payload와 같이 값 없는 --tls를 받으려고 둔다. 경로는 --tls=<경로>처럼 붙여 써야 한다.
func (mode *traceTLSMode) IsBoolFlag() bool { return true }

// traceLabel은 화면 머리글에 쓰는 trace 이름이다. 서버 쪽 trace는 client 쪽과 같은 event 이름을 쓰므로 머리글로 구분한다.
// trace http는 기본으로 두 쪽을 모두 보므로, client만 고른 것도 머리글에 쓴다.
func traceLabel(protocol, side string) string {
	if side == traceServerSide || (side == traceClientSide && traceBothSides(protocol)) {
		return protocol + " --side " + side
	}
	return protocol
}

// traceBothSides는 --side 없이 client와 서버 쪽을 함께 보는 protocol이다.
func traceBothSides(protocol string) bool {
	return protocol == "http" || traceDatabaseProtocol(protocol)
}

// traceDatabaseProtocol은 요청과 응답을 짝짓는 database protocol이다. --slow, --show-secrets, --port를 함께 받는다.
func traceDatabaseProtocol(protocol string) bool {
	return protocol == "mysql" || protocol == "clickhouse" || protocol == "postgres" || protocol == "redis"
}

// traceClientSide와 traceServerSide는 --side 값이다. 서버 쪽 event와 요약에는 Side가 server로 붙는다. HTTP event에는
// client 쪽에도 Side가 붙는다. 한 trace에 두 쪽이 섞이기 때문이다.
const (
	traceClientSide = "client"
	traceServerSide = "server"
)

// traceSpan은 두 monotonic 시각 사이의 밀리초다. CPU마다 읽은 시각이 조금 어긋나도 음수로 내지 않는다.
func traceSpan(start, end uint64) *float64 {
	span := float64(end-min(end, start)) / float64(time.Millisecond)
	return &span
}

// traceSpans는 시간 값의 합, 개수, 최댓값이다.
type traceSpans struct {
	total   float64
	count   uint64
	maximum float64
}

func (spans *traceSpans) observe(value *float64) {
	if value == nil {
		return
	}
	spans.total += *value
	spans.count++
	if *value > spans.maximum {
		spans.maximum = *value
	}
}

func (spans traceSpans) summary() (*float64, *float64) {
	if spans.count == 0 {
		return nil, nil
	}
	average, maximum := spans.total/float64(spans.count), spans.maximum
	return &average, &maximum
}

// traceLatency는 밀리초 값을 소수 한 자리로 쓴다. 값이 없으면 -다.
func traceLatency(latency *float64, unit string) string {
	if latency == nil {
		return "-"
	}
	return fmt.Sprintf("%.1f%s", *latency, unit)
}

// traceResultCounts는 결과별 개수를 많은 순서로 잇는다. 예: "noerror 3, nxdomain 1", "200 5, 404 1".
func traceResultCounts(results map[string]uint64) string {
	names := slices.Collect(maps.Keys(results))
	sort.Slice(names, func(i, j int) bool {
		if results[names[i]] != results[names[j]] {
			return results[names[i]] > results[names[j]]
		}
		return names[i] < names[j]
	})
	parts := make([]string, 0, len(names))
	for _, name := range names {
		parts = append(parts, fmt.Sprintf("%s %d", name, results[name]))
	}
	return emptyAs(strings.Join(parts, ", "), "-")
}

func knownTraceProtocol(protocol string) bool {
	_, ok := traceProtocols[protocol]
	return ok
}

func (summarizer *tcpTraceSummarizer) summarize(summary captureSummary, duration time.Duration) traceReport {
	return summarizer.report(summary, duration)
}

func (report tcpTraceReport) print(detail bool) { printTCPTraceReport(report, detail) }

func (summarizer *udpTraceSummarizer) summarize(summary captureSummary, duration time.Duration) traceReport {
	return summarizer.report(summary, duration)
}

func (report udpTraceReport) print(detail bool) { printUDPTraceReport(report, detail) }

func (report traceGroupReport) hideTraffic() bool { return traceProtocols[report.Protocol].hideTraffic }

var traceIsTerminal = isTerminal
var runTraceProtocolSelector = selectTraceProtocol

func runTrace(args []string) int {
	if len(args) == 0 {
		if !traceIsTerminal(os.Stdin) || !traceIsTerminal(os.Stdout) {
			traceUsage()
			return 2
		}
		protocol, err := runTraceProtocolSelector(os.Stdin, os.Stdout, traceProtocolSelectItems())
		if err != nil {
			traceUsage()
			return 2
		}
		args = []string{protocol}
	}
	if args[0] == "show" {
		return runTraceShow(args[1:])
	}
	if traceMultiProtocolList(args[0]) {
		return runTraceMulti(args)
	}
	registration, ok := traceProtocolRegistrationFor(args[0])
	if !ok {
		traceUsage()
		return 2
	}
	if registration.run != nil {
		return registration.run(args[1:])
	}
	return runTraceProtocol(args)
}

// usage를 두 줄로 나눈다. 한 줄에 모든 protocol을 쓰면 help 화면의 80칸을 넘는다.
const (
	traceProtocolUsage = "edc trace <tcp|udp|dns|arp|ndp|http|drop|io|sched|exec> [options]"
	traceDatabaseUsage = "edc trace <mysql|clickhouse|postgres|redis> [options]"
)

func traceUsage() {
	fmt.Fprintln(os.Stderr, T("cli.usage", traceProtocolUsage))
	fmt.Fprintln(os.Stderr, T("cli.usage", traceDatabaseUsage))
	fmt.Fprintln(os.Stderr, T("cli.usage", traceMultiUsage))
	fmt.Fprintln(os.Stderr, T("cli.usage", traceSocketUsage))
	fmt.Fprintln(os.Stderr, T("cli.usage", traceSyscallUsage))
	fmt.Fprintln(os.Stderr, T("cli.usage", traceWhyUsage))
	fmt.Fprintln(os.Stderr, T("cli.usage", traceShowUsage))
}

func runTraceProtocol(args []string) int {
	options := tcpTraceOptions{}
	set := newFlagSet("trace " + args[0])
	set.SetOutput(os.Stderr)
	durationFlagVar(set, &options.duration, "duration", 0, T("command.trace.option.duration"))
	durationFlagVar(set, &options.slow, "slow", 0, T("command.trace.option.slow"))
	set.StringVar(&options.jsonPath, "json", "", T("option.json"))
	set.BoolVar(&options.raw, "raw", false, T("command.trace.option.raw"))
	set.BoolVar(&options.live, "live", false, T("command.trace.option.live"))
	set.StringVar(&options.groupBy, "group-by", "", T("command.trace.option.group_by"))
	set.StringVar(&options.process, "process", "", T("command.trace.option.process"))
	set.StringVar(&options.interfaceName, "interface", "", "Network interface for macOS DNS trace")
	set.StringVar(&options.destination, "destination", "", T("command.trace.option.destination"))
	set.BoolVar(&options.detail, "detail", false, T("command.trace.option.detail"))
	set.BoolVar(&options.detail, "d", false, T("command.trace.option.detail"))
	set.BoolVar(&options.yes, "yes", false, T("command.trace.option.yes"))
	// 기본값은 비워 둔다. trace http는 두 쪽을 모두, trace dns는 client 쪽만 본다.
	set.StringVar(&options.side, "side", "", T("command.trace.option.side"))
	set.Var(&options.payload, "payload", T("command.trace.option.payload"))
	set.BoolVar(&options.showSecrets, "show-secrets", false, T("command.trace.option.show_secrets"))
	set.Var(&options.tls, "tls", T("command.trace.option.tls"))
	set.StringVar(&options.tlsKeylog, "tls-keylog", "", T("command.trace.option.tls_keylog"))
	set.IntVar(&options.port, "port", 0, T("command.trace.option.port"))
	set.IntVar(&options.httpPort, "http-port", 0, T("command.trace.option.http_port"))
	set.StringVar(&options.containerRef, "container", "", T("command.trace.option.container"))
	set.StringVar(&options.dropReasons, "reason", "", T("command.trace.option.reason"))
	set.BoolVar(&options.statsOnly, "stats-only", false, T("command.trace.option.stats_only"))
	if err := set.Parse(args[1:]); err != nil {
		return 2
	}
	set.Visit(func(option *flag.Flag) {
		switch option.Name {
		case "payload":
			options.payloadExplicit = true
		case "tls":
			options.tlsExplicit = true
		}
	})
	if args[0] == "socket" {
		// flag package는 첫 위치 인자에서 멈춘다. 경로 뒤의 option도 받도록 경로를 꺼내고 나머지를 다시 읽는다.
		if set.NArg() == 0 {
			fmt.Fprintln(os.Stderr, T("cli.usage", traceSocketUsage))
			return 2
		}
		options.socketPath = set.Arg(0)
		if err := set.Parse(set.Args()[1:]); err != nil {
			return 2
		}
		if set.NArg() != 0 {
			fmt.Fprintln(os.Stderr, T("cli.usage", traceSocketUsage))
			return 2
		}
	} else if set.NArg() != 0 {
		fmt.Fprintln(os.Stderr, T("cli.error.no_positional", "trace "+args[0]))
		return 2
	}
	if options.statsOnly {
		if args[0] != "http" {
			fmt.Fprintln(os.Stderr, T("cli.trace.stats_only_protocol", args[0]))
			return 2
		}
		// 통계 화면은 event를 두지 않으므로 event 한 줄씩이나 payload를 내는 option과 맞지 않는다.
		if options.raw || options.payload != "" || options.showSecrets {
			fmt.Fprintln(os.Stderr, T("cli.trace.stats_only_conflict"))
			return 2
		}
		if options.groupBy == "" {
			options.groupBy = traceGroupByPath
		}
	}
	if args[0] == "http" {
		applyTraceHTTPDefaults(&options)
	}
	if options.duration < 0 || options.duration > maxCaptureDuration {
		fmt.Fprintln(os.Stderr, T("cli.trace.duration_range"))
		return 2
	}
	slowSet := false
	set.Visit(func(option *flag.Flag) { slowSet = slowSet || option.Name == "slow" })
	if slowSet && options.slow <= 0 {
		fmt.Fprintln(os.Stderr, T("cli.trace.slow_range"))
		return 2
	}
	if slowSet && !traceDatabaseProtocol(args[0]) {
		fmt.Fprintln(os.Stderr, T("cli.trace.slow_protocol"))
		return 2
	}
	if options.raw && options.jsonPath != "" {
		fmt.Fprintln(os.Stderr, T("cli.trace.raw_json_conflict"))
		return 2
	}
	if !validTraceGroupBy(options.groupBy) {
		fmt.Fprintln(os.Stderr, T("cli.trace.group_by_range"))
		return 2
	}
	if options.raw && options.groupBy != "" {
		fmt.Fprintln(os.Stderr, T("cli.trace.group_by_raw_conflict"))
		return 2
	}
	if options.groupBy != "" && !slices.Contains(traceGroupViews(args[0]), options.groupBy) {
		fmt.Fprintln(os.Stderr, T("cli.trace.group_by_protocol", options.groupBy, args[0]))
		return 2
	}
	if options.side != "" && options.side != traceClientSide && options.side != traceServerSide {
		fmt.Fprintln(os.Stderr, T("cli.trace.side_range"))
		return 2
	}
	if options.side == traceServerSide && !traceProtocols[args[0]].serverSide {
		fmt.Fprintln(os.Stderr, T("cli.trace.side_protocol", args[0]))
		return 2
	}
	if options.payload != "" && args[0] != "http" && args[0] != "socket" {
		fmt.Fprintln(os.Stderr, T("cli.trace.payload_protocol", args[0]))
		return 2
	}
	if options.tls != "" && args[0] != "http" && !(runtime.GOOS == "darwin" && (args[0] == "mysql" || args[0] == "redis")) {
		fmt.Fprintln(os.Stderr, T("cli.trace.tls_protocol", args[0]))
		return 2
	}
	// --json은 요약만 쓰므로 event에 붙인 payload가 어디에도 나오지 않는다.
	if options.payload != "" && options.jsonPath != "" {
		fmt.Fprintln(os.Stderr, T("cli.trace.payload_json_conflict"))
		return 2
	}
	if options.showSecrets && options.payload == "" && !traceDatabaseProtocol(args[0]) {
		fmt.Fprintln(os.Stderr, T("cli.trace.show_secrets_payload"))
		return 2
	}
	// socket의 payload는 형식을 몰라 가리지 않는다. 가릴 것이 없으므로 받지 않는다.
	if options.showSecrets && args[0] == "socket" {
		fmt.Fprintln(os.Stderr, T("cli.trace.show_secrets_protocol", args[0]))
		return 2
	}
	portSet := false
	set.Visit(func(option *flag.Flag) { portSet = portSet || option.Name == "port" })
	if portSet && (options.port < 1 || options.port > 65535) {
		fmt.Fprintln(os.Stderr, T("cli.trace.port_range"))
		return 2
	}
	if portSet && args[0] != "http" && !traceDatabaseProtocol(args[0]) {
		fmt.Fprintln(os.Stderr, T("cli.trace.port_protocol", args[0]))
		return 2
	}
	httpPortSet := false
	set.Visit(func(option *flag.Flag) { httpPortSet = httpPortSet || option.Name == "http-port" })
	if httpPortSet && (options.httpPort < 1 || options.httpPort > 65535) {
		fmt.Fprintln(os.Stderr, T("cli.trace.http_port_range"))
		return 2
	}
	if httpPortSet && args[0] != "clickhouse" {
		fmt.Fprintln(os.Stderr, T("cli.trace.http_port_protocol"))
		return 2
	}
	// 같은 port를 native와 HTTP로 함께 읽으면 한 socket을 두 방식으로 해석한다. 기본값과 겹치는 경우도 막는다.
	if args[0] == "clickhouse" && cmp.Or(options.port, traceClickHouseDefaultPort) == cmp.Or(options.httpPort, traceClickHouseDefaultHTTPPort) {
		fmt.Fprintln(os.Stderr, T("cli.trace.port_conflict", cmp.Or(options.port, traceClickHouseDefaultPort)))
		return 2
	}
	// ARP와 NDP event는 netlink에서 와서 process가 없으므로 process 보기도 없다. cgroup ID도 없다.
	if options.dropReasons != "" && args[0] != "drop" {
		fmt.Fprintln(os.Stderr, T("cli.trace.reason_protocol", args[0]))
		return 2
	}
	if options.containerRef != "" && slices.Contains(traceProtocols[args[0]].hiddenViews, traceGroupByProcess) {
		fmt.Fprintln(os.Stderr, T("cli.trace.container_protocol", args[0]))
		return 2
	}
	if options.interfaceName != "" && (args[0] != "dns" || runtime.GOOS != "darwin") {
		fmt.Fprintln(os.Stderr, "--interface is only available for trace dns on macOS")
		return 2
	}
	if traceProtocols[args[0]].linuxOnly && runtime.GOOS != "linux" {
		fmt.Fprintln(os.Stderr, T("cli.trace.protocol_linux_only", args[0], runtime.GOOS))
		return 3
	}
	if options.containerRef != "" && runtime.GOOS != "linux" {
		fmt.Fprintln(os.Stderr, T("cli.trace.container_linux_only", runtime.GOOS))
		return 3
	}
	if args[0] == "socket" {
		if err := validateSocketTarget(options.socketPath); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
	}
	if slowSet && (options.raw || options.jsonPath != "" || options.groupBy != "" || !traceIsTerminal(os.Stdin) || !traceIsTerminal(os.Stdout)) {
		fmt.Fprintln(os.Stderr, T("cli.trace.slow_interactive"))
		return 2
	}

	if options.tlsKeylog != "" {
		if args[0] != "http" || runtime.GOOS != "darwin" {
			fmt.Fprintln(os.Stderr, "--tls-keylog requires trace http on macOS")
			return 2
		}
		if options.tlsExplicit && options.tls != "" {
			fmt.Fprintln(os.Stderr, "--tls-keylog cannot be combined with --tls")
			return 2
		}
		keylog, err := openTLSKeylog(options.tlsKeylog)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 3
		}
		keylog.close()
	}
	if options.tlsKeylog != "" {
		options.tls = ""
	}
	if err := traceProtocolPrerequisites(args[0]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 3
	}
	// 이유 이름은 kernel BTF에서 읽으므로 prerequisite 뒤에 맞춘다.
	if args[0] == "drop" {
		if err := validateDropReasons(splitDropReasons(options.dropReasons)); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
	}
	// 권한이 없으면 docker 권한 오류보다 capability 안내가 먼저 보이도록 prerequisite 뒤에 푼다.
	if options.containerRef != "" {
		container, code, err := resolveTraceContainer(options.containerRef)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return code
		}
		options.container = container
	}
	screen := !options.raw && options.jsonPath == "" && traceIsTerminal(os.Stdin) && traceIsTerminal(os.Stdout)
	options.progressive = (screen && !options.statsOnly) || (!options.raw && options.jsonPath == "" && options.groupBy == "")
	// 전체 화면이 열리면 stderr 안내가 화면에 섞이므로, 붙일 파일은 화면을 열기 전에 고르고 알린다.
	if options.tls != "" {
		finder, notices, code, err := resolveTraceHTTPTLSTargets(options.tls, options.implicitTLS, options.process)
		for _, notice := range notices {
			fmt.Fprintln(os.Stderr, traceTLSNoticeText(notice))
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, traceTLSNoticeText(err.Error()))
			return code
		}
		options.tlsFinder = finder
		if finder.rescan {
			fmt.Fprintln(os.Stderr, T("cli.trace.tls_attached", len(finder.targets)))
		} else if len(finder.targets) != 0 {
			paths := make([]string, 0, len(finder.targets))
			for _, target := range finder.targets {
				paths = append(paths, traceTLSNoticeText(target.path))
			}
			fmt.Fprintln(os.Stderr, T("cli.trace.tls_attached_path", strings.Join(paths, ", ")))
		}
		if screen && !options.yes && !traceTLSConfirmStart(os.Stdin, os.Stderr, traceIsTerminal(os.Stderr)) {
			return 4
		}
	}
	if screen {
		return runTraceScreen(args[0], options)
	}
	ctx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	started := time.Now()
	var summary captureSummary
	var err error
	var encoder *json.Encoder
	var written uint64
	aggregate := newTraceAggregate(args[0], options.groupBy)
	if args[0] == "tcp" && options.groupBy != "" && options.jsonPath == "" && !options.raw {
		aggregate.summary = traceProtocols["tcp"].newSummarizer()
	}
	aggregate.useLocalDNS()
	rawSockets := traceRawSockets{}
	var raw *traceRawWriter
	if options.raw {
		// --raw는 이벤트마다 JSON을 만들어서 할당이 많다. 요청이 초당 4만 건일 때 GC를 덜 돌리면 잃는 이벤트가 17%에서 6%로
		// 줄었고, 대신 메모리가 약 140MB에서 340MB까지 늘었다. 메모리 한도를 넘으면 GC가 다시 자주 돈다.
		setTraceRawGC()
		raw = newTraceRawWriter(os.Stdout)
		defer raw.Close()
		encoder = json.NewEncoder(raw)
	} else if options.jsonPath == "" && options.groupBy == "" {
		printTraceEventHeader(traceLabel(args[0], options.side))
	}
	summary, err = collectTraceEventsLive(options.scope(args[0]), options.duration, func(event captureEvent) error {
		if event.TLSNotice != "" {
			fmt.Fprintln(os.Stderr, traceTLSNoticeText(event.TLSNotice))
			return nil
		}
		if traceProtocol(event) != args[0] {
			return nil
		}
		if !options.matches(event) {
			return nil
		}
		if options.raw {
			written++
			event.Socket = rawSockets.number(event.SocketID)
			return encoder.Encode(event)
		}
		aggregate.observe(event)
		if options.jsonPath == "" && options.groupBy == "" {
			printTraceEvent(event, true, options.payload == tracePayloadAll)
		}
		return nil
	}, ctx.Done())
	if err != nil {
		fmt.Fprintln(os.Stderr, T("cli.trace.failed", err))
		return 1
	}
	printTraceTLSExecProblem(summary)
	summary.TraceOS = runtime.GOOS
	if options.raw {
		summary.TraceProtocol = args[0]
		// collector는 다른 protocol의 event도 받아 센다. 요약의 event 수는 이 출력에 쓴 줄 수와 같아야 한다.
		summary.EventCount = written
		if err := encoder.Encode(summary); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if err := raw.Close(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	}
	traceDuration := options.duration
	if traceDuration == 0 || ctx.Err() != nil {
		traceDuration = time.Since(started)
	}
	if options.groupBy != "" {
		report := aggregate.groups[options.groupBy].report(summary, traceDuration)
		if options.jsonPath != "" {
			if err := writeJSONOutput(options.jsonPath, report); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 2
			}
			return 0
		}
		aggregate.printGroupReport(report, summary, traceDuration)
		return 0
	}
	report := aggregate.summary.summarize(summary, traceDuration)
	if options.jsonPath != "" {
		if err := writeJSONOutput(options.jsonPath, report); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		return 0
	}
	report.print(options.detail)
	return 0
}

func validTraceGroupBy(groupBy string) bool {
	return groupBy == "" || groupBy == traceGroupBySource || groupBy == traceGroupByTarget || groupBy == traceGroupByPort || groupBy == traceGroupByProcess || groupBy == traceGroupByEvent || groupBy == traceGroupByPath
}

// traceEventDestinationLabel은 목적지 뒤에 명령줄에서 얻은 target을 붙인다. 두 이벤트 화면이 같은 표시를 쓴다.
func traceEventDestinationLabel(event captureEvent) string {
	destination := event.Destination
	if event.Target != "" {
		destination += " (" + event.Target + ")"
	}
	if destination == "" {
		destination = "-"
	}
	return destination
}

// full이면 --payload=all이라 message 전체를 event 아래 여러 줄로 쓴다. 한 줄 요약은 긴 message를 읽기 어렵다.
func printTraceEvent(event captureEvent, color, full bool) {
	if event.Update {
		mark := fmt.Sprintf("↻ message %d", event.MessageID)
		if event.Final {
			mark += " final"
		}
		for _, line := range traceHTTPPayloadBlock(event) {
			fmt.Fprintf(os.Stdout, "%-16s %s %s\n", "", mark, line)
			mark = ""
		}
		return
	}
	destination, name := traceScrollLabels(event)
	process := event.Process
	if process == "" {
		process = "-"
	}
	color = color && richEnabled(os.Stdout)
	line := fmt.Sprintf("%-16s %-32s %-20s %s", process, destination, name, event.Source)
	if color {
		line = traceColorLine(process, destination, name, event)
	}
	fmt.Fprintln(os.Stdout, line)
	payload := func(mark, text string) {
		line := fmt.Sprintf("%-16s %s %s", "", mark, text)
		if color {
			line = richDim(line)
		}
		fmt.Fprintln(os.Stdout, line)
	}
	switch {
	case event.Payload == "":
	case full:
		for _, payloadLine := range traceHTTPPayloadBlock(event) {
			payload("│", payloadLine)
		}
	default:
		payload("↳", tracePayloadSummary(event))
	}
}

// tracePayloadSummary는 event 아래 한 줄에 쓰는 payload다. socket의 payload는 형식을 몰라 HTTP처럼 머리와 본문으로
// 나누지 않는다.
func tracePayloadSummary(event captureEvent) string {
	if traceProtocol(event) == "socket" {
		return traceSocketPayloadLine(event)
	}
	return traceHTTPPayloadSummary(event)
}

func printTraceEventHeader(protocol string) {
	columns := "PROCESS          DESTINATION                       EVENT                SOURCE"
	// 줄 단위 출력은 키 입력을 받지 않는다. 전체 화면에만 있는 / filter와 q quit은 안내하지 않는다.
	status := fmt.Sprintf("trace %s  ·  Ctrl-C stop", protocol)
	if richEnabled(os.Stdout) {
		columns = richDim(columns)
		status = richPaint("trace "+protocol, richMagenta, true) + richDim("  ·  ") + richPaint("Ctrl-C", richCyan, true) + richDim(" stop")
	}
	fmt.Fprintln(os.Stdout, columns)
	fmt.Fprintln(os.Stdout, status)
}

// traceColorLine은 색을 쓰는 터미널의 event 줄이다. 칸은 평문 줄과 같은 폭이고, event 칸은 문제의 색, source는 회색이다.
func traceColorLine(process, destination, name string, event captureEvent) string {
	label := fmt.Sprintf("%-20s", name)
	if severity := traceEventSeverity(event); severity != "" {
		label = richPaint(label, severity, false)
	}
	return fmt.Sprintf("%-16s %-32s ", process, destination) + label + " " + richDim(event.Source)
}

func printTCPTraceReport(report tcpTraceReport, detail bool) {
	out := os.Stdout
	style := newTraceSummaryStyle(out)
	style.line(out, style.title("TCP trace", (time.Duration(report.DurationMS)*time.Millisecond).String()))
	io.WriteString(out, "\n")
	style.fields(out, "", "Attempts", strconv.Itoa(report.Attempts), "Established", strconv.Itoa(report.Established), "Incomplete", strconv.Itoa(report.Incomplete), "Existing", strconv.Itoa(report.Existing),
		"Retransmissions", traceOptional(report.Retransmissions, "%d"), "Resets", traceOptional(report.Resets, "%d"), "TX", traceBytes(report.TXBytes), "RX", traceBytes(report.RXBytes), "Total", traceBytes(report.TotalBytes),
		"Traffic rate", traceTrafficRate(report.traceTraffic), "Lost events", strconv.FormatUint(report.LostEvents, 10))
	printTCPTraceFindings(out, style, report.groups, report.traceOS)
	if !detail {
		printTCPTraceGroups(style, report.groups)
		return
	}
	if len(report.Connections) == 0 {
		return
	}
	table := traceTable{titles: []string{"PROCESS", "DESTINATION", "RESULT", "CONNECT", "TX", "RX", "RETRANS", "RESET"}}
	for _, connection := range report.Connections {
		table.add(connection.Process, traceDestinationLabel(connection), connection.Result, traceOptional(connection.ConnectMS, "%dms"), traceBytes(connection.TXBytes), traceBytes(connection.RXBytes), traceOptional(connection.Retransmissions, "%d"), traceOptional(connection.Reset, "%t"))
		if connection.tcpValid != 0 || connection.RTTUS != nil || connection.AcceptLatencyMS != nil {
			table.addNote(fmt.Sprintf("  diagnostics: rtt=[%s] rttvar=%s cwnd=%s ssthresh=%s unacked=%s lost=%s zero-window=%s accept=%s queue=%s/%s", connection.rttStats.text(), traceOptional(connection.RTTVarUS, "%dus"), traceOptional(connection.CWND, "%d"), traceOptional(connection.SSThresh, "%d"), traceOptional(connection.Unacked, "%d"), traceOptional(connection.Lost, "%d"), traceOptional(connection.ZeroWindow, "%t"), traceOptional(connection.AcceptLatencyMS, "%.3fms"), traceOptional(connection.AcceptQueueUsed, "%d"), traceOptional(connection.AcceptQueueMax, "%d")))
		}
	}
	io.WriteString(out, "\n")
	style.writeTable(out, table)
	if report.ConnectionsOmitted > 0 {
		style.line(out, style.hint(fmt.Sprintf("%d earlier closed connections are not listed. The totals include them.", report.ConnectionsOmitted)))
	}
}

// Show the strongest observation in each category, with the endpoint it came from.
func printTCPTraceFindings(out io.Writer, style traceSummaryStyle, rows []tcpTraceGroupRow, traceOS string) {
	var pending, retransmit, window, accept, peakRTT tcpTraceGroupRow
	for _, row := range rows {
		if row.rttStats.count > 0 && (peakRTT.rttStats.count == 0 || row.rttStats.peak > peakRTT.rttStats.peak) {
			peakRTT = row
		}
		if row.incomplete > pending.incomplete {
			pending = row
		}
		if row.retransmissions > retransmit.retransmissions {
			retransmit = row
		}
		if row.zeroWindow && !window.zeroWindow {
			window = row
		}
		if row.acceptQueueFull && !accept.acceptQueueFull ||
			row.acceptQueueFull == accept.acceptQueueFull && row.acceptMaxNS > accept.acceptMaxNS {
			accept = row
		}
	}
	if len(rows) == 0 {
		return
	}
	style.line(out, style.heading("TCP observations"))
	observation := func(row tcpTraceGroupRow, signal string, next ...string) {
		style.line(out, "  "+signal)
		endpoint := row.process + " / " + traceSummaryPeerLabel(row.peer, "", row.server)
		style.line(out, style.hint("    "+endpoint))
		for _, line := range next {
			style.line(out, "    "+line)
		}
	}
	if pending.incomplete > 0 {
		observation(pending, fmt.Sprintf("Handshakes failed or unfinished at stop (%d)", pending.incomplete),
			"Inspect connection results with edc trace tcp -d.")
	}
	if retransmit.retransmissions > 0 {
		observation(retransmit, fmt.Sprintf("Retransmit events observed (%d)", retransmit.retransmissions),
			"Compare RTT with a healthy run.",
			"Check each Linux endpoint with edc trace drop.")
	}
	if window.zeroWindow {
		observation(window, "Peer advertised a zero window",
			"Check whether the receiving application is reading.",
			"Use edc trace tcp -d to identify the peer on server rows.")
	}
	if accept.acceptQueueFull {
		observation(accept, "Accept queue reached its reported limit",
			"On the server, run edc trace drop.",
			"Check ListenOverflows and ListenDrops.")
	} else if accept.acceptMaxNS > 0 {
		observation(accept, fmt.Sprintf("Longest app accept wait %.3fms", float64(accept.acceptMaxNS)/float64(time.Millisecond)),
			"Compare the wait after handshake with a healthy run.")
	}
	if peakRTT.rttStats.count > 0 {
		observation(peakRTT, "Highest observed RTT ("+peakRTT.rttStats.text()+")")
	} else if traceOS == "darwin" {
		style.line(out, "  RTT sampling is unavailable for macOS TCP traces.")
	} else {
		style.line(out, "  No RTT samples.")
		style.line(out, style.hint("    Linux samples at connection establishment and retransmission."))
	}
}

func printTCPTraceGroups(style traceSummaryStyle, rows []tcpTraceGroupRow) {
	if len(rows) == 0 {
		return
	}
	table := traceTable{titles: []string{"PROCESS", "DESTINATION", "CONNS", "EST", "INC", "EXIST", "CONNECT", "TX", "RX", "RETRANS", "RESET"}}
	for _, row := range rows {
		connect := "-"
		if row.connectCount > 0 {
			connect = traceOptional(traceObserved(row.connectTotalMS/int64(row.connectCount)), "%dms")
		}
		table.add(row.process, traceSummaryPeerLabel(row.peer, row.hostname, row.server), strconv.Itoa(row.connections), strconv.Itoa(row.established), strconv.Itoa(row.incomplete), strconv.Itoa(row.existing), connect, traceBytes(row.TXBytes), traceBytes(row.RXBytes), traceOptional(traceObserved(row.retransmissions), "%d"), traceOptional(traceObserved(row.resets), "%d"))
		table.addNote("  RTT: " + row.rttStats.text())
		if row.acceptCount > 0 {
			table.addNote(fmt.Sprintf("  App accept: avg %.3fms, max %.3fms, n=%d", float64(row.acceptTotalNS)/float64(row.acceptCount)/float64(time.Millisecond), float64(row.acceptMaxNS)/float64(time.Millisecond), row.acceptCount))
		}
		if row.lost > 0 {
			table.addNote(fmt.Sprintf("  Last sampled lost packets: %d", row.lost))
		}
		if row.zeroWindow {
			table.addNote("  Zero window observed")
		}
	}
	io.WriteString(os.Stdout, "\n")
	style.writeTable(os.Stdout, table)
}

func traceSummaryPeerLabel(peer, hostname string, server bool) string {
	switch {
	case server:
		return peer + traceServerSuffix
	case hostname != "":
		return fmt.Sprintf("%s (%s)", peer, hostname)
	default:
		return peer
	}
}

type udpTraceFlow struct {
	Process     string `json:"process"`
	PID         uint32 `json:"pid"`
	Source      string `json:"source,omitempty"`
	Destination string `json:"destination,omitempty"`
	Hostname    string `json:"hostname,omitempty"`
	Sent        uint64 `json:"sent"`
	Received    uint64 `json:"received"`
	traceTraffic
}

type udpTraceReport struct {
	DurationMS int64          `json:"duration_ms"`
	Datagrams  int            `json:"datagrams"`
	Sent       int            `json:"sent"`
	Received   int            `json:"received"`
	LostEvents uint64         `json:"lost_events"`
	Flows      []udpTraceFlow `json:"flows"`
	// groups는 텍스트 요약의 기본 행이다. JSON은 flow별 행만 쓴다.
	groups []udpTraceGroupRow
	traceTraffic
}

// udpTraceGroupRow는 같은 process가 같은 상대와 주고받은 flow를 묶은 행이다. socket이 달라도 합치고, 서버
// socket은 client 포트가 매번 달라서 local 서비스로 묶는다.
type udpTraceGroupRow struct {
	process  string
	peer     string
	hostname string
	server   bool
	sent     uint64
	received uint64
	traceTraffic
}

func summarizeUDPTrace(events []captureEvent, summary captureSummary, duration time.Duration, process, destination string) udpTraceReport {
	summarizer := newUDPTraceSummarizer()
	for _, event := range events {
		if traceProtocol(event) != "udp" || !traceEventMatches(event, process, destination) {
			continue
		}
		summarizer.observe(event)
	}
	return summarizer.report(summary, duration)
}

// 연결하지 않은 UDP socket 하나가 여러 곳과 주고받으므로 socket만으로 묶으면 목적지가 섞인다.
type udpFlowKey struct {
	socket      uint64
	destination string
}

type udpTraceSummarizer struct {
	flows    map[udpFlowKey]*udpTraceFlow
	sent     int
	received int
	traffic  traceTraffic
}

func newUDPTraceSummarizer() *udpTraceSummarizer {
	return &udpTraceSummarizer{flows: make(map[udpFlowKey]*udpTraceFlow)}
}

func (summarizer *udpTraceSummarizer) observe(event captureEvent) {
	key := udpFlowKey{socket: event.SocketID, destination: event.Destination}
	flow := summarizer.flows[key]
	if flow == nil {
		flow = &udpTraceFlow{Process: event.Process, PID: event.PID, Source: event.Source, Destination: event.Destination, Hostname: event.Target}
		summarizer.flows[key] = flow
	}
	if flow.Process == "" {
		flow.Process = event.Process
	}
	if flow.PID == 0 {
		flow.PID = event.PID
	}
	if flow.Source == "" {
		flow.Source = event.Source
	}
	if flow.Hostname == "" {
		flow.Hostname = event.Target
	}
	switch event.Event {
	case "udp_send":
		flow.Sent += traceEventPackets(event)
		summarizer.sent += int(traceEventPackets(event))
	case "udp_receive":
		flow.Received += traceEventPackets(event)
		summarizer.received += int(traceEventPackets(event))
	}
	flow.traceTraffic.observe(event)
	summarizer.traffic.observe(event)
}

func (summarizer *udpTraceSummarizer) report(summary captureSummary, duration time.Duration) udpTraceReport {
	result := udpTraceReport{DurationMS: duration.Milliseconds(), LostEvents: summary.LostEvents, Sent: summarizer.sent, Received: summarizer.received, traceTraffic: summarizer.traffic}
	result.Datagrams = result.Sent + result.Received
	result.Flows = make([]udpTraceFlow, 0, len(summarizer.flows))
	for _, stored := range summarizer.flows {
		flow := *stored
		flow.traceTraffic.finalize(duration)
		result.Flows = append(result.Flows, flow)
	}
	result.traceTraffic.finalize(duration)
	sortUDPTraceFlows(result.Flows)
	result.groups = groupUDPTraceFlows(result.Flows, duration)
	return result
}

func groupUDPTraceFlows(flows []udpTraceFlow, duration time.Duration) []udpTraceGroupRow {
	type key struct {
		process string
		peer    string
		server  bool
	}
	groups := map[key]*udpTraceGroupRow{}
	for _, flow := range flows {
		peer, server := traceSummaryPeer(flow.Source, flow.Destination)
		row := groups[key{flow.Process, peer, server}]
		if row == nil {
			row = &udpTraceGroupRow{process: flow.Process, peer: peer, server: server}
			groups[key{flow.Process, peer, server}] = row
		}
		// 서버 행의 target은 한 client의 이름이라 행 전체를 설명하지 못한다.
		if row.hostname == "" && !server {
			row.hostname = flow.Hostname
		}
		row.sent += flow.Sent
		row.received += flow.Received
		row.TXBytes += flow.TXBytes
		row.RXBytes += flow.RXBytes
	}
	rows := make([]udpTraceGroupRow, 0, len(groups))
	for _, row := range groups {
		row.traceTraffic.finalize(duration)
		rows = append(rows, *row)
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].process != rows[j].process {
			return rows[i].process < rows[j].process
		}
		if rows[i].peer != rows[j].peer {
			return rows[i].peer < rows[j].peer
		}
		return !rows[i].server && rows[j].server
	})
	return rows
}

func sortUDPTraceFlows(flows []udpTraceFlow) {
	sort.Slice(flows, func(i, j int) bool {
		if flows[i].Process != flows[j].Process {
			return flows[i].Process < flows[j].Process
		}
		if flows[i].Destination != flows[j].Destination {
			return flows[i].Destination < flows[j].Destination
		}
		return flows[i].Source < flows[j].Source
	})
}

func printUDPTraceReport(report udpTraceReport, detail bool) {
	out := os.Stdout
	style := newTraceSummaryStyle(out)
	style.line(out, style.title("UDP trace", (time.Duration(report.DurationMS)*time.Millisecond).String()))
	io.WriteString(out, "\n")
	style.fields(out, "", "Datagrams", strconv.Itoa(report.Datagrams), "Sent", strconv.Itoa(report.Sent), "Received", strconv.Itoa(report.Received), "TX", traceBytes(report.TXBytes), "RX", traceBytes(report.RXBytes),
		"Total", traceBytes(report.TotalBytes), "Traffic rate", traceTrafficRate(report.traceTraffic), "Lost events", strconv.FormatUint(report.LostEvents, 10))
	table := traceTable{titles: []string{"PROCESS", "DESTINATION", "SENT", "RECEIVED", "TX", "RX"}}
	if !detail {
		for _, row := range report.groups {
			table.add(row.process, traceSummaryPeerLabel(row.peer, row.hostname, row.server), strconv.FormatUint(row.sent, 10), strconv.FormatUint(row.received, 10), traceBytes(row.TXBytes), traceBytes(row.RXBytes))
		}
	} else {
		for _, flow := range report.Flows {
			table.add(flow.Process, traceUDPFlowDestinationLabel(flow), strconv.FormatUint(flow.Sent, 10), strconv.FormatUint(flow.Received, 10), traceBytes(flow.TXBytes), traceBytes(flow.RXBytes))
		}
	}
	if len(table.rows) == 0 {
		return
	}
	io.WriteString(out, "\n")
	style.writeTable(out, table)
}

func traceUDPFlowDestinationLabel(flow udpTraceFlow) string {
	if flow.Hostname == "" {
		return flow.Destination
	}
	return fmt.Sprintf("%s (%s)", flow.Destination, flow.Hostname)
}

func traceDestinationLabel(connection tcpTraceConnection) string {
	if connection.Hostname == "" {
		return connection.Destination
	}
	return fmt.Sprintf("%s (%s)", connection.Destination, connection.Hostname)
}

// traceGroup은 destination과 process를 집합으로 모은다. 목록에서 중복을 찾으면 서버 행처럼 상대가 많은
// group에서 event 수와 상대 수의 곱만큼 비교해, 긴 trace를 끝낼 때 요약이 수십 초 걸렸다.
type traceGroup struct {
	Group           string
	Server          bool
	Destinations    map[string]struct{}
	Processes       map[string]struct{}
	Events          uint64
	Tx              uint64
	Rx              uint64
	Connect         uint64
	Retransmissions uint64
	Resets          uint64
	LastEvent       string
	DNS             *traceDNSCounts
	Neighbor        *traceNeighborCounts
	HTTP            *traceHTTPCounts
	MySQL           *traceMySQLCounts
	ClickHouse      *traceClickHouseCounts
	Postgres        *tracePostgresCounts
	Redis           *traceRedisCounts
	traceTraffic
}

type traceGroupSummary struct {
	Group           string   `json:"group"`
	Server          bool     `json:"server,omitempty"`
	Destinations    []string `json:"destinations,omitempty"`
	Processes       []string `json:"processes,omitempty"`
	Events          uint64   `json:"events"`
	Rate            float64  `json:"rate_per_second"`
	Tx              uint64   `json:"tx"`
	Rx              uint64   `json:"rx"`
	Connect         uint64   `json:"connect"`
	Retransmissions *uint64  `json:"retransmissions"`
	Resets          *uint64  `json:"resets"`
	LastEvent       string   `json:"last_event,omitempty"`
	// DNS는 DNS group에만 있다. TCP와 UDP group의 JSON에는 나오지 않는다.
	DNS *traceDNSCounts `json:"dns,omitempty"`
	// Neighbor는 ARP와 NDP group에만, HTTP는 HTTP group에만 있다.
	Neighbor *traceNeighborCounts `json:"neighbor,omitempty"`
	HTTP     *traceHTTPCounts     `json:"http,omitempty"`
	MySQL    *traceMySQLCounts    `json:"mysql,omitempty"`
	// ClickHouse는 ClickHouse group에만 있다.
	ClickHouse *traceClickHouseCounts `json:"clickhouse,omitempty"`
	// Postgres와 Redis는 그 protocol의 group에만 있다.
	Postgres *tracePostgresCounts `json:"postgres,omitempty"`
	Redis    *traceRedisCounts    `json:"redis,omitempty"`
	traceTraffic
}

type traceGroupReport struct {
	Protocol   string              `json:"protocol"`
	Side       string              `json:"side,omitempty"`
	GroupBy    string              `json:"group_by"`
	DurationMS int64               `json:"duration_ms"`
	Events     uint64              `json:"events"`
	Rate       float64             `json:"rate_per_second"`
	LostEvents uint64              `json:"lost_events"`
	Groups     []traceGroupSummary `json:"groups"`
	traceTraffic
}

// traceAggregate는 trace가 끝난 뒤 보여 줄 요약을 event가 올 때마다 쌓는다. event를 모두 두면 긴 trace에서
// 메모리가 event 수만큼 늘었다. view가 빈 문자열이면 protocol의 기본 요약을, 아니면 그 group 요약을 쌓는다.
type traceAggregate struct {
	summary traceSummarizer
	groups  map[string]*traceGroupSummarizer
}

func newTraceAggregate(protocol string, views ...string) *traceAggregate {
	aggregate := &traceAggregate{groups: make(map[string]*traceGroupSummarizer)}
	for _, view := range views {
		if view == "" {
			aggregate.summary = traceProtocols[protocol].newSummarizer()
			continue
		}
		aggregate.groups[view] = newTraceGroupSummarizer(protocol, view)
	}
	return aggregate
}

func (aggregate *traceAggregate) printGroupReport(report traceGroupReport, summary captureSummary, duration time.Duration) {
	if report.Protocol == "tcp" && aggregate.summary != nil {
		tcp := aggregate.summary.summarize(summary, duration).(tcpTraceReport)
		printTCPTraceFindings(os.Stdout, newTraceSummaryStyle(os.Stdout), tcp.groups, tcp.traceOS)
	}
	printTraceGroupReport(report)
}

func (aggregate *traceAggregate) observe(event captureEvent) {
	if event.TLSNotice != "" {
		return
	}
	if event.Update {
		if event.Protocol == "http" && aggregate.summary != nil {
			aggregate.summary.observe(event)
		}
		for _, groups := range aggregate.groups {
			groups.observe(event)
		}
		return
	}
	if aggregate.summary != nil {
		aggregate.summary.observe(event)
	}
	for _, groups := range aggregate.groups {
		groups.observe(event)
	}
}

func summarizeTraceGroups(protocol, groupBy string, events []captureEvent, summary captureSummary, duration time.Duration, process, destination string) traceGroupReport {
	summarizer := newTraceGroupSummarizer(protocol, groupBy)
	for _, event := range events {
		if traceProtocol(event) != protocol || !traceEventMatches(event, process, destination) {
			continue
		}
		summarizer.observe(event)
	}
	return summarizer.report(summary, duration)
}

// traceGroupLimit는 보기 하나가 두는 그룹 수의 상한이다. path에 ID가 들어 있으면 요청마다 그룹이 생겨, 2026-11에
// 요청마다 다른 path를 보낸 측정에서 trace http --stats-only가 25초 만에 467MB를 썼다. 상한을 넘은 뒤 처음 보는 값은
// traceGroupOther 행에 더한다.
const traceGroupLimit = 10000

const traceGroupOther = "(other)"

type traceGroupSummarizer struct {
	protocol string
	side     string
	// mixedSides는 두 쪽의 event를 모두 본 것이다. 그러면 보고서의 쪽을 비운다.
	mixedSides bool
	groupBy    string
	groups     map[string]*traceGroup
	events     uint64
	traffic    traceTraffic
}

func newTraceGroupSummarizer(protocol, groupBy string) *traceGroupSummarizer {
	return &traceGroupSummarizer{protocol: protocol, groupBy: groupBy, groups: make(map[string]*traceGroup)}
}

func (summarizer *traceGroupSummarizer) observe(event captureEvent) {
	if event.TLSNotice != "" {
		return
	}
	if event.Update {
		if event.Protocol != "http" {
			return
		}
		_, mapKey, server := traceGroupIdentity(event, summarizer.groupBy)
		if summarizer.groups[mapKey] == nil && len(summarizer.groups) >= traceGroupLimit {
			_, mapKey = traceGroupOtherKey(server)
		}
		if group := summarizer.groups[mapKey]; group != nil {
			group.traceTraffic.observeHTTP(event)
			summarizer.traffic.observeHTTP(event)
		}
		return
	}
	// socket event는 한 trace에 두 쪽이 섞인다. 보고서의 쪽은 dns와 http에만 있고, 두 쪽이 섞인 http trace에는 없다.
	if event.Side != "" && traceProtocol(event) != "socket" {
		if summarizer.side == "" && !summarizer.mixedSides {
			summarizer.side = event.Side
		} else if summarizer.side != event.Side {
			summarizer.side, summarizer.mixedSides = "", true
		}
	}
	key, mapKey, server := traceGroupIdentity(event, summarizer.groupBy)
	group := summarizer.groups[mapKey]
	if group == nil && len(summarizer.groups) >= traceGroupLimit {
		key, mapKey = traceGroupOtherKey(server)
		group = summarizer.groups[mapKey]
	}
	if group == nil {
		group = &traceGroup{Group: key, Server: server, Destinations: map[string]struct{}{}, Processes: map[string]struct{}{}}
		summarizer.groups[mapKey] = group
	}
	observeTraceGroup(group, event)
	// event 보기는 질의를 dns_query 행에, 응답을 결과 행에 둔다. 응답이 답한 질의를 dns_query 행에서 빼지 않으면
	// 그 행의 질의가 모두 응답 없음으로 보인다. 다른 보기는 질의와 응답이 같은 행에 들어간다.
	if summarizer.groupBy == traceGroupByEvent && event.Answered > 0 {
		if queries := summarizer.groups[traceDNSQueryEvent]; queries != nil && queries.DNS != nil {
			queries.DNS.answered += event.Answered
		}
		requestKey := traceHTTPRequestEvent
		if event.MySQL != nil {
			requestKey = mysqlEventPrefix + event.MySQL.Command
		}
		if event.ClickHouse != nil {
			requestKey = clickHouseEventPrefix + event.ClickHouse.Command
		}
		// PostgreSQL 요청은 connect만 postgres_connect이고 나머지 명령은 모두 postgres_query다.
		if event.Postgres != nil {
			requestKey = postgresEventQuery
			if event.Postgres.Command == postgresCommandConnect {
				requestKey = postgresEventConnect
			}
		}
		if event.Redis != nil {
			requestKey = redisEventCommand
		}
		if server {
			requestKey += "\x00server"
		}
		if requests := summarizer.groups[requestKey]; requests != nil && requests.HTTP != nil {
			requests.HTTP.answered += event.Answered
		}
		if requests := summarizer.groups[requestKey]; requests != nil && requests.MySQL != nil {
			requests.MySQL.answered += event.Answered
		}
		if requests := summarizer.groups[requestKey]; requests != nil && requests.ClickHouse != nil {
			requests.ClickHouse.answered += event.Answered
		}
		if requests := summarizer.groups[requestKey]; requests != nil && requests.Postgres != nil {
			requests.Postgres.answered += event.Answered
		}
		if requests := summarizer.groups[requestKey]; requests != nil && requests.Redis != nil {
			requests.Redis.answered += event.Answered
		}
	}
	summarizer.events++
	summarizer.traffic.observe(event)
	summarizer.traffic.observeHTTP(event)
}

func traceGroupOtherKey(server bool) (key, mapKey string) {
	if server {
		return traceGroupOther, traceGroupOther + "\x00server"
	}
	return traceGroupOther, traceGroupOther
}

func traceGroupIdentity(event captureEvent, groupBy string) (key, mapKey string, server bool) {
	key, server = traceGroupKey(event, groupBy)
	if traceBothSides(event.Protocol) && event.Side == traceServerSide {
		server = true
	}
	mapKey = key
	if server {
		mapKey += "\x00server"
	}
	return key, mapKey, server
}

func (summarizer *traceGroupSummarizer) report(summary captureSummary, duration time.Duration) traceGroupReport {
	result := traceGroupReport{Protocol: summarizer.protocol, Side: summarizer.side, GroupBy: summarizer.groupBy, DurationMS: duration.Milliseconds(), LostEvents: summary.LostEvents, Events: summarizer.events, traceTraffic: summarizer.traffic}
	result.Rate = traceGroupRate(result.Events, duration)
	result.traceTraffic.finalize(duration)
	result.Groups = make([]traceGroupSummary, 0, len(summarizer.groups))
	for _, group := range summarizer.groups {
		traffic := group.traceTraffic
		traffic.finalize(duration)
		result.Groups = append(result.Groups, traceGroupSummary{
			Group: group.Group, Server: group.Server, Destinations: slices.Sorted(maps.Keys(group.Destinations)), Processes: slices.Sorted(maps.Keys(group.Processes)),
			Events: group.Events, Rate: traceGroupRate(group.Events, duration), Tx: group.Tx, Rx: group.Rx, Connect: group.Connect,
			Retransmissions: traceObserved(group.Retransmissions), Resets: traceObserved(group.Resets), LastEvent: group.LastEvent, DNS: traceDNSGroupSummary(group.DNS), Neighbor: traceNeighborGroupSummary(group.Neighbor), HTTP: traceHTTPGroupSummary(group.HTTP), MySQL: traceMySQLGroupSummary(group.MySQL), ClickHouse: traceClickHouseGroupSummary(group.ClickHouse), Postgres: tracePostgresGroupSummary(group.Postgres), Redis: traceRedisGroupSummary(group.Redis), traceTraffic: traffic,
		})
	}
	if summarizer.groupBy == traceGroupByPort {
		sort.Slice(result.Groups, func(i, j int) bool { return tracePortGroupLess(result.Groups[i], result.Groups[j]) })
	} else {
		sort.Slice(result.Groups, func(i, j int) bool {
			left, right := result.Groups[i], result.Groups[j]
			if left.Group != right.Group {
				return left.Group < right.Group
			}
			return !left.Server && right.Server
		})
	}
	return result
}

func traceGroupKey(event captureEvent, groupBy string) (string, bool) {
	if groupBy == traceGroupByEvent {
		if event.Event == "" {
			return "-", false
		}
		return event.Event, false
	}
	if groupBy == traceGroupByProcess {
		if event.Process == "" {
			return "-", false
		}
		return event.Process, false
	}
	if groupBy == traceGroupByPath {
		if event.Path == "" {
			return "-", false
		}
		return event.Path, false
	}
	if groupBy == traceGroupBySource {
		if event.Source == "" {
			return "-", false
		}
		// source port는 연결마다 OS가 새로 고르는 ephemeral port라서, 포함하면 같은 host의 연결이
		// 모두 다른 group이 된다.
		if host, _, err := net.SplitHostPort(event.Source); err == nil {
			return host, false
		}
		return event.Source, false
	}
	if groupBy == traceGroupByPort {
		return tracePortGroupKey(event)
	}
	if event.Target != "" {
		return event.Target, false
	}
	// 서버 socket의 상대는 client마다 새 ephemeral port라서, 상대 주소로 묶으면 요청마다 행이 생긴다.
	low, high := traceEphemeralPortRange()
	if service, ok := traceServerService(event, low, high); ok {
		return service, true
	}
	if event.Destination != "" {
		return event.Destination, false
	}
	return "-", false
}

// traceEphemeralPortRange는 OS가 client socket에 고르는 port 범위다.
var traceEphemeralPortRange = sync.OnceValues(func() (int, int) {
	if low, high, ok := readEphemeralPortRange(); ok {
		return low, high
	}
	// /proc/sys를 읽지 못하는 컨테이너 등에서는 Linux 기본 범위로 판정한다.
	return 32768, 60999
})

// traceListeningPorts는 이 host에서 연결을 기다리는 TCP port다. 처음 쓸 때 한 번 읽는다.
var traceListeningPorts = sync.OnceValue(readListeningTCPPorts)

// traceServerService는 로컬 port가 ephemeral 범위 밖이고 상대 port가 범위 안이면 서버 쪽으로 보고 로컬
// 주소를 돌려준다. 양쪽 모두 범위 안(P2P)이거나 모두 밖(NTP 123↔123)이면 판정하지 않는다. TCP는 로컬 port가
// 범위 밖의 listen port이면 상대 port와 관계없이 서버 쪽이다.
func traceServerService(event captureEvent, low, high int) (string, bool) {
	local, ok := traceAddressPort(event.Source)
	if !ok {
		return "", false
	}
	peer, ok := traceAddressPort(event.Destination)
	if !ok {
		return "", false
	}
	ephemeral := func(port int) bool { return port >= low && port <= high }
	// NAT를 거친 client는 상대 port가 범위 밖일 수 있어서, 로컬 port가 이 host의 TCP listen port면 서버 쪽으로 본다.
	// 범위 안의 listen port는 빼는데, trace는 모든 network namespace를 보고 다른 namespace의 client가 같은 port를 쓸 수 있다.
	if traceProtocol(event) == "tcp" && !ephemeral(local) && traceListeningPorts()[local] {
		return event.Source, true
	}
	if ephemeral(local) || !ephemeral(peer) {
		return "", false
	}
	return event.Source, true
}

// tracePortGroupKey는 상대의 서비스 포트로 묶는다. 서버 socket은 상대 포트가 client마다 달라서 로컬 포트로 묶는다.
func tracePortGroupKey(event captureEvent) (string, bool) {
	low, high := traceEphemeralPortRange()
	if service, ok := traceServerService(event, low, high); ok {
		port, _ := traceAddressPort(service)
		return strconv.Itoa(port), true
	}
	if port, ok := traceAddressPort(event.Destination); ok {
		return strconv.Itoa(port), false
	}
	return "-", false
}

// tracePortGroupLess는 포트를 숫자 순서로 놓는다. 문자열 순서면 443이 3478 뒤에 온다.
func tracePortGroupLess(left, right traceGroupSummary) bool {
	leftPort, leftErr := strconv.Atoi(left.Group)
	rightPort, rightErr := strconv.Atoi(right.Group)
	if (leftErr == nil) != (rightErr == nil) {
		return leftErr != nil
	}
	if leftPort != rightPort {
		return leftPort < rightPort
	}
	return !left.Server && right.Server
}

func traceAddressPort(address string) (int, bool) {
	_, port, err := net.SplitHostPort(address)
	if err != nil {
		return 0, false
	}
	value, err := strconv.Atoi(port)
	return value, err == nil && value > 0
}

func observeTraceGroup(group *traceGroup, event captureEvent) {
	group.Events++
	if event.Destination != "" {
		group.Destinations[event.Destination] = struct{}{}
	}
	if event.Process != "" {
		group.Processes[event.Process] = struct{}{}
	}
	switch event.Event {
	case "udp_send":
		group.Tx += traceEventPackets(event)
	case "udp_receive":
		group.Rx += traceEventPackets(event)
	case "tcp_connect", "tcp_accept", "socket_connect", "socket_accept":
		group.Connect++
	case "tcp_retransmit":
		group.Retransmissions++
	case "tcp_send_reset", "tcp_receive_reset":
		group.Resets++
	}
	switch event.Protocol {
	case "dns":
		if group.DNS == nil {
			group.DNS = &traceDNSCounts{}
		}
		group.DNS.observe(event)
	case "arp", "ndp":
		if group.Neighbor == nil {
			group.Neighbor = &traceNeighborCounts{}
		}
		group.Neighbor.observe(event)
	case "http":
		if group.HTTP == nil {
			group.HTTP = &traceHTTPCounts{}
		}
		group.HTTP.observe(event)
	case "mysql":
		if group.MySQL == nil {
			group.MySQL = &traceMySQLCounts{}
		}
		group.MySQL.observe(event)
	case "clickhouse":
		if group.ClickHouse == nil {
			group.ClickHouse = &traceClickHouseCounts{}
		}
		group.ClickHouse.observe(event)
	case "postgres":
		if group.Postgres == nil {
			group.Postgres = &tracePostgresCounts{}
		}
		group.Postgres.observe(event)
	case "redis":
		if group.Redis == nil {
			group.Redis = &traceRedisCounts{}
		}
		group.Redis.observe(event)
	}
	group.traceTraffic.observe(event)
	group.traceTraffic.observeHTTP(event)
	group.LastEvent = event.Event
}

func traceGroupRate(events uint64, duration time.Duration) float64 {
	seconds := duration.Seconds()
	if seconds <= 0 {
		return float64(events)
	}
	return float64(events) / seconds
}

func traceGroupDisplayValue(groupBy string, group traceGroupSummary) string {
	// source와 event group에는 destination이 여럿 섞이므로 첫 destination 하나만 붙이면 그 group이 한 곳으로만
	// 간 것처럼 보인다. target group은 이름이 가리키는 주소를 보여 주려고 괄호를 붙인다. port group은 상대가
	// 하나면 그 주소를, 여럿이면 상대 수를 붙인다.
	if group.Server {
		// 서버 행의 destination은 client port들이라, 하나만 붙이면 한 client만 쓴 것처럼 보인다.
		return group.Group + traceServerSuffix
	}
	if group.DNS != nil {
		// DNS event의 destination은 DNS 서버라서 이름 뒤에 붙이면 그 이름이 가리키는 주소처럼 읽힌다.
		return group.Group
	}
	if groupBy == traceGroupByPort && group.Group == "-" {
		return group.Group
	}
	if groupBy == traceGroupByPort && len(group.Destinations) > 1 {
		return fmt.Sprintf("%s (%d peers)", group.Group, len(group.Destinations))
	}
	if (groupBy != traceGroupByTarget && groupBy != traceGroupByPort) || len(group.Destinations) == 0 || group.Destinations[0] == group.Group {
		return group.Group
	}
	return fmt.Sprintf("%s (%s)", group.Group, group.Destinations[0])
}

func traceGroupLabel(groupBy string) string {
	return strings.ToUpper(groupBy)
}

func printTraceGroupReport(report traceGroupReport) {
	out := os.Stdout
	style := newTraceSummaryStyle(out)
	title := strings.ToUpper(report.Protocol)
	if report.Side == traceServerSide {
		title += " server"
	}
	style.line(out, style.title(fmt.Sprintf("%s trace grouped by %s", title, report.GroupBy), (time.Duration(report.DurationMS)*time.Millisecond).String()))
	io.WriteString(out, "\n")
	style.fields(out, "", "Events", strconv.FormatUint(report.Events, 10), report.GroupBy+" groups", strconv.Itoa(len(report.Groups)), "Event rate", fmt.Sprintf("%.1f/s", report.Rate))
	if !report.hideTraffic() {
		style.fields(out, "", "TX", traceBytes(report.TXBytes), "RX", traceBytes(report.RXBytes), "Total", traceBytes(report.TotalBytes), "Traffic rate", traceTrafficRate(report.traceTraffic))
	}
	if report.Protocol == "arp" || report.Protocol == "ndp" {
		style.fields(out, "", "Lost events", traceNeighborLost(report.LostEvents))
	} else {
		style.fields(out, "", "Lost events", strconv.FormatUint(report.LostEvents, 10))
	}
	if len(report.Groups) == 0 {
		return
	}
	columns := traceProtocols[report.Protocol].groupColumns
	titles := []string{traceGroupLabel(report.GroupBy), "EVENTS", "EVENT/s"}
	if !report.hideTraffic() {
		titles = append(titles, "TX", "RX", "TOTAL", "B/s", "Mbps")
	}
	for _, column := range columns {
		titles = append(titles, column.reportTitle)
	}
	table := traceTable{titles: append(titles, "LAST")}
	for _, group := range report.Groups {
		values := []string{traceGroupDisplayValue(report.GroupBy, group), strconv.FormatUint(group.Events, 10), fmt.Sprintf("%.1f", group.Rate)}
		if !report.hideTraffic() {
			values = append(values, traceBytes(group.TXBytes), traceBytes(group.RXBytes), traceBytes(group.TotalBytes), traceBytes(uint64(group.BytesPerSecond)), fmt.Sprintf("%.3f", group.MegabitsPerSecond))
		}
		// 문제를 세는 열은 live 화면의 group 행과 같은 색이다.
		colors := make([]string, len(values), len(values)+len(columns)+1)
		for _, column := range columns {
			value := column.value(group)
			values = append(values, value)
			color := ""
			if traceSummaryCount(value) > 0 {
				color = traceGroupColumnSeverity[column.screenTitle]
			}
			colors = append(colors, color)
		}
		colors = append(colors, traceEventSeverity(captureEvent{Protocol: report.Protocol, Event: group.LastEvent}))
		table.addColored(append(values, group.LastEvent), colors)
	}
	io.WriteString(out, "\n")
	style.writeTable(out, table)
}

// traceObserved는 이 platform이 관측하지 못하는 값을 nil로 바꾼다. 0으로 두면 관측한 0과 구분되지 않는다.
func traceObserved[T any](value T) *T {
	if !traceKernelEvents {
		return nil
	}
	return &value
}

func traceOptional[T any](value *T, format string) string {
	if value == nil {
		return "-"
	}
	return fmt.Sprintf(format, *value)
}

// traceEventPackets는 event 하나가 나타내는 packet 수다. eBPF event는 호출 한 번이고, counter에서 만든
// event는 구간 동안의 packet 수를 담는다.
func traceEventPackets(event captureEvent) uint64 {
	if event.Packets == 0 {
		return 1
	}
	return event.Packets
}

func traceBytes(bytes uint64) string {
	const kib = 1024
	const mib = 1024 * kib
	const gib = 1024 * mib
	if bytes >= gib {
		return fmt.Sprintf("%.1fGiB", float64(bytes)/gib)
	}
	if bytes >= mib {
		return fmt.Sprintf("%.1fMiB", float64(bytes)/mib)
	}
	if bytes >= kib {
		return fmt.Sprintf("%.1fKiB", float64(bytes)/kib)
	}
	return fmt.Sprintf("%dB", bytes)
}

func traceTrafficRate(traffic traceTraffic) string {
	return fmt.Sprintf("%.1f B/s · %.1f bps · %.3f Mbps", traffic.BytesPerSecond, traffic.BitsPerSecond, traffic.MegabitsPerSecond)
}

// traceRawWriter는 --raw의 JSON 줄을 모아서 쓴다. 줄마다 write를 부르면 한 이벤트에 시스템 호출 하나가 든다. 이벤트가 뜸해도
// 줄이 오래 남지 않게 traceRawFlushInterval마다 비운다.
type traceRawWriter struct {
	mu        sync.Mutex
	writer    *bufio.Writer
	stop      chan struct{}
	done      chan struct{}
	closeOnce sync.Once
	closeErr  error
}

const (
	traceRawFlushInterval = 200 * time.Millisecond
	traceRawGCPercent     = 400
	traceRawMemoryLimit   = 512 << 20
)

// setTraceRawGC는 --raw의 GC 설정을 건다. GOMEMLIMIT으로 더 낮은 한도를 정했으면 그 한도를 둔다. -1은 한도를 바꾸지 않고
// 읽기만 한다.
func setTraceRawGC() {
	debug.SetGCPercent(traceRawGCPercent)
	debug.SetMemoryLimit(min(debug.SetMemoryLimit(-1), traceRawMemoryLimit))
}

func newTraceRawWriter(out io.Writer) *traceRawWriter {
	raw := &traceRawWriter{writer: bufio.NewWriterSize(out, 64<<10), stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(raw.done)
		ticker := time.NewTicker(traceRawFlushInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				raw.mu.Lock()
				raw.writer.Flush()
				raw.mu.Unlock()
			case <-raw.stop:
				return
			}
		}
	}()
	return raw
}

func (raw *traceRawWriter) Write(data []byte) (int, error) {
	raw.mu.Lock()
	defer raw.mu.Unlock()
	return raw.writer.Write(data)
}

// Close는 남은 줄을 쓰고 비우는 goroutine을 멈춘다. bufio.Writer는 한 번 난 쓰기 오류를 계속 돌려주므로, 주기적으로
// 비우다 난 오류도 여기서 돌려준다. 여러 번 불러도 처음의 결과를 돌려준다.
func (raw *traceRawWriter) Close() error {
	raw.closeOnce.Do(func() {
		close(raw.stop)
		<-raw.done
		raw.mu.Lock()
		raw.closeErr = raw.writer.Flush()
		raw.mu.Unlock()
	})
	return raw.closeErr
}
