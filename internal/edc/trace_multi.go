package edc

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"
)

const traceMultiUsage = "edc trace <protocol>,<protocol>[,...] [options]"

// traceMultiProtocols는 한 수집에서 함께 볼 수 있는 protocol이다. 모두 같은 eBPF 객체의 TCP 읽기와 쓰기 hook을 쓴다.
// DB protocol은 port 필터 하나를 나눠 쓰므로 그중 하나만 고른다.
var traceMultiProtocols = []string{"http", "dns", "mysql", "postgres", "redis"}

func traceMultiProtocolList(value string) bool {
	return strings.Contains(value, ",")
}

func parseTraceMultiProtocols(value string) ([]string, error) {
	protocols := strings.Split(value, ",")
	database := ""
	for index, protocol := range protocols {
		if !slices.Contains(traceMultiProtocols, protocol) {
			return nil, errors.New(T("cli.trace.multi_protocol", protocol, strings.Join(traceMultiProtocols, ", ")))
		}
		if slices.Contains(protocols[:index], protocol) {
			return nil, errors.New(T("cli.trace.multi_duplicate", protocol))
		}
		if traceDatabaseProtocol(protocol) {
			if database != "" {
				return nil, errors.New(T("cli.trace.multi_database", database, protocol))
			}
			database = protocol
		}
	}
	return protocols, nil
}

// runTraceMulti는 trace http,postgres처럼 쉼표로 이은 protocol을 한 수집에서 보고, 끝날 때 protocol마다 기본 요약을
// 낸다. event 행과 전체 화면은 protocol마다 열이 달라 섞어 보여 줄 수 없으므로 요약만 낸다.
func runTraceMulti(args []string) int {
	protocols, err := parseTraceMultiProtocols(args[0])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	options := tcpTraceOptions{}
	set := newFlagSet("trace " + args[0])
	set.SetOutput(os.Stderr)
	durationFlagVar(set, &options.duration, "duration", 0, T("command.trace.option.duration"))
	set.StringVar(&options.jsonPath, "json", "", T("option.json"))
	set.StringVar(&options.process, "process", "", T("command.trace.option.process"))
	set.StringVar(&options.destination, "destination", "", T("command.trace.option.destination"))
	set.BoolVar(&options.detail, "detail", false, T("command.trace.option.detail"))
	set.BoolVar(&options.detail, "d", false, T("command.trace.option.detail"))
	set.StringVar(&options.containerRef, "container", "", T("command.trace.option.container"))
	// 단일 trace처럼 받기만 한다. 묻는 단계가 없다.
	set.BoolVar(&options.yes, "yes", false, T("command.trace.option.yes"))
	if err := set.Parse(args[1:]); err != nil {
		return 2
	}
	if set.NArg() != 0 {
		fmt.Fprintln(os.Stderr, T("cli.error.no_positional", "trace "+args[0]))
		return 2
	}
	if options.duration < 0 || options.duration > maxCaptureDuration {
		fmt.Fprintln(os.Stderr, T("cli.trace.duration_range"))
		return 2
	}
	if runtime.GOOS != "linux" {
		fmt.Fprintln(os.Stderr, T("cli.trace.protocol_linux_only", args[0], runtime.GOOS))
		return 3
	}
	for _, protocol := range protocols {
		if err := traceProtocolPrerequisites(protocol); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 3
		}
	}
	if options.containerRef != "" {
		container, code, err := resolveTraceContainer(options.containerRef)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return code
		}
		options.container = container
	}
	// trace http처럼 HTTPS 평문도 본다. 외부 API 호출은 대개 TLS 안에 있다.
	if slices.Contains(protocols, "http") {
		// 요약에는 본문이 없으므로 trace http의 기본값인 --payload=all을 켜지 않는다.
		options.payloadExplicit = true
		applyTraceHTTPDefaults(&options)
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
		}
	}
	scope := options.scope(protocols[0])
	scope.protocols = protocols
	aggregates := make(map[string]*traceAggregate, len(protocols))
	for _, protocol := range protocols {
		aggregates[protocol] = newTraceAggregate(protocol, "")
		aggregates[protocol].useLocalDNS()
	}

	ctx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	started := time.Now()
	summary, err := collectTraceEventsLive(scope, options.duration, func(event captureEvent) error {
		if event.TLSNotice != "" {
			fmt.Fprintln(os.Stderr, traceTLSNoticeText(event.TLSNotice))
			return nil
		}
		aggregate, ok := aggregates[traceProtocol(event)]
		if ok && options.matches(event) {
			aggregate.observe(event)
		}
		return nil
	}, ctx.Done())
	if err != nil {
		fmt.Fprintln(os.Stderr, T("cli.trace.failed", err))
		return 1
	}
	printTraceTLSExecProblem(summary)
	traceDuration := options.duration
	if traceDuration == 0 || ctx.Err() != nil {
		traceDuration = time.Since(started)
	}
	reports := make(map[string]traceReport, len(protocols))
	for _, protocol := range protocols {
		reports[protocol] = aggregates[protocol].summary.summarize(summary, traceDuration)
	}
	if options.jsonPath != "" {
		if err := writeJSONOutput(options.jsonPath, reports); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		return 0
	}
	for index, protocol := range protocols {
		if index > 0 {
			fmt.Println()
		}
		reports[protocol].print(options.detail)
	}
	return 0
}
