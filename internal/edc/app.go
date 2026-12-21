package edc

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"time"
)

type commonOptions struct {
	jsonPath string
	timeout  time.Duration
	verbose  bool
	redact   bool
}

var runMutex sync.Mutex

func Run(args []string, version string) int {
	runMutex.Lock()
	defer runMutex.Unlock()
	loadCatalogs()
	previousLanguage := currentLanguage()
	defer setLanguage(previousLanguage)
	if len(args) > 1 && args[0] == "setup" && (args[1] == "--help" || args[1] == "-h") {
		activeLang = resolveLanguage(os.Getenv(languageEnv), readConfigLanguageAt(configPath()))
		printCommandHelp(os.Stdout, "setup")
		return 0
	}
	if len(args) > 0 && args[0] == "setup" {
		activeLang = resolveLanguage(os.Getenv(languageEnv), readConfigLanguageAt(configPath()))
		return runSetup(args[1:])
	}
	// Claude Code와 Codex가 부르는 hook과 statusline은 설정을 쓰지 않으므로 설정 파일을 읽기 전에 실행한다.
	// 설정 오류로 2를 내면 Claude Code가 UserPromptSubmit에서 사용자의 입력을 막는다.
	if len(args) > 1 && args[0] == "ai" && (args[1] == "hook" || args[1] == "statusline") {
		activeLang = resolveLanguage(os.Getenv(languageEnv), readConfigLanguageAt(configPath()))
		return runAI(args[1:], version)
	}
	config, err := loadConfigAt(configPath())
	if err != nil {
		activeLang = resolveLanguage(os.Getenv(languageEnv), readConfigLanguageAt(configPath()))
		fmt.Fprintln(os.Stderr, T("cli.config.invalid", configError(configReadPath(configPath()), err)))
		return 2
	}
	activeLang = resolveLanguage(os.Getenv(languageEnv), config.Lang)
	previousConfig := activeConfig
	activeConfig = config
	defer func() { activeConfig = previousConfig }()
	if len(args) == 0 {
		printHelp(os.Stdout, version)
		return 0
	}
	if len(args) > 2 && args[0] == "history" && args[1] == "prune" && helpRequested(args[2:]) {
		printHistoryPruneHelp(os.Stdout)
		return 0
	}
	if len(args) > 2 && args[0] == "trace" && helpRequested(args[2:]) && printTraceSubHelp(os.Stdout, args[1]) {
		return 0
	}
	// `edc <command> [subcommand] ... --help`는 그 명령의 edc help로 보낸다. flag의 기본 usage는 대시 하나짜리 목록이라
	// edc help와 모양이 다르다. watch는 http와 fs마다 따로 help를 그리므로 runWatch가 같은 판정으로 처리한다.
	if len(args) > 1 && args[0] != "watch" && helpRequested(args[1:]) && printCommandHelp(os.Stdout, args[0]) {
		return 0
	}
	args = normalizeJSONFlag(args)
	switch args[0] {
	case "help", "-h", "--help":
		if len(args) > 2 && args[1] == "history" && args[2] == "prune" {
			printHistoryPruneHelp(os.Stdout)
			return 0
		}
		if len(args) > 2 && args[1] == "trace" {
			if !printTraceSubHelp(os.Stdout, args[2]) {
				fmt.Fprintln(os.Stderr, T("cli.error.unknown_command", "trace "+args[2]))
				fmt.Fprintln(os.Stderr, T("cli.usage", "edc help trace <"+strings.Join(traceSubNames(), "|")+">"))
				return 2
			}
			return 0
		}
		if len(args) > 1 {
			if !printCommandHelp(os.Stdout, args[1]) {
				printUnknownCommand(os.Stderr, args[1], false)
				return 2
			}
			return 0
		}
		printHelp(os.Stdout, version)
		return 0
	case "version":
		printVersion(os.Stdout, version)
		return 0
	case "top":
		return runTop(args[1:], version)
	case "ai":
		return runAI(args[1:], version)
	case "history":
		return runHistory(args[1:])
	case "watch":
		return runWatch(args[1:])
	case "info":
		return runInfo(args[1:], version)
	case "view":
		return runView(args[1:])
	case "cat":
		return runCat(args[1:])
	case "grep":
		return runGrep(args[1:])
	case "find":
		return runFind(args[1:], version)
	case "file":
		return runFile(args[1:], version)
	case "search":
		return runSearch(args[1:])
	case "compress":
		return runCompress(args[1:])
	case "decompress":
		return runDecompress(args[1:])
	case "pack":
		return runPack(args[1:])
	case "du":
		return runDu(args[1:], version)
	case "clean":
		return runClean(args[1:], version)
	case "doctor":
		return runDoctor(args[1:], version)
	case "dns":
		return runDNS(args[1:], version)
	case "tcp":
		return runTCP(args[1:], version)
	case "tls":
		return runTLS(args[1:], version)
	case "http":
		return runHTTP(args[1:], version)
	case "net":
		return runNet(args[1:], version)
	case "route":
		return runRoute(args[1:], version)
	case "change":
		return runChange(args[1:], version)
	case "disk":
		return runDisk(args[1:], version)
	case "where":
		return runWhere(args[1:], version)
	case "listen":
		return runListen(args[1:], version)
	case "audit":
		return runAudit(args[1:], version)
	case "svc":
		return runSvc(args[1:], version)
	case "jobs":
		return runJobs(args[1:], version)
	case "proc":
		return runProc(args[1:], version)
	case "ctr":
		return runCtr(args[1:], version)
	case "changes":
		return runChanges(args[1:], version)
	case "check":
		return runCheck(args[1:], version)
	case "events":
		return runEvents(args[1:], version)
	case "quality":
		return runQuality(args[1:], version)
	case "capture":
		return runCapture(args[1:])
	case "trace":
		return runTrace(args[1:])
	case "snapshot":
		return runSnapshot(args[1:], version)
	case "report":
		return runReport(args[1:])
	case "log":
		return runLog(args[1:])
	case "remote":
		return runRemote(args[1:], version)
	case "tunnel":
		return runTunnel(args[1:], version)
	case "agents":
		return runAgents(args[1:])
	case "shell":
		return runShell(args[1:])
	case "completion":
		return runCompletion(args[1:])
	case "alias":
		return runAlias(args[1:])
	case "update":
		return runUpdate(args[1:], version)
	default:
		printUnknownCommand(os.Stderr, args[0], true)
		return 2
	}
}

func runDoctor(args []string, version string) int {
	options := configuredCommon(15 * time.Second)
	set := newFlagSet("doctor")
	set.SetOutput(os.Stderr)
	bindCommon(set, &options)
	profile := set.String("profile", configuredString(activeConfig.Defaults.Doctor.Profile, "default"), T("command.doctor.option.profile"))
	allIPs := set.Bool("all-ips", false, T("command.doctor.option.all_ips"))
	if err := set.Parse(args); err != nil {
		return 2
	}
	// flag를 먼저 검사한다. 값을 물어본 뒤에 flag 오류로 끝내면 사용자가 헛되이 입력한다.
	if *profile != "default" && *profile != "full" {
		fmt.Fprintln(os.Stderr, T("cli.error.profile_value"))
		return 2
	}
	timeoutFlagSet := false
	set.Visit(func(visited *flag.Flag) {
		if visited.Name == "timeout" {
			timeoutFlagSet = true
		}
	})
	options.timeout = doctorTimeout(*profile, timeoutFlagSet, options.timeout)
	input := set.Arg(0)
	if set.NArg() == 0 {
		values, ok := promptMissingArgs("edc doctor", T("cli.prompt.target"))
		if !ok {
			fmt.Fprintln(os.Stderr, T("cli.usage", "edc doctor [options] <host|URL>"))
			return 2
		}
		input = values[0]
	} else if set.NArg() != 1 {
		fmt.Fprintln(os.Stderr, T("cli.usage", "edc doctor [options] <host|URL>"))
		return 2
	}
	host, address, rawURL, err := normalizeTarget(input)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	started := time.Now()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	deadline, cancelDeadline := context.WithTimeout(ctx, options.timeout)
	defer cancelDeadline()
	dnsResult := sync.OnceValue(func() Result { return probeDNS(deadline, host) })
	probes := []doctorProbe{
		{name: "net.interfaces", run: func(context.Context) Result { return probeInterfaces() }},
		{name: "net.route", run: func(ctx context.Context) Result { return probeRoute(ctx, host) }},
		{name: "dns.config", run: probeDNSConfig},
		{name: "dns.lookup", run: func(context.Context) Result { return dnsResult() }},
		{name: "net.ping", run: func(ctx context.Context) Result { return probePing(ctx, host) }},
		{name: "tcp.check", run: func(ctx context.Context) Result { return probeTCP(ctx, address) }},
		{name: "tls.check", run: func(ctx context.Context) Result {
			if strings.HasPrefix(rawURL, "http://") {
				return unsupported("tls.check", T("cli.doctor.tls_skipped_for_http"))
			}
			return probeTLS(ctx, address, host)
		}},
		{name: "http.check", run: func(ctx context.Context) Result {
			return probeHTTPWithOptions(ctx, rawURL, httpCheckOptions{detail: doctorHTTPDetail(options.verbose)})
		}},
		{name: listenProbeID, run: func(ctx context.Context) Result { return probeListen(ctx, defaultListenFamilies()) }},
	}
	if *profile == "full" {
		probes = append(probes, doctorProbe{name: qualityProbeID, run: qualityProbe(configuredString(activeConfig.Defaults.Quality.Server, ""))})
	}
	if *allIPs {
		_, port, _ := net.SplitHostPort(address)
		probes = append(probes, doctorProbe{name: endpointProbeID, run: func(ctx context.Context) Result {
			return probeAllIPs(ctx, dnsResult(), host, port, rawURL)
		}})
	}
	target := map[string]interface{}{"input": input, "host": host, "address": address, "url": rawURL}
	if *allIPs {
		target["all_ips"] = true
	}
	if options.jsonPath == "" && liveTerminal() {
		return runDoctorLive(deadline, cancel, probes, options, version, started, input, target)
	}
	results := runParallel(deadline, doctorProbeFuncs(probes))
	return emitDoctor(options, buildReport(version, started, target, results, options.redact))
}

func runDNS(args []string, version string) int {
	if len(args) == 0 {
		choice, ok := promptMissingSubcommand("dns")
		if !ok {
			fmt.Fprintln(os.Stderr, T("cli.usage", subcommandUsage("dns")+" ..."))
			return 2
		}
		args = []string{choice}
	}
	switch args[0] {
	case "lookup":
		return runTargetProbe(args[1:], version, "dns lookup", "dns.lookup", T("cli.prompt.host"), probeDNS)
	case "config":
		return runSimple(args[1:], version, "dns config", "dns.config", probeDNSConfig)
	case "compare":
		return runDNSCompare(args[1:], version)
	default:
		fmt.Fprintln(os.Stderr, T("cli.usage", subcommandUsage("dns")+" ..."))
		return 2
	}
}

func runTCP(args []string, version string) int {
	if len(args) == 0 {
		choice, ok := promptMissingChoice("edc tcp", []string{"check", "expect", "scan"})
		if !ok {
			fmt.Fprintln(os.Stderr, T("cli.usage", tcpUsage))
			return 2
		}
		args = []string{choice}
	}
	// --wait=false는 기다리지 않는 보통 check다. 그 flag를 빼야 보통 check와 diagnose의 parse가 받는다.
	if args[0] == "check" {
		args = append([]string{"check"}, tcpCheckLongFlags(args[1:])...)
	}
	if args[0] == "check" && !tcpWaitRequested(args[1:]) {
		args = append([]string{"check"}, tcpWithoutWait(args[1:])...)
	}
	switch {
	case args[0] == "expect":
		return runTCPExpect(args[1:], version)
	case args[0] == "scan":
		return runTCPScan(args[1:], version)
	case args[0] != "check":
		fmt.Fprintln(os.Stderr, T("cli.usage", tcpUsage))
		return 2
	// --identify와 --debug는 보통 check에만 있다. -w나 diagnose로 넘어가면 그쪽 parse가 모르는 flag라고만 해서 이유를 따로 알린다.
	case (hasValueFlag(args[1:], "identify") || hasValueFlag(args[1:], "debug") || hasBoolFlag(args[1:], "vv") || hasBoolFlag(args[1:], "vvv")) &&
		(tcpWaitRequested(args[1:]) || hasBoolFlag(args[1:], "diagnose") || hasValueFlag(args[1:], "count") || hasValueFlag(args[1:], "interval") || hasValueFlag(args[1:], "peer")):
		fmt.Fprintln(os.Stderr, T("cli.error.tcp_identify_conflict"))
		return 2
	// -w는 연결될 때까지 기다린다. -c, -i와 함께 쓰면 그 flag를 모르는 wait 쪽 parse가 오류를 낸다.
	case tcpWaitRequested(args[1:]):
		return runTCPWait(args[1:], version)
	// -c, -i, --peer는 diagnose에만 있는 값이다. 주면 반복하거나 양쪽을 함께 보라는 뜻이므로 diagnose로 실행한다.
	case hasBoolFlag(args[1:], "diagnose") || hasValueFlag(args[1:], "count") || hasValueFlag(args[1:], "interval") || hasValueFlag(args[1:], "peer"):
		return runTCPDiagnose(args[1:], version)
	}
	identify, debug, verbose := identifyFlag{on: true}, debugFlag{}, false
	var debugShort, debugRaw bool
	flags := probeFlags{prompt: T("cli.prompt.host_port"), bind: func(set *flag.FlagSet) {
		set.Var(&identify, "identify", T("command.tcp.option.identify"))
		set.Var(&debug, "debug", T("command.tcp.option.debug"))
		set.BoolVar(&debugShort, "vv", false, T("command.tcp.option.debug"))
		set.BoolVar(&debugRaw, "vvv", false, T("command.tcp.option.debug_raw"))
	}, parsed: func(options commonOptions) error {
		verbose = options.verbose
		if debugShort {
			debug.on = true
		}
		if debugRaw {
			debug = debugFlag{on: true, raw: true}
		}
		return nil
	}}
	return runTargetProbeWithFlags(args[1:], version, "tcp check", "tcp.check", flags, func(ctx context.Context, target string) Result {
		if _, _, err := net.SplitHostPort(target); err != nil {
			return resultFromError("tcp.check", time.Now(), "input", errors.New(T("cli.error.host_port_required", target)))
		}
		return checkTCPWithProtocol(ctx, target, identify, debug, verbose)
	})
}

const tcpUsage = "edc tcp <check|expect|scan>"

// tcpCheckShortFlags는 tcp check가 받는 짧은 이름과 그 긴 이름이다.
var tcpCheckShortFlags = map[string]string{"c": "count", "i": "interval", "t": "timeout"}

// tcpCheckLongFlags는 -c, -i, -t를 긴 이름으로 바꾼다. 반복 여부를 긴 이름으로 판단하고 보통 check, -w, diagnose가
// 같은 이름을 parse하므로, 갈래를 나누기 전에 한 번 바꾼다.
func tcpCheckLongFlags(args []string) []string {
	converted := make([]string, 0, len(args))
	for index, arg := range args {
		if arg == "--" {
			return append(converted, args[index:]...)
		}
		trimmed := strings.TrimLeft(arg, "-")
		if dashes := len(arg) - len(trimmed); dashes == 1 || dashes == 2 {
			name, value, hasValue := strings.Cut(trimmed, "=")
			if long, ok := tcpCheckShortFlags[name]; ok {
				arg = "--" + long
				if hasValue {
					arg += "=" + value
				}
			}
		}
		converted = append(converted, arg)
	}
	return converted
}

// hasBoolFlag는 flag 해석 전에 bool flag가 켜졌는지 본다. 켜지면 flag 묶음이 다른 명령으로 넘기기 때문이다.
func hasBoolFlag(args []string, name string) bool {
	for _, arg := range args {
		if arg == "--" {
			return false
		}
		trimmed := strings.TrimLeft(arg, "-")
		if len(trimmed) == len(arg) || len(arg)-len(trimmed) > 2 {
			continue
		}
		if trimmed == name || trimmed == name+"=true" || trimmed == name+"=1" {
			return true
		}
	}
	return false
}

// hasValueFlag는 flag 해석 전에 값을 받는 flag가 있는지 본다. "--name value"와 "--name=value"를 모두 받는다.
func hasValueFlag(args []string, name string) bool {
	for _, arg := range args {
		if arg == "--" {
			return false
		}
		trimmed := strings.TrimLeft(arg, "-")
		if len(trimmed) == len(arg) || len(arg)-len(trimmed) > 2 {
			continue
		}
		if trimmed == name || strings.HasPrefix(trimmed, name+"=") {
			return true
		}
	}
	return false
}

func runTLS(args []string, version string) int {
	if len(args) == 0 {
		choice, ok := promptMissingChoice("edc tls", []string{"check"})
		if !ok {
			fmt.Fprintln(os.Stderr, T("cli.usage", "edc tls check [--min-days N] <host:port>"))
			return 2
		}
		args = []string{choice}
	}
	if args[0] != "check" {
		fmt.Fprintln(os.Stderr, T("cli.usage", "edc tls check [--min-days N] <host:port>"))
		return 2
	}
	minDays := configuredInt(activeConfig.Defaults.TLS.MinDays, 0)
	flags := probeFlags{
		bind: func(set *flag.FlagSet) {
			set.IntVar(&minDays, "min-days", minDays, T("command.tls.option.min_days"))
		},
		check: func() error {
			if minDays < 0 {
				return errors.New(T("cli.error.min_days_range"))
			}
			return nil
		},
		prompt: T("cli.prompt.host_port"),
	}
	return runTargetProbeWithFlags(args[1:], version, "tls check", "tls.check", flags, func(ctx context.Context, target string) Result {
		host, _, err := net.SplitHostPort(target)
		if err != nil {
			return resultFromError("tls.check", time.Now(), "input", errors.New(T("cli.error.host_port_required", target)))
		}
		return probeTLSWithOptions(ctx, target, host, tlsCheckOptions{minDays: minDays})
	})
}

func runHTTP(args []string, version string) int {
	if len(args) == 0 {
		choice, ok := promptMissingChoice("edc http", []string{"check"})
		if !ok {
			fmt.Fprintln(os.Stderr, T("cli.usage", "edc http check [--expect-status N] <URL>"))
			return 2
		}
		args = []string{choice}
	}
	if args[0] != "check" {
		fmt.Fprintln(os.Stderr, T("cli.usage", "edc http check [--expect-status N] <URL>"))
		return 2
	}
	expectStatus := configuredInt(activeConfig.Defaults.HTTP.ExpectStatus, 0)
	var headers httpHeaderFlags
	var bodyPath string
	detail := httpDetailHops
	flags := probeFlags{
		bind: func(set *flag.FlagSet) {
			set.IntVar(&expectStatus, "expect-status", expectStatus, T("command.http.option.expect_status"))
			set.Var(&headers, "header", T("command.http.option.header"))
			set.Var(&headers, "H", T("command.http.option.header"))
			set.StringVar(&bodyPath, "body", "", T("command.http.option.body"))
		},
		check: func() error {
			if expectStatus != 0 && (expectStatus < 100 || expectStatus > 599) {
				return errors.New(T("cli.error.expect_status_range"))
			}
			return nil
		},
		parsed: func(options commonOptions) error {
			if options.verbose {
				detail = httpDetailFull
			}
			if bodyPath == "-" && options.jsonPath == "-" {
				return errors.New(T("cli.error.body_json_stdout"))
			}
			return nil
		},
		stdoutTaken: func() bool { return bodyPath == "-" },
		prompt:      T("cli.prompt.url"),
	}
	return runTargetProbeWithFlags(args[1:], version, "http check", "http.check", flags, func(ctx context.Context, target string) Result {
		return probeHTTPWithOptions(ctx, target, httpCheckOptions{expectStatus: expectStatus, detail: detail, headers: headers.header(), bodyPath: bodyPath})
	})
}

func runNet(args []string, version string) int {
	if len(args) == 0 {
		choice, ok := promptMissingSubcommand("net")
		if !ok {
			fmt.Fprintln(os.Stderr, T("cli.usage", subcommandUsage("net")))
			return 2
		}
		args = []string{choice}
	}
	switch args[0] {
	case "interfaces":
		return runSimple(args[1:], version, "net interfaces", "net.interfaces", func(context.Context) Result { return probeInterfaces() })
	case "route":
		return runTargetProbe(args[1:], version, "net route", "net.route", T("cli.prompt.host"), probeRoute)
	case "ping":
		return runTargetProbe(args[1:], version, "net ping", "net.ping", T("cli.prompt.host"), probePing)
	case "trace":
		return runTargetProbe(args[1:], version, "net trace", "net.trace", T("cli.prompt.host"), probeTrace)
	case "mtu":
		return runNetMTU(args[1:], version)
	default:
		fmt.Fprintln(os.Stderr, T("cli.usage", subcommandUsage("net")))
		return 2
	}
}

// probeFlags는 command별 추가 flag를 공통 flag 옆에 붙이고 parse 뒤에 값을 검사한다.
type probeFlags struct {
	bind  func(*flag.FlagSet)
	check func() error
	// parsed는 공통 flag까지 읽은 뒤 불린다. -v에 따라 probe가 남길 내용이 달라지는 command가 쓴다.
	parsed func(commonOptions) error
	// stdoutTaken이 true면 probe가 stdout에 자기 data를 쓴다. 결과는 섞이지 않게 stderr로 보낸다.
	stdoutTaken func() bool
	// prompt는 target이 빠졌을 때 terminal에서 물어볼 값의 이름이다. usage의 인자 형태와 같은 말을 쓴다.
	prompt string
}

func runTargetProbe(args []string, version, name, probeID, prompt string, probe func(context.Context, string) Result) int {
	return runTargetProbeWithFlags(args, version, name, probeID, probeFlags{prompt: prompt}, probe)
}

func runTargetProbeWithFlags(args []string, version, name, probeID string, extra probeFlags, probe func(context.Context, string) Result) int {
	return runTargetProbeWithOptions(args, version, name, probeID, configuredCommon(15*time.Second), extra, probe)
}

// runTargetProbeWithOptions는 공통 옵션의 기본값을 caller가 정하는 변형이다. tcp scan처럼 15s보다 긴 예산이 기본인 probe가 쓴다.
func runTargetProbeWithOptions(args []string, version, name, probeID string, options commonOptions, extra probeFlags, probe func(context.Context, string) Result) int {
	set := newFlagSet(name)
	set.SetOutput(os.Stderr)
	bindCommon(set, &options)
	if extra.bind != nil {
		extra.bind(set)
	}
	positional, err := parseInterspersed(set, args)
	if err != nil {
		return 2
	}
	if extra.check != nil {
		if err := extra.check(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
	}
	if extra.parsed != nil {
		if err := extra.parsed(options); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
	}
	input := ""
	if len(positional) > 0 {
		input = positional[0]
	}
	if len(positional) == 0 && extra.prompt != "" {
		values, ok := promptMissingArgs("edc "+name, extra.prompt)
		if !ok {
			fmt.Fprintln(os.Stderr, T("cli.error.one_target_required", name))
			return 2
		}
		input = values[0]
	} else if len(positional) != 1 {
		fmt.Fprintln(os.Stderr, T("cli.error.one_target_required", name))
		return 2
	}
	started := time.Now()
	ctx, cancel, deadline := probeContext(options.timeout)
	defer cancel()
	defer deadline()
	target := map[string]interface{}{"input": input}
	run := func(ctx context.Context) Result { return probe(ctx, input) }
	output := os.Stdout
	if extra.stdoutTaken != nil && extra.stdoutTaken() {
		output = os.Stderr
	}
	if options.jsonPath == "" && output == os.Stdout && liveTerminal() {
		return runProbeLive(ctx, cancel, probeID, input, options, version, started, target, run)
	}
	return emitTo(output, options, buildReport(version, started, target, []Result{run(ctx)}, options.redact))
}

// flagTakesValue는 args[index]가 값을 따로 받는 flag인지다. 그 바로 뒤의 "--"는 끝 표시가 아니라 그 flag의 값이다.
func flagTakesValue(set *flag.FlagSet, args []string, index int) bool {
	if index < 0 {
		return false
	}
	arg := args[index]
	if arg == "-" || arg == "--" || !strings.HasPrefix(arg, "-") || strings.Contains(arg, "=") {
		return false
	}
	found := set.Lookup(strings.TrimLeft(arg, "-"))
	if found == nil {
		return false
	}
	boolean, ok := found.Value.(interface{ IsBoolFlag() bool })
	return !ok || !boolean.IsBoolFlag()
}

// parseInterspersed는 위치 인자 뒤에 온 flag도 읽는다. flag package는 첫 위치 인자에서 멈추므로
// `edc http check URL -v`의 -v가 두 번째 대상이 되어 실패했다. -- 뒤는 모두 위치 인자로 둔다.
func parseInterspersed(set *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	for {
		if err := set.Parse(args); err != nil {
			return nil, err
		}
		rest := set.Args()
		if consumed := len(args) - len(rest); consumed > 0 && args[consumed-1] == "--" && !flagTakesValue(set, args, consumed-2) {
			return append(positional, rest...), nil
		}
		if len(rest) == 0 {
			return positional, nil
		}
		positional = append(positional, rest[0])
		args = rest[1:]
	}
}

// normalizeJSONFlag는 값 없이 쓴 --json을 --json -로 바꿔 stdout으로 보낸다. --json이 맨 끝이거나 다음 인자가 다른 옵션일 때만이다.
// -report.json처럼 -로 시작해도 .이나 /가 들어 있으면 파일 이름으로 본다(jsonNextIsOption).
// flag package는 문자열 옵션의 다음 인자를 무엇이든 값으로 가져가서, 이 두 경우는 오류가 나거나 -v 같은 옵션을 파일 이름으로 썼다.
// --json report.json과 --json=report.json은 그대로다. -- 뒤는 edc log처럼 다른 프로그램에 넘기는 인자라 건드리지 않는다.
// grep과 search의 --json은 값이 없는 불리언이라 뒤에 -를 붙이면 검색 대상이나 질의가 된다.
func normalizeJSONFlag(args []string) []string {
	if len(args) == 0 || args[0] == "grep" || args[0] == "search" {
		return args
	}
	normalized := make([]string, 0, len(args)+1)
	for index, arg := range args {
		normalized = append(normalized, arg)
		if arg == "--" {
			return append(normalized, args[index+1:]...)
		}
		if arg != "--json" && arg != "-json" {
			continue
		}
		if index+1 == len(args) || jsonNextIsOption(args[index+1]) {
			normalized = append(normalized, "-")
		}
	}
	return normalized
}

// jsonNextIsOption은 인자가 옵션 이름 모양인지다. -v, --since, --since=1h, 옵션의 끝인 --는 옵션이고, -와 -report.json은 아니다.
// edc의 옵션 이름은 영문자로 시작하고 영문자, 숫자, -만 쓴다.
func jsonNextIsOption(arg string) bool {
	if arg == "--" {
		return true
	}
	name, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(arg, "-"), "-"), "=")
	if !strings.HasPrefix(arg, "-") || name == "" || !(name[0] >= 'a' && name[0] <= 'z' || name[0] >= 'A' && name[0] <= 'Z') {
		return false
	}
	return !strings.ContainsFunc(name, func(char rune) bool {
		return !(char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || char == '-')
	})
}

// probeContext는 사용자 취소용 cancel과 timeout을 분리해 돌려준다.
func probeContext(timeout time.Duration) (context.Context, context.CancelFunc, context.CancelFunc) {
	base, cancel := context.WithCancel(context.Background())
	ctx, deadline := context.WithTimeout(base, timeout)
	return ctx, cancel, deadline
}

func runSimple(args []string, version, name, probeID string, probe func(context.Context) Result) int {
	return runSimpleWithOptions(args, version, name, probeID, configuredCommon(15*time.Second), probeFlags{}, probe)
}

func runSimpleWithOptions(args []string, version, name, probeID string, options commonOptions, extra probeFlags, probe func(context.Context) Result) int {
	set := newFlagSet(name)
	set.SetOutput(os.Stderr)
	bindCommon(set, &options)
	if extra.bind != nil {
		extra.bind(set)
	}
	if err := set.Parse(args); err != nil {
		return 2
	}
	if extra.check != nil {
		if err := extra.check(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
	}
	if set.NArg() != 0 {
		fmt.Fprintln(os.Stderr, T("cli.error.no_positional", name))
		return 2
	}
	started := time.Now()
	ctx, cancel, deadline := probeContext(options.timeout)
	defer cancel()
	defer deadline()
	if options.jsonPath == "" && liveTerminal() {
		return runProbeLive(ctx, cancel, probeID, "", options, version, started, nil, probe)
	}
	return emit(options, buildReport(version, started, nil, []Result{probe(ctx)}, options.redact))
}

func bindCommon(set *flag.FlagSet, options *commonOptions) {
	set.StringVar(&options.jsonPath, "json", options.jsonPath, T("option.json"))
	durationFlagVar(set, &options.timeout, "timeout", options.timeout, T("option.timeout"))
	set.BoolVar(&options.verbose, "verbose", options.verbose, T("option.verbose"))
	set.BoolVar(&options.verbose, "v", options.verbose, T("option.verbose"))
	set.BoolVar(&options.redact, "redact", options.redact, T("option.redact"))
}

func emit(options commonOptions, report Report) int {
	return emitTo(os.Stdout, options, report)
}

func emitTo(output *os.File, options commonOptions, report Report) int {
	if options.jsonPath == "" {
		if isTerminal(output) && observeOutputResults(report.Results) {
			printObserveTerminal(output, report.Results, options.verbose, observeTerminalStyle(output))
		} else {
			printTerminalWithColor(output, report.Results, options.verbose, isTerminal(output) && os.Getenv("NO_COLOR") == "")
		}
	} else if err := writeJSONOutput(options.jsonPath, report); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	return exitCode(report.Results)
}

func runParallel(ctx context.Context, probes []func(context.Context) Result) []Result {
	return runParallelWith(ctx, probes, nil)
}

// runParallelWith는 probe를 병렬로 실행하고, observe가 있으면 결과가 나올 때마다 probe goroutine에서 호출한다.
func runParallelWith(ctx context.Context, probes []func(context.Context) Result, observe func(index int, result Result)) []Result {
	results := make([]Result, 0, len(probes))
	channel := make(chan Result, len(probes))
	var group sync.WaitGroup
	for index, probe := range probes {
		group.Add(1)
		go func(index int, run func(context.Context) Result) {
			defer group.Done()
			result := run(ctx)
			if observe != nil {
				observe(index, result)
			}
			channel <- result
		}(index, probe)
	}
	go func() { group.Wait(); close(channel) }()
	for result := range channel {
		results = append(results, result)
	}
	sortResults(results)
	return results
}

func runReport(args []string) int {
	usage := T("cli.usage", "edc report list [directory] | edc report show <file> | edc report diff [--json <path|->] <before> <after> | "+reportJoinUsage)
	if len(args) == 0 {
		choice, ok := promptReportCommand()
		if !ok {
			fmt.Fprintln(os.Stderr, usage)
			return 2
		}
		args = []string{choice}
	}
	switch args[0] {
	case "list":
		if len(args) > 2 {
			fmt.Fprintln(os.Stderr, usage)
			return 2
		}
		directory := "."
		if len(args) == 2 {
			directory = args[1]
		}
		if err := listReports(os.Stdout, directory); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		return 0
	case "show":
		if len(args) == 1 {
			values, ok := promptReportPaths("edc report show",
				[]string{T("cli.prompt.report_title")}, []string{T("cli.prompt.report_label")})
			if !ok {
				fmt.Fprintln(os.Stderr, usage)
				return 2
			}
			return runReportShow(values[0])
		}
		if len(args) != 2 {
			fmt.Fprintln(os.Stderr, usage)
			return 2
		}
		return runReportShow(args[1])
	case "diff":
		return runReportDiff(args[1:])
	case "join":
		return runReportJoin(args[1:])
	default:
		fmt.Fprintln(os.Stderr, usage)
		return 2
	}
}

// doctorHTTPDetail은 doctor의 http probe가 남길 내용이다. 기본 화면은 probe마다 한 줄을 고쳐 쓰므로
// redirect 경로는 -v에서만 붙인다.
func doctorHTTPDetail(verbose bool) httpDetail {
	if verbose {
		return httpDetailFull
	}
	return httpDetailOff
}
