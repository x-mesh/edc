package edc

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// check는 지금 고장 난 곳을 한 번에 훑는 읽기 전용 점검이다. 원천은 info, svc, ctr, events의 수집기를 그대로 쓰고
// 판정만 여기서 한다. NIC drop처럼 부팅 뒤 누적된 카운터는 한 번 읽어서는 지금의 문제인지 알 수 없어, 1초 간격으로 두 번
// 읽어 늘었는지만 본다.

// checkKernelWindow는 커널 장애 신호를 찾는 범위다. 지금의 장애를 보려는 것이라 events의 기본 창보다 좁다.
const checkKernelWindow = time.Hour

// checkNamesShown은 요약에 이름을 적는 항목 수다. 나머지는 개수로 적고 근거에서 본다.
const checkNamesShown = 5

// checkEvidenceLines는 근거에 적는 줄 수다.
const checkEvidenceLines = 10

// checkUsageLimits는 conntrack, TCP memory, file handle처럼 한도에 닿으면 새 연결이나 파일 열기가 실패하는 값의 기준이다.
var checkUsageLimits = topThreshold{warn: 80, danger: 90}

// checkUnlimitedFileHandles 이상인 fs.file-max는 한도가 없는 것과 같다. systemd 240부터 기본값을 LONG_MAX로 둔다.
const checkUnlimitedFileHandles = uint64(1) << 62

// checkLoadLimits는 load average를 core 수로 나눈 값의 기준이다. 1을 넘으면 core를 기다리는 일이 있고, 2면 일의 절반이 기다린다.
// edc top의 색 기준(0.7과 1)보다 높게 둔다. 작업 중인 개발 호스트는 1을 자주 넘어서, 그 기준으로는 늘 실패한다.
var checkLoadLimits = topThreshold{warn: 1, danger: 2}

// checkMemoryLimits는 MemAvailable이 전체에서 차지하는 비율의 하한이다. 이보다 낮으면 경고와 실패다.
var checkMemoryLimits = topThreshold{warn: 10, danger: 5}

// checkRecentStop은 restart policy가 없는 container가 오류로 멈춘 것을 경고하는 기간이다. 그보다 오래된 것은 일부러 둔
// container로 본다. 개발 host에는 오래전에 멈춘 시험용 container가 많다.
const checkRecentStop = 24 * time.Hour

// checkImageFileSystems는 원래 읽기 전용인 파일 시스템이다. read-only라도 문제가 아니다.
var checkImageFileSystems = map[string]bool{"squashfs": true, "iso9660": true, "erofs": true, "cramfs": true, "udf": true}

// checkPolicy는 설정의 [check] 표를 판정에 쓰는 모양으로 바꾼 것이다. 설정에 없는 기준은 기본값을 쓴다.
type checkPolicy struct {
	accept, acceptUnits, acceptContainers, acceptMounts, requireUnits, certPaths []string
	disk, memory, usage                                                          topThreshold
	// checks가 비어 있으면 모든 점검을 낸다. commands는 루틴의 사용자 명령이다.
	checks   []string
	commands []checkCommandConfig
	// requireEndpoints는 check.endpoint가 접속해 볼 host:port다. checks가 endpoint를 빼면 패킷을 보내지 않도록 여기서 비운다.
	requireEndpoints []string
}

// newCheckPolicy는 전역 [check]에 루틴을 얹는다. 목록은 더하고, limits는 루틴에 적은 값만 바꾼다. routine이 비면 전역 값만 쓴다.
func newCheckPolicy(config checkConfig, routine string) checkPolicy {
	selected := config.Routines[routine]
	limits := func(values, global []float64, fallback topThreshold) topThreshold {
		if len(values) != 2 {
			values = global
		}
		if len(values) != 2 {
			return fallback
		}
		return topThreshold{warn: values[0], danger: values[1]}
	}
	join := func(global, own []string) []string { return append(slices.Clone(global), own...) }
	policy := checkPolicy{
		accept: join(config.Accept, selected.Accept), acceptUnits: join(config.AcceptUnits, selected.AcceptUnits),
		acceptContainers: join(config.AcceptContainers, selected.AcceptContainers), acceptMounts: join(config.AcceptMounts, selected.AcceptMounts),
		requireUnits: join(config.RequireUnits, selected.RequireUnits), certPaths: join(config.CertPaths, selected.CertPaths),
		disk:     limits(selected.Limits.Disk, config.Limits.Disk, diskLimits),
		memory:   limits(selected.Limits.MemoryAvailable, config.Limits.MemoryAvailable, checkMemoryLimits),
		usage:    limits(selected.Limits.Usage, config.Limits.Usage, checkUsageLimits),
		checks:   selected.Checks,
		commands: selected.Commands,
	}
	if len(policy.checks) == 0 || slices.Contains(policy.checks, "endpoint") {
		policy.requireEndpoints = join(config.RequireEndpoints, selected.RequireEndpoints)
	}
	return policy
}

// checkMatches는 name이 glob 하나에라도 맞는지다. 설정을 읽을 때 glob을 검사하므로 여기서 오류는 나지 않는다.
func checkMatches(patterns []string, name string) bool {
	for _, pattern := range patterns {
		if matched, _ := path.Match(pattern, name); matched {
			return true
		}
	}
	return false
}

type checkProcess struct {
	PID, PPID      int
	Command, State string
	// RSS는 process가 쓰는 memory의 byte 수다. kernel thread와 zombie는 0이다.
	RSS uint64
	// startTicks는 Linux에서 process가 시작한 시각(부팅 뒤 clock tick)이다. 다시 읽을 때 PID가 재사용됐는지 가린다.
	startTicks uint64
}

// checkLoad는 1분, 5분, 15분 load average와 core 수다.
type checkLoad struct {
	Averages [3]float64
	Cores    int
}

type checkDisk struct {
	Mount                   string
	FSType                  string
	Percent                 float64
	InodesUsed, InodesTotal uint64
	ReadOnly                bool
}

type checkNetwork struct {
	// RouteErr가 있으면 route table을 읽지 못한 것이다. route가 없다고 판정하지 않는다.
	Route    string
	RouteErr error
	DNS      infoDNS
	// Conntrack, TCPMemory, Orphans는 한도 대비 사용률이다. OK가 false면 읽지 못했거나 이 커널에 없는 값이다.
	Conntrack, TCPMemory, Orphans       float64
	ConntrackOK, TCPMemoryOK, OrphansOK bool
	// Link는 route interface의 상태이고 GatewayNeighbor는 gateway의 neighbor 상태다. 읽지 못했거나 항목이 없으면 비어 있다.
	Link            checkNetworkLink
	GatewayNeighbor string
	// CountersGrown은 두 번 읽는 사이에 늘어난 drop 카운터다. CountersSkipped는 두 번째로 읽기 전에 deadline이 온 것이다.
	CountersGrown   []string
	CountersSkipped bool
	// Tailscale은 tailscaled의 상태다. nil이면 이 호스트에 Tailscale이 없다.
	Tailscale *checkTailscale
	// Bonds는 bond마다 slave의 MII 상태와 속도다. Linux에서만 읽는다.
	Bonds []checkBond
	// NICs와 NICsBefore는 링크가 올라온 물리 NIC를 drop 카운터와 같은 간격으로 두 번 읽은 것이다. Linux에서만 읽는다.
	NICs, NICsBefore []checkNIC
	// Uptime은 carrier_changes와 수신 오류가 쌓인 기간이다. 모르면 0이다.
	Uptime time.Duration
}

// checkBackup은 마지막 Time Machine 백업이다. Configured가 false면 백업 대상이 없다.
type checkBackup struct {
	Configured bool
	Latest     time.Time
	Err        error
}

// checkBackupAge보다 오래된 백업은 경고한다. Time Machine은 한 시간마다 백업하므로 일주일은 여러 번 실패한 것이다.
const checkBackupAge = 7 * 24 * time.Hour

type checkReboot struct {
	// Err는 재부팅 표시 파일을 확인하지 못한 이유다. 없는 파일은 오류가 아니다.
	Err      error
	Flag     bool
	Packages []string
	Running  string
	Kernels  []string
	// Since는 /var/run/reboot-required가 생긴 시각이고, 그때부터 재부팅을 기다렸다. Boot는 마지막 부팅 시각이다.
	Since, Boot time.Time
}

// checkUpdates는 apt-check가 센 미적용 업데이트 수다. 수는 마지막 apt update 때 받은 목록 기준이다.
type checkUpdates struct {
	// Err는 apt-check를 실행하지 못했거나 출력을 읽지 못한 이유다.
	Err             error
	Total, Security int
	// Updated는 마지막으로 apt update가 성공한 시각이다. stamp 파일이 없으면 비어 있다.
	Updated time.Time
}

// checkSources는 점검이 읽는 원천이다. 테스트는 함수들을 가짜로 넣는다.
type checkSources struct {
	services    func(ctx context.Context) ([]svcListItem, error)
	processes   func() ([]checkProcess, error)
	load        func() (checkLoad, error)
	memory      func() (infoMemory, error)
	disks       func() ([]checkDisk, error)
	kernel      func(ctx context.Context, since time.Duration) eventsFacts
	clock       func() *infoClock
	network     func(ctx context.Context) checkNetwork
	containers  func(ctx context.Context) ([]ctrListItem, error)
	fileHandles func() (*infoFileHandles, error)
	reboot      func() checkReboot
	updates     func(ctx context.Context) checkUpdates
	storage     func(ctx context.Context) checkStorage
	// certs는 인증서 파일을 읽는다. certPaths는 설정의 cert_paths이고 runCheck가 정책에서 채운다.
	certs     func(extra []string) checkCerts
	certPaths []string
	// endpoints는 requireEndpoints에 TCP로 접속해 본다. 유일하게 패킷을 보내는 원천이라 대상이 있을 때만 부른다.
	endpoints        func(ctx context.Context, addresses []string) []checkEndpointOutcome
	requireEndpoints []string
	// thermal은 macOS의 thermal pressure 단계(0~4)이고 backup은 마지막 Time Machine 백업이다. Linux에는 없다.
	thermal func() (int, error)
	backup  func() checkBackup
	// memoryPressure는 macOS의 memory pressure 단계다. nil이면 MemAvailable의 비율로 판정한다.
	memoryPressure func() (topMemoryPressure, error)
	// serviceNext는 unit 하나를 더 볼 명령의 형식이다. 비어 있으면 edc svc를 쓴다. kernelNext는 커널 신호를 더 볼 명령이다.
	serviceNext, kernelNext string
	// configSafe는 사용자 명령을 실행해도 되는 설정 파일인지 본다. runCommand는 명령 하나를 실행한다.
	configSafe func() error
	runCommand func(ctx context.Context, command checkCommandConfig) checkCommandOutcome

	// kernelHistory는 /dev/kmsg에 남은 커널 기록 전체다. 하드웨어 고장과 hung task를 1시간 창 밖까지 본다. nil이면 보지 않는다.
	kernelHistory func(ctx context.Context) eventsFacts
	// bmc는 BMC의 임계값 센서를 읽는다. IPMI 장치가 없는 호스트에서는 nil이고, 그 결과는 줄을 남기지 않는다.
	bmc func(ctx context.Context) checkBMC
}

type checkFacts struct {
	Services       []svcListItem
	ServicesErr    error
	Processes      []checkProcess
	ProcessesErr   error
	Load           checkLoad
	LoadErr        error
	Memory         infoMemory
	MemoryErr      error
	Disks          []checkDisk
	DisksErr       error
	Kernel         eventsFacts
	Clock          *infoClock
	Network        checkNetwork
	Containers     []ctrListItem
	ContainersErr  error
	FileHandles    *infoFileHandles
	FileHandlesErr error
	Reboot         checkReboot
	Updates        checkUpdates
	Storage        checkStorage
	Certs          checkCerts
	// Endpoints는 policy.requireEndpoints와 같은 순서다.
	Endpoints []checkEndpointOutcome
	// Commands는 policy.commands와 같은 순서다. CommandsErr가 있으면 명령을 실행하지 않은 이유다.
	Commands    []checkCommandOutcome
	CommandsErr error
	// TimedOut은 --timeout 안에 끝나지 않은 원천의 점검 이름이다. 그 점검은 skip이다.
	TimedOut []string
	// Unsupported는 이 OS에 원천이 없는 점검 이름이다. 그 점검은 skip이다.
	Unsupported             []string
	MemoryPressure          topMemoryPressure
	ServiceNext, KernelNext string
	// Now는 판정 시각이다. 비어 있으면 지금이다.
	Now        time.Time
	Thermal    int
	ThermalErr error
	Backup     checkBackup

	// KernelHistory는 kernelHistory가 읽은 기록이다. nil이면 원천이 없다.
	KernelHistory *eventsFacts
	BMC           checkBMC
}

func runCheck(args []string, version string) int {
	options := configuredCommon(15 * time.Second)
	set := newFlagSet("check")
	set.SetOutput(os.Stderr)
	bindCommon(set, &options)
	group := set.String("group", "", T("command.check.option.group"))
	inventory := set.String("inventory", "", T("command.check.option.inventory"))
	routine := set.String("routine", "", T("command.check.option.routine"))
	notify := set.Bool("notify", false, T("command.check.option.notify"))
	if err := set.Parse(args); err != nil {
		return 2
	}
	if set.NArg() > 1 || (set.NArg() == 1 && *routine != "") {
		fmt.Fprintln(os.Stderr, T("cli.usage", "edc check [options] [routine]"))
		return 2
	}
	if set.NArg() == 1 {
		*routine = set.Arg(0)
	}
	// 루틴 이름은 --group에서 원격 셸 명령에 그대로 들어간다.
	if *routine != "" && !checkNamePattern.MatchString(*routine) {
		fmt.Fprintln(os.Stderr, T("check.error.routine_name", *routine))
		return 2
	}
	// --group은 호스트마다 표 한 줄만 받아 알림에 쓸 결과가 없다.
	if *group != "" && *notify {
		fmt.Fprintln(os.Stderr, T("notify.error.group"))
		return 2
	}
	if *group == "" && *inventory != "" {
		fmt.Fprintln(os.Stderr, T("check.group.error.inventory_without_group"))
		return 2
	}
	// 원격 호스트를 점검하는 것이라 이 컴퓨터가 Linux가 아니어도 된다.
	if *group != "" {
		return runCheckGroup(options, *group, *inventory, *routine, version, cleanSSHRunner, os.Stdout)
	}
	// 원격 호스트의 루틴은 그 호스트의 설정에 있으므로, 이 컴퓨터의 설정에서는 로컬 실행일 때만 찾는다.
	if _, found := activeConfig.Check.Routines[*routine]; *routine != "" && !found {
		names := slices.Sorted(maps.Keys(activeConfig.Check.Routines))
		fmt.Fprintln(os.Stderr, T("check.error.unknown_routine", *routine, strings.Join(names, ", ")))
		return 2
	}
	started := time.Now()
	sources, ok := hostCheckSources()
	if !ok {
		return emit(options, buildReport(version, started, nil, []Result{unsupported("check", T("check.skip.linux_only"))}, options.redact))
	}
	ctx, cancel, deadline := probeContext(options.timeout)
	defer cancel()
	defer deadline()
	policy := newCheckPolicy(activeConfig.Check, *routine)
	sources.certPaths, sources.requireEndpoints = policy.certPaths, policy.requireEndpoints
	var target map[string]interface{}
	if *routine != "" {
		target = map[string]interface{}{"routine": *routine}
	}
	// network는 카운터를 1초 간격으로 두 번 읽고 storage와 bmc는 외부 명령을 기다려, 바쁜 호스트에서는 몇 초 동안 아무것도
	// 출력하지 않는다. 화면이 멈춘 것처럼 보이지 않게 대기 줄을 그린다.
	stopPending := func() {}
	if options.jsonPath == "" && liveTerminal() {
		stopPending = startPendingLine(os.Stdout, "check", true, probeLiveDelay)
	}
	facts := collectCheckFacts(ctx, sources, policy.commands)
	stopPending()
	return emitNotify(options, buildReport(version, started, target, evaluateCheck(facts, policy), options.redact), "check", version, *notify)
}

// collectCheckFacts는 원천을 함께 읽는다. systemctl, journalctl, docker socket이 각각 외부 호출이라 차례로 읽으면 느리다.
// ctx가 끝나면 남은 원천을 기다리지 않고 TimedOut에 적는다. df처럼 ctx를 받지 않는 원천이 멈춘 NFS mount에 걸려도
// --timeout 안에 끝나야 하기 때문이다. 늦게 끝난 원천은 버퍼가 있는 channel에 결과를 놓고 끝나므로 facts를 건드리지 않는다.
func collectCheckFacts(ctx context.Context, sources checkSources, commands []checkCommandConfig) checkFacts {
	var facts checkFacts
	type collected struct {
		id    string
		apply func(*checkFacts)
	}
	jobs := map[string]func() func(*checkFacts){
		"service": func() func(*checkFacts) {
			items, err := sources.services(ctx)
			return func(facts *checkFacts) { facts.Services, facts.ServicesErr = items, err }
		},
		"process": func() func(*checkFacts) {
			processes, err := sources.processes()
			return func(facts *checkFacts) { facts.Processes, facts.ProcessesErr = processes, err }
		},
		"load": func() func(*checkFacts) {
			load, err := sources.load()
			return func(facts *checkFacts) { facts.Load, facts.LoadErr = load, err }
		},
		"memory": func() func(*checkFacts) {
			memory, err := sources.memory()
			var pressure topMemoryPressure
			if sources.memoryPressure != nil {
				pressure, _ = sources.memoryPressure()
			}
			return func(facts *checkFacts) { facts.Memory, facts.MemoryErr, facts.MemoryPressure = memory, err, pressure }
		},
		"disk": func() func(*checkFacts) {
			disks, err := sources.disks()
			return func(facts *checkFacts) { facts.Disks, facts.DisksErr = disks, err }
		},
		"kernel": func() func(*checkFacts) {
			kernel := sources.kernel(ctx, checkKernelWindow)
			var history *eventsFacts
			if sources.kernelHistory != nil {
				read := sources.kernelHistory(ctx)
				history = &read
			}
			return func(facts *checkFacts) { facts.Kernel, facts.KernelHistory = kernel, history }
		},
		"time": func() func(*checkFacts) {
			clock := sources.clock()
			return func(facts *checkFacts) { facts.Clock = clock }
		},
		"network": func() func(*checkFacts) {
			network := sources.network(ctx)
			return func(facts *checkFacts) { facts.Network = network }
		},
		"container": func() func(*checkFacts) {
			items, err := sources.containers(ctx)
			return func(facts *checkFacts) { facts.Containers, facts.ContainersErr = items, err }
		},
		"filehandles": func() func(*checkFacts) {
			handles, err := sources.fileHandles()
			return func(facts *checkFacts) { facts.FileHandles, facts.FileHandlesErr = handles, err }
		},
		"reboot": func() func(*checkFacts) {
			reboot := sources.reboot()
			return func(facts *checkFacts) { facts.Reboot = reboot }
		},
		"updates": func() func(*checkFacts) {
			updates := sources.updates(ctx)
			return func(facts *checkFacts) { facts.Updates = updates }
		},
		"cert": func() func(*checkFacts) {
			certs := sources.certs(sources.certPaths)
			return func(facts *checkFacts) { facts.Certs = certs }
		},
		"storage": func() func(*checkFacts) {
			storage := sources.storage(ctx)
			return func(facts *checkFacts) { facts.Storage = storage }
		},
		"thermal": func() func(*checkFacts) {
			level, err := sources.thermal()
			return func(facts *checkFacts) { facts.Thermal, facts.ThermalErr = level, err }
		},
		"bmc": func() func(*checkFacts) {
			bmc := sources.bmc(ctx)
			return func(facts *checkFacts) { facts.BMC = bmc }
		},
		"backup": func() func(*checkFacts) {
			backup := sources.backup()
			return func(facts *checkFacts) { facts.Backup = backup }
		},
	}
	facts.ServiceNext, facts.KernelNext = sources.serviceNext, sources.kernelNext
	for id, available := range map[string]bool{
		"service": sources.services != nil, "process": sources.processes != nil, "load": sources.load != nil, "memory": sources.memory != nil,
		"disk": sources.disks != nil, "kernel": sources.kernel != nil, "time": sources.clock != nil, "network": sources.network != nil,
		"container": sources.containers != nil, "filehandles": sources.fileHandles != nil, "reboot": sources.reboot != nil,
		"updates": sources.updates != nil, "storage": sources.storage != nil, "cert": sources.certs != nil, "thermal": sources.thermal != nil, "backup": sources.backup != nil,
		"bmc": sources.bmc != nil,
	} {
		if !available {
			delete(jobs, id)
			facts.Unsupported = append(facts.Unsupported, id)
		}
	}
	// endpoint는 설정에 대상이 있을 때만 접속한다. 대상이 없으면 결과에도 나오지 않는다.
	if len(sources.requireEndpoints) > 0 {
		if sources.endpoints == nil {
			facts.Unsupported = append(facts.Unsupported, "endpoint")
		} else {
			jobs["endpoint"] = func() func(*checkFacts) {
				endpoints := sources.endpoints(ctx, sources.requireEndpoints)
				return func(facts *checkFacts) { facts.Endpoints = endpoints }
			}
		}
	}
	// 사용자 명령도 같은 방식으로 기다린다. 설정 파일이 안전하지 않으면 실행하지 않는다.
	if len(commands) > 0 {
		facts.CommandsErr = sources.configSafe()
	}
	if len(commands) > 0 && facts.CommandsErr == nil {
		facts.Commands = make([]checkCommandOutcome, len(commands))
		for index, command := range commands {
			jobs["cmd."+command.Name] = func() func(*checkFacts) {
				outcome := sources.runCommand(ctx, command)
				return func(facts *checkFacts) { facts.Commands[index] = outcome }
			}
		}
	}
	done := make(chan collected, len(jobs))
	pending := map[string]bool{}
	for id, job := range jobs {
		pending[id] = true
		go func() { done <- collected{id: id, apply: job()} }()
	}
	for len(pending) > 0 {
		select {
		case result := <-done:
			result.apply(&facts)
			delete(pending, result.id)
		case <-ctx.Done():
			// 끝난 원천과 deadline이 함께 준비되면 select는 아무 쪽이나 고른다. 이미 온 결과는 버리지 않는다.
			for drained := false; !drained; {
				select {
				case result := <-done:
					result.apply(&facts)
					delete(pending, result.id)
				default:
					drained = true
				}
			}
			facts.TimedOut = slices.Sorted(maps.Keys(pending))
			return facts
		}
	}
	return facts
}

func evaluateCheck(facts checkFacts, policy checkPolicy) []Result {
	results := []Result{
		checkServices(facts, policy),
		checkProcesses(facts),
		checkLoadResult(facts),
		checkMemory(facts, policy),
		checkDisks(facts, policy),
		checkStorageResult(facts),
		checkCertResult(facts),
		checkKernel(facts),
		checkTime(facts),
		checkNetworkResult(facts, policy),
		checkContainers(facts, policy),
		checkFileHandles(facts, policy),
		checkRebootResult(facts),
		checkUpdatesResult(facts),
		checkThermal(facts),
		checkBackupResult(facts),
		checkBMCResult(facts),
	}
	if len(policy.requireEndpoints) > 0 {
		results = append(results, checkEndpointResult(facts, policy))
	}
	results = slices.DeleteFunc(results, func(result Result) bool {
		id := strings.TrimPrefix(result.Probe, "check.")
		return slices.Contains(checkPlatformIDs, id) && slices.Contains(facts.Unsupported, id)
	})
	for index, result := range results {
		id := strings.TrimPrefix(result.Probe, "check.")
		switch {
		case slices.Contains(facts.Unsupported, id):
			results[index] = checkResult(id, StatusSkip, T("check.skip.unsupported_os"))
		case slices.Contains(facts.TimedOut, id):
			results[index] = checkResult(id, StatusSkip, T("check.skip.timed_out"))
		}
	}
	if len(policy.checks) > 0 {
		results = slices.DeleteFunc(results, func(result Result) bool {
			return !slices.Contains(policy.checks, strings.TrimPrefix(result.Probe, "check."))
		})
	}
	for index, command := range policy.commands {
		id := "cmd." + command.Name
		switch {
		case facts.CommandsErr != nil:
			results = append(results, checkResult(id, StatusSkip, T("check.cmd.not_run", infoSingleLine(facts.CommandsErr.Error()))))
		case slices.Contains(facts.TimedOut, id):
			results = append(results, checkResult(id, StatusSkip, T("check.skip.timed_out")))
		case index < len(facts.Commands):
			results = append(results, checkCommandResult(facts.Commands[index]))
		}
	}
	return applyCheckAccept(results, policy.accept)
}

// applyCheckAccept는 받아들인 점검의 warn·fail을 skip으로 바꾼다. audit의 accept와 같은 표시와 metrics를 쓴다.
func applyCheckAccept(results []Result, accept []string) []Result {
	for index, result := range results {
		if (result.Status == StatusWarn || result.Status == StatusFail) && slices.Contains(accept, strings.TrimPrefix(result.Probe, "check.")) {
			results[index] = acceptAuditResult(result)
		}
	}
	return results
}

func checkResult(id string, status Status, summary string) Result {
	return Result{Probe: "check." + id, Status: status, StartedAt: time.Now().UTC(), Summary: summary}
}

func checkSkip(id, source string, err error) Result {
	if errors.Is(err, fs.ErrPermission) {
		return checkResult(id, StatusSkip, T("check.skip.needs_root", source))
	}
	return checkResult(id, StatusSkip, T("check.skip.unreadable", source, infoSingleLine(err.Error())))
}

// checkIssues는 한 점검 안에서 찾은 문제다. 가장 나쁜 판정이 점검의 판정이 되고, 문제마다 한 줄을 근거로 남긴다.
type checkIssues struct {
	status Status
	lines  []string
	// accepted는 설정이 받아들여 판정하지 않은 이름이다. 판정에서 빠져도 개수와 이름은 남긴다.
	accepted []string
}

func (issues *checkIssues) add(status Status, line string) {
	if checkSeverity(status) > checkSeverity(issues.status) {
		issues.status = status
	}
	issues.lines = append(issues.lines, line)
}

func checkSeverity(status Status) int {
	switch status {
	case StatusFail:
		return 2
	case StatusWarn:
		return 1
	}
	return 0
}

// result는 문제가 없으면 pass 요약을, 있으면 문제 줄을 이은 요약을 낸다. fail이면 실패 상자에 같은 줄을 적는다.
func (issues checkIssues) result(id, pass, next string) Result {
	result := issues.judged(id, pass, next)
	if len(issues.accepted) > 0 {
		result.Summary += T("check.accepted_items", len(issues.accepted))
		result.Metrics = map[string]interface{}{"accepted": issues.accepted}
	}
	return result
}

func (issues checkIssues) judged(id, pass, next string) Result {
	if len(issues.lines) == 0 {
		return checkResult(id, StatusPass, pass)
	}
	result := checkResult(id, issues.status, strings.Join(issues.lines, "; "))
	// 문제가 하나면 요약과 같은 줄이라 근거로 다시 적지 않는다.
	if len(issues.lines) > 1 {
		result.Evidence = []Evidence{{Label: T("check.evidence.issues"), Value: strings.Join(issues.lines, "\n")}}
	}
	result.Next = next
	if issues.status == StatusFail {
		result.Error = &DiagnosticError{Kind: "check", Message: result.Summary}
	}
	return result
}

// checkNames는 이름을 몇 개만 잇고 나머지를 개수로 적는다.
func checkNames(names []string) string {
	text := strings.Join(names[:min(len(names), checkNamesShown)], ", ")
	if hidden := len(names) - checkNamesShown; hidden > 0 {
		text += fmt.Sprintf(" +%d", hidden)
	}
	return text
}

// checkUsageStatus는 사용률이 기준을 넘은 정도다.
func checkUsageStatus(percent float64, limits topThreshold) Status {
	switch {
	case percent >= limits.danger:
		return StatusFail
	case percent >= limits.warn:
		return StatusWarn
	}
	return StatusPass
}

// serviceCommand는 unit 하나를 더 볼 명령이다. macOS에는 edc svc가 없어 launchctl을 쓴다.
func (facts checkFacts) serviceCommand(unit string) string {
	if facts.ServiceNext == "" {
		return "edc svc " + unit
	}
	return fmt.Sprintf(facts.ServiceNext, unit)
}

func checkServices(facts checkFacts, policy checkPolicy) Result {
	const id = "service"
	if errors.Is(facts.ServicesErr, errSvcNoSystemd) {
		return checkResult(id, StatusSkip, T("svc.skip.no_systemd"))
	}
	if facts.ServicesErr != nil {
		return checkSkip(id, "systemctl", facts.ServicesErr)
	}
	var issues checkIssues
	var failed, changing []string
	listed := map[string]bool{}
	for _, item := range facts.Services {
		listed[item.Unit] = true
		if (item.failed() || item.changing()) && checkMatches(policy.acceptUnits, item.Unit) {
			issues.accepted = append(issues.accepted, item.Unit)
			continue
		}
		switch {
		case item.failed():
			failed = append(failed, item.Unit)
		case item.changing():
			changing = append(changing, item.Unit+" ("+item.state()+")")
		}
	}
	// 목록은 inactive unit을 빼므로, 목록에 없는 필수 unit은 실행 중이 아니다.
	var missing []string
	for _, unit := range policy.requireUnits {
		if !listed[unit] {
			missing = append(missing, unit)
		}
	}
	next := ""
	if len(failed) > 0 {
		// systemd-run이 만든 일회성 unit은 실패한 명령 한 번의 기록이라, 계속 떠 있어야 하는 unit을 먼저 적고 next도 그쪽을 연다.
		slices.SortStableFunc(failed, func(a, b string) int { return compareBool(checkTransientUnit(a), checkTransientUnit(b)) })
		issues.add(StatusFail, T("check.service.failed", len(failed), checkNames(failed)))
		next = facts.serviceCommand(failed[0])
	}
	if len(missing) > 0 {
		issues.add(StatusFail, T("check.service.required", len(missing), checkNames(missing)))
		if next == "" {
			next = facts.serviceCommand(missing[0])
		}
	}
	if len(changing) > 0 {
		issues.add(StatusWarn, T("check.service.changing", len(changing), checkNames(changing)))
		if next == "" {
			next = facts.serviceCommand(strings.Fields(changing[0])[0])
		}
	}
	return issues.result(id, T("check.service.ok", len(facts.Services)), next)
}

// checkTransientUnitName은 systemd-run이 --unit 없이 만든 unit의 이름이다. systemd-run 문서의 run-r<16진수>와
// systemd 257 host에서 본 run-p<PID>-i<번호>를 가린다.
var checkTransientUnitName = regexp.MustCompile(`^run-(r[0-9a-f]+|p[0-9]+-i[0-9]+)\.service$`)

func checkTransientUnit(unit string) bool { return checkTransientUnitName.MatchString(unit) }

// compareBool은 false를 true보다 앞에 둔다.
func compareBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	}
	return -1
}

// checkPartialError는 원천을 일부만 읽은 경우다. 읽은 만큼은 판정하고, 읽지 못한 수를 경고로 남긴다.
type checkPartialError struct{ Unreadable int }

func (err checkPartialError) Error() string {
	return fmt.Sprintf("%d entries could not be read", err.Unreadable)
}

func checkProcesses(facts checkFacts) Result {
	const id = "process"
	var partial checkPartialError
	if facts.ProcessesErr != nil && !errors.As(facts.ProcessesErr, &partial) {
		return checkSkip(id, "/proc", facts.ProcessesErr)
	}
	result := checkProcessStates(facts)
	if partial.Unreadable > 0 {
		result.Warnings = append(result.Warnings, T("check.process.unreadable", partial.Unreadable))
	}
	return result
}

func checkProcessStates(facts checkFacts) Result {
	const id = "process"
	commands := map[int]string{}
	for _, process := range facts.Processes {
		commands[process.PID] = process.Command
	}
	zombies := map[int]int{}
	var blocked []string
	// next는 요약에서 가장 먼저 적는 process 하나를 연다.
	next := ""
	for _, process := range facts.Processes {
		switch process.State {
		case "Z":
			zombies[process.PPID]++
		case "D":
			if len(blocked) == 0 {
				next = checkProcessCommand(process.PID)
			}
			blocked = append(blocked, fmt.Sprintf("%s(%d)", process.Command, process.PID))
		}
	}
	var issues checkIssues
	if len(zombies) > 0 {
		// 같은 부모가 거둬 가지 않은 zombie가 대부분이다. 부모를 알아야 무엇을 다시 시작할지 정할 수 있다.
		parents := make([]int, 0, len(zombies))
		total := 0
		for parent, count := range zombies {
			parents = append(parents, parent)
			total += count
		}
		sort.Slice(parents, func(i, j int) bool {
			if zombies[parents[i]] != zombies[parents[j]] {
				return zombies[parents[i]] > zombies[parents[j]]
			}
			return parents[i] < parents[j]
		})
		names := make([]string, 0, len(parents))
		for _, parent := range parents {
			names = append(names, fmt.Sprintf("%s(%d) ×%d", commands[parent], parent, zombies[parent]))
		}
		issues.add(StatusWarn, T("check.process.zombie", total, checkNames(names)))
		next = checkProcessCommand(parents[0])
	}
	if len(blocked) > 0 {
		issues.add(StatusWarn, T("check.process.blocked", len(blocked), checkNames(blocked)))
	}
	return issues.result(id, T("check.process.ok", len(facts.Processes)), next)
}

func checkProcessCommand(pid int) string { return fmt.Sprintf("edc proc %d", pid) }

// parseCheckLoad는 /proc/loadavg의 앞 세 칸을 읽는다.
func parseCheckLoad(text string) ([3]float64, error) {
	var averages [3]float64
	if _, err := fmt.Sscan(text, &averages[0], &averages[1], &averages[2]); err != nil {
		return averages, fmt.Errorf("unexpected load average %q", infoSingleLine(text))
	}
	return averages, nil
}

// parseCheckCores는 /proc/stat에서 online core를 센다. load average는 호스트 전체의 값인데, runtime.NumCPU는 taskset이나 systemd의
// CPUAffinity로 edc에 허용된 core만 세어 core당 값을 부풀린다.
func parseCheckCores(stat string) (int, error) {
	cores := 0
	for line := range strings.Lines(stat) {
		if strings.HasPrefix(line, "cpu") && !strings.HasPrefix(line, "cpu ") {
			cores++
		}
	}
	if cores == 0 {
		return 0, errors.New("no cores in /proc/stat")
	}
	return cores, nil
}

// checkLoadResult는 load average가 core 수보다 얼마나 큰지 본다. 1분과 5분 평균이 모두 기준을 넘어야 판정한다.
// 1분 값만 보면 짧은 빌드에도 경고하고, 5분 값만 보면 일이 끝난 뒤에도 몇 분 동안 경고가 남는다.
func checkLoadResult(facts checkFacts) Result {
	const id = "load"
	if facts.LoadErr != nil {
		return checkSkip(id, "loadavg", facts.LoadErr)
	}
	load := facts.Load
	cores := max(load.Cores, 1)
	perCore := min(load.Averages[0], load.Averages[1]) / float64(cores)
	text := T("check.load.usage", load.Averages[0], load.Averages[1], load.Averages[2], cores, perCore)
	var issues checkIssues
	if status := checkUsageStatus(perCore, checkLoadLimits); status != StatusPass {
		issues.add(status, text)
	}
	result := issues.result(id, text, "edc top")
	result.Metrics = map[string]interface{}{"load1": load.Averages[0], "load5": load.Averages[1], "load15": load.Averages[2], "cores": cores}
	return result
}

func checkMemory(facts checkFacts, policy checkPolicy) Result {
	const id = "memory"
	if facts.MemoryErr != nil {
		return checkSkip(id, "/proc/meminfo", facts.MemoryErr)
	}
	memory := facts.Memory
	percent := float64(memory.Available) / float64(memory.Total) * 100
	text := T("check.memory.available", formatSizeShort(memory.Available), formatSizeShort(memory.Total), percent)
	var issues checkIssues
	// macOS는 page cache와 압축 memory 때문에 가용 비율이 늘 낮게 보인다. 커널이 알려 주는 pressure 단계로만 판정한다.
	if facts.MemoryPressure.known() {
		text = T("check.memory.pressure", facts.MemoryPressure, text)
		switch facts.MemoryPressure.level() {
		case topLevelDanger:
			issues.add(StatusFail, text)
		case topLevelWarn:
			issues.add(StatusWarn, text)
		}
		return checkMemoryResult(issues, text, facts.Processes)
	}
	switch {
	case percent < policy.memory.danger:
		issues.add(StatusFail, text)
	case percent < policy.memory.warn:
		issues.add(StatusWarn, text)
	}
	return checkMemoryResult(issues, text, facts.Processes)
}

// checkMemoryLargestShown은 memory가 모자랄 때 근거에 적는 process 수다.
const checkMemoryLargestShown = 3

// checkMemoryResult는 memory가 모자라면 가장 많이 쓰는 process를 근거에 적고, next로 첫 process를 연다.
func checkMemoryResult(issues checkIssues, text string, processes []checkProcess) Result {
	const id = "memory"
	var largest []checkProcess
	for _, process := range processes {
		if process.RSS > 0 {
			largest = append(largest, process)
		}
	}
	// process 목록을 읽지 못했으면 가리킬 process가 없어 host 전체를 보는 edc top으로 보낸다.
	if len(largest) == 0 {
		return issues.result(id, text, "edc top")
	}
	sort.Slice(largest, func(i, j int) bool {
		if largest[i].RSS != largest[j].RSS {
			return largest[i].RSS > largest[j].RSS
		}
		return largest[i].PID < largest[j].PID
	})
	largest = largest[:min(len(largest), checkMemoryLargestShown)]
	result := issues.result(id, text, checkProcessCommand(largest[0].PID))
	if result.Status == StatusPass {
		return result
	}
	lines := make([]string, 0, len(largest))
	for _, process := range largest {
		lines = append(lines, fmt.Sprintf("%s(%d)  %s", process.Command, process.PID, formatSizeShort(process.RSS)))
	}
	result.Evidence = append(result.Evidence, Evidence{Label: T("check.memory.evidence_largest"), Value: strings.Join(lines, "\n")})
	return result
}

func checkDisks(facts checkFacts, policy checkPolicy) Result {
	const id = "disk"
	if facts.DisksErr != nil {
		return checkSkip(id, "df", facts.DisksErr)
	}
	var issues checkIssues
	next, worst := "", -1.0
	highest := checkDisk{}
	for _, disk := range facts.Disks {
		// image 파일 시스템은 만들 때 크기를 내용에 맞추므로 df가 늘 100%를 준다.
		if checkImageFileSystems[disk.FSType] {
			continue
		}
		if checkMatches(policy.acceptMounts, disk.Mount) {
			issues.accepted = append(issues.accepted, disk.Mount)
			continue
		}
		if disk.Percent > highest.Percent {
			highest = disk
		}
		if status := checkUsageStatus(disk.Percent, policy.disk); status != StatusPass {
			issues.add(status, T("check.disk.usage", disk.Mount, disk.Percent))
			if disk.Percent > worst {
				next, worst = "edc du "+disk.Mount, disk.Percent
			}
		}
		if disk.InodesTotal > 0 {
			percent := float64(disk.InodesUsed) / float64(disk.InodesTotal) * 100
			if status := checkUsageStatus(percent, policy.disk); status != StatusPass {
				issues.add(status, T("check.disk.inodes", disk.Mount, percent))
				if next == "" {
					next = "edc du " + disk.Mount
				}
			}
		}
		// 오류로 read-only가 된 파일 시스템은 check.kernel이 커널 기록으로 fail을 낸다. 여기서는 일부러 ro로 붙인 mount와
		// 구별할 수 없어 경고로 둔다.
		if disk.ReadOnly {
			issues.add(StatusWarn, T("check.disk.readonly", disk.Mount))
		}
	}
	if next == "" && len(issues.lines) > 0 {
		next = "edc info -v"
	}
	pass := T("check.disk.ok", len(facts.Disks), highest.Mount, highest.Percent)
	if len(facts.Disks) == 0 {
		pass = T("check.disk.none")
	}
	return issues.result(id, pass, next)
}

// checkKernelStatus는 커널 신호 종류마다의 판정이다. events와 같은 기준이다. 목록에 없는 종류(link, units, clock)는 다른
// 점검이 지금 상태로 보므로 여기서 세지 않는다.
var checkKernelStatus = map[string]Status{
	eventsOOM: StatusFail, eventsDiskIO: StatusFail, eventsFSReadonly: StatusFail, eventsLockup: StatusFail,
	eventsSegfault: StatusWarn, eventsHungTask: StatusWarn,
	// 하드웨어 고장은 로그로만 본다. 고친 뒤에도 재부팅 전까지 기록이 남으므로 fail로 두지 않는다.
	eventsHardware: StatusWarn,
}

// checkHungTaskWindow는 hung task를 찾는 범위다. 1시간 창으로는 지난 밤의 멈춤을 놓친다.
const checkHungTaskWindow = 7 * 24 * time.Hour

// checkKernelSignals는 1시간 창의 신호에 kmsg 기록의 하드웨어 고장과 7일 안의 hung task를 더한다. since는 오래 보는 종류마다
// 실제로 본 시작 시각이다. ring buffer가 넘쳐 앞부분이 사라졌으면 남은 가장 오래된 기록이 시작이다. 기록을 읽지 못하면 1시간 창만
// 쓰고, 오래 보는 종류를 확인하지 못했다는 경고를 돌려준다.
func checkKernelSignals(facts checkFacts) (signals []eventsSignal, since map[string]time.Time, warning string) {
	history := facts.KernelHistory
	if history == nil {
		return facts.Kernel.Signals, nil, ""
	}
	if history.KernelErr != nil {
		return facts.Kernel.Signals, nil, T("check.kernel.history_skip", eventsSkip("kernel", "/dev/kmsg", history.KernelErr).Summary)
	}
	hungStart := history.Now.Add(-checkHungTaskWindow)
	if history.Start.After(hungStart) {
		hungStart = history.Start
	}
	since = map[string]time.Time{eventsHardware: history.Start, eventsHungTask: hungStart}
	// 이력은 현재 부팅의 ring buffer만 담는다. 1시간 원천이 journal이면 직전 부팅의 줄도 들어 있으므로, 이력이 시작되기 전의
	// 신호는 1시간 원천에서 센다. 그 뒤의 신호는 이력에도 있어 두 번 세지 않도록 뺀다.
	for _, signal := range facts.Kernel.Signals {
		if _, longer := since[signal.Kind]; !longer || signal.Time.Before(history.Start) {
			signals = append(signals, signal)
		}
	}
	for _, signal := range history.Signals {
		if start, longer := since[signal.Kind]; longer && !signal.Time.Before(start) {
			signals = append(signals, signal)
		}
	}
	sort.SliceStable(signals, func(i, j int) bool { return signals[i].Time.Before(signals[j].Time) })
	return signals, since, warning
}

func checkKernel(facts checkFacts) Result {
	const id = "kernel"
	window := eventsDurationText(checkKernelWindow)
	if facts.Kernel.KernelErr != nil {
		return checkResult(id, StatusSkip, eventsSkip(id, "/dev/kmsg", facts.Kernel.KernelErr).Summary)
	}
	signals, since, warning := checkKernelSignals(facts)
	counts := map[string]int{}
	status := map[string]Status{}
	var kinds, lines []string
	for _, signal := range signals {
		level, ok := checkKernelStatus[signal.Kind]
		if signal.Kind == eventsOops {
			level, ok = StatusWarn, true
			if signal.Failed {
				level = StatusFail
			}
		}
		if !ok {
			continue
		}
		if counts[signal.Kind] == 0 {
			kinds = append(kinds, signal.Kind)
		}
		counts[signal.Kind]++
		if checkSeverity(level) > checkSeverity(status[signal.Kind]) {
			status[signal.Kind] = level
		}
		lines = append(lines, signal.Time.Format(eventsTimeLayout)+"  "+signal.Kind+"  "+signal.Brief)
	}
	sinceText := func(kind string) string { return since[kind].Format(time.DateOnly) }
	if len(kinds) == 0 {
		result := checkResult(id, StatusPass, T("check.kernel.none", window))
		if since != nil {
			result.Summary = T("check.kernel.none_history", window, sinceText(eventsHungTask), sinceText(eventsHardware))
		}
		if warning != "" {
			result.Warnings = []string{warning}
		}
		return result
	}
	var issues checkIssues
	for _, kind := range kinds {
		item := fmt.Sprintf("%s ×%d", kind, counts[kind])
		if _, longer := since[kind]; longer {
			item = T("check.kernel.item_since", item, sinceText(kind))
		}
		issues.add(status[kind], item)
	}
	result := checkResult(id, issues.status, T("check.kernel.found", window, strings.Join(issues.lines, ", ")))
	if since != nil {
		result.Summary = T("check.kernel.found_history", window, strings.Join(issues.lines, ", "))
	}
	if warning != "" {
		result.Warnings = []string{warning}
	}
	if len(lines) > checkEvidenceLines {
		lines = lines[len(lines)-checkEvidenceLines:]
	}
	result.Evidence = []Evidence{{Label: T("check.evidence.events"), Value: strings.Join(lines, "\n")}}
	result.Next = "edc events --since " + window
	for _, kind := range kinds {
		if _, longer := since[kind]; longer {
			// 1시간 창 밖의 기록은 events의 기본 창에 들어오지 않으므로, 그 기록이 있는 kmsg를 그대로 보게 한다.
			result.Next = "dmesg -T"
			break
		}
	}
	if facts.KernelNext != "" {
		result.Next = facts.KernelNext
	}
	if issues.status == StatusFail {
		result.Error = &DiagnosticError{Kind: "check", Message: result.Summary}
	}
	return result
}

func checkTime(facts checkFacts) Result {
	const id = "time"
	if facts.Clock == nil {
		return checkResult(id, StatusSkip, T("check.time.unknown"))
	}
	var issues checkIssues
	if !facts.Clock.Synced {
		issues.add(StatusWarn, T("check.time.unsynced"))
	}
	return issues.result(id, T("check.time.synced"), "timedatectl status")
}

func checkNetworkResult(facts checkFacts, policy checkPolicy) Result {
	const id = "network"
	network := facts.Network
	var issues checkIssues
	next := ""
	suggest := func(command string) {
		if next == "" {
			next = command
		}
	}
	if network.RouteErr == nil && network.Route == "" {
		issues.add(StatusFail, T("check.network.no_route"))
		suggest("ip route")
	}
	gateway, iface := checkRouteParts(network.Route)
	if network.Link.down() {
		issues.add(StatusFail, T("check.network.link_down", iface, network.Link.detail()))
		suggest("edc net interfaces")
	}
	if checkNeighborProblem(network.GatewayNeighbor) {
		issues.add(StatusWarn, T("check.network.gateway_neighbor", gateway, network.GatewayNeighbor))
		if address, _ := checkGatewayAddress(gateway); address.Is6() {
			suggest("edc trace ndp")
		}
		suggest("edc trace arp")
	}
	switch {
	case errors.Is(network.DNS.Err, fs.ErrNotExist):
		issues.add(StatusWarn, T("check.network.no_resolv"))
	case network.DNS.Err != nil:
		issues.add(StatusWarn, T("check.network.resolv_unreadable", infoSingleLine(network.DNS.Err.Error())))
	case len(network.DNS.Config.Nameservers) == 0:
		issues.add(StatusWarn, T("check.network.no_nameserver"))
	}
	if network.ConntrackOK {
		if status := checkUsageStatus(network.Conntrack, policy.usage); status != StatusPass {
			issues.add(status, T("check.network.conntrack", network.Conntrack))
		}
	}
	if network.TCPMemoryOK {
		if status := checkUsageStatus(network.TCPMemory, policy.usage); status != StatusPass {
			issues.add(status, T("check.network.tcp_memory", network.TCPMemory))
		}
	}
	if network.OrphansOK {
		if status := checkUsageStatus(network.Orphans, policy.usage); status != StatusPass {
			issues.add(status, T("check.network.tcp_orphans", network.Orphans))
		}
	}
	if len(network.CountersGrown) > 0 {
		issues.add(StatusWarn, T("check.network.counters", checkCounterInterval.String(), checkNames(network.CountersGrown)))
		suggest(checkCounterNext(network.CountersGrown[0]))
	}
	nicSlow, nicFlapping, nicErrors, slowNICs := checkNICIssues(network.NICs, network.NICsBefore)
	if len(nicSlow) > 0 {
		issues.add(StatusWarn, T("check.network.nic_slow", checkNames(nicSlow)))
		name, _, _ := strings.Cut(nicSlow[0], " ")
		suggest("ethtool " + name)
	}
	if len(nicErrors) > 0 {
		issues.add(StatusWarn, T("check.network.nic_errors", checkCounterInterval.String(), checkNames(nicErrors)))
		name, _, _ := strings.Cut(nicErrors[0], " ")
		suggest("ethtool -S " + name)
	}
	if len(nicFlapping) > 0 {
		issues.add(StatusWarn, T("check.network.nic_flapping", checkUptimeSuffix(network.Uptime), checkNames(nicFlapping)))
		// edc events --since는 일 단위를 받지 않는다. 7일을 시간으로 적는다.
		suggest("edc events --since 168h")
	}
	down, slow := checkBondIssues(network.Bonds)
	// NIC 경고가 같은 slave의 느린 속도를 이유와 함께 이미 적었다.
	slow = slices.DeleteFunc(slow, func(item string) bool {
		_, rest, _ := strings.Cut(item, ": ")
		name, _, _ := strings.Cut(rest, " ")
		return slices.Contains(slowNICs, name)
	})
	if len(down)+len(slow) > 0 {
		if len(down) > 0 {
			issues.add(StatusWarn, T("check.network.bond_slave_down", checkNames(down)))
		}
		if len(slow) > 0 {
			issues.add(StatusWarn, T("check.network.bond_slave_slow", checkNames(slow)))
		}
		first, _, _ := strings.Cut(append(down, slow...)[0], ":")
		suggest("cat /proc/net/bonding/" + first)
	}
	now := facts.Now
	if now.IsZero() {
		now = time.Now()
	}
	if checkTailscaleIssues(network.Tailscale, now, &issues) {
		suggest("tailscale status")
	}
	suggest("edc info -v")
	route := network.Route
	if network.RouteErr != nil {
		route = T("check.network.route_unknown")
	}
	result := issues.result(id, T("check.network.ok", route, len(network.DNS.Config.Nameservers)), next)
	// 카운터를 비교하지 못했는데 통과로만 적으면 늘지 않았다고 읽힌다.
	if network.CountersSkipped {
		result.Summary += T("check.network.counters_skipped")
	}
	if result.Status == StatusPass {
		result.Summary += checkTailscaleSummary(network.Tailscale)
	}
	return result
}

// checkUptimeSuffix는 부팅 뒤 누적 값 옆에 붙일 기간이다. 기간 없이는 횟수가 많은지 판단할 수 없다.
func checkUptimeSuffix(uptime time.Duration) string {
	if uptime <= 0 {
		return ""
	}
	return " (" + svcFormatUptime(uptime) + ")"
}

func checkContainers(facts checkFacts, policy checkPolicy) Result {
	const id = "container"
	err := facts.ContainersErr
	switch {
	case errors.Is(err, errCtrNoDocker):
		return checkResult(id, StatusSkip, T("ctr.skip.no_docker"))
	case err != nil && strings.Contains(err.Error(), "permission denied"):
		return checkResult(id, StatusSkip, T("ctr.skip.needs_docker_access"))
	case err != nil:
		// socket은 있는데 연결이 안 되면 docker daemon이 멈춘 것이다. container를 모르는 채로 통과로 두지 않는다.
		result := checkResult(id, StatusWarn, T("check.container.unreachable", infoSingleLine(err.Error())))
		result.Next = "edc svc docker"
		return result
	}
	var issues checkIssues
	var failed, recent, attention []string
	now := facts.Now
	if now.IsZero() {
		now = time.Now()
	}
	for _, item := range facts.Containers {
		// always와 unless-stopped는 코드 0으로 끝나도 다시 띄우는 정책이다. 멈춰 있다면 Docker가 다시 띄우지 못했거나 사람이 멈춘 것이다.
		down := item.failed() || (item.Status == "exited" && (item.RestartPolicy == "always" || item.RestartPolicy == "unless-stopped"))
		if (down || item.attention()) && checkMatches(policy.acceptContainers, item.Name) {
			issues.accepted = append(issues.accepted, item.Name)
			continue
		}
		// restart policy가 있는 container는 돌고 있어야 한다. 없는 container는 사람이 멈췄을 수 있어 최근에 멈춘 것만 경고한다.
		switch {
		case down && item.RestartPolicy != "" && item.RestartPolicy != "no":
			failed = append(failed, item.Name+" ("+item.State+")")
		case item.failed() && !item.FinishedAt.IsZero() && now.Sub(item.FinishedAt) < checkRecentStop:
			recent = append(recent, item.Name+" ("+item.State+")")
		case item.failed():
		case item.attention():
			attention = append(attention, item.Name+" ("+item.State+")")
		}
	}
	next := ""
	if len(failed) > 0 {
		issues.add(StatusFail, T("check.container.failed", len(failed), checkNames(failed)))
		next = "edc ctr " + strings.Fields(failed[0])[0]
	}
	if len(recent) > 0 {
		issues.add(StatusWarn, T("check.container.recent", len(recent), checkNames(recent)))
		if next == "" {
			next = "edc ctr " + strings.Fields(recent[0])[0]
		}
	}
	if len(attention) > 0 {
		issues.add(StatusWarn, T("check.container.attention", len(attention), checkNames(attention)))
		if next == "" {
			next = "edc ctr " + strings.Fields(attention[0])[0]
		}
	}
	return issues.result(id, T("check.container.ok", len(facts.Containers)), next)
}

func checkFileHandles(facts checkFacts, policy checkPolicy) Result {
	const id = "filehandles"
	if facts.FileHandlesErr != nil {
		return checkSkip(id, "/proc/sys/fs/file-nr", facts.FileHandlesErr)
	}
	handles := facts.FileHandles
	if handles == nil || handles.Max == 0 {
		return checkResult(id, StatusSkip, T("check.filehandles.unknown"))
	}
	if handles.Max >= checkUnlimitedFileHandles {
		return checkResult(id, StatusPass, T("check.filehandles.unlimited", handles.Used))
	}
	percent := float64(handles.Used) / float64(handles.Max) * 100
	text := T("check.filehandles.usage", handles.Used, handles.Max, percent)
	var issues checkIssues
	if status := checkUsageStatus(percent, policy.usage); status != StatusPass {
		issues.add(status, text)
	}
	return issues.result(id, text, "edc info -v")
}

// checkRebootShown은 요약 줄에 적는 패키지 수다. 커널을 여러 번 올리면 수십 개가 쌓여 줄이 잘린다.
const checkRebootShown = 3

func init() {
	warnEvidenceProbes["check.reboot"] = true
	// 재부팅을 요청한 패키지는 수십 개가 될 수 있다. -v 없이는 묶음마다 앞의 몇 줄만 보인다.
	warnEvidenceLines["check.reboot"] = checkRebootEvidenceLines
}

// checkRebootEvidenceLines는 -v 없이 재부팅 근거의 묶음마다 보이는 줄 수다.
const checkRebootEvidenceLines = 5

// checkKernelPackage는 커널 패키지다. 이 패키지는 재부팅해야 새 커널이 돈다. 나머지는 라이브러리나 서비스라 재시작으로 끝날 수도 있다.
func checkKernelPackage(name string) bool {
	return strings.HasPrefix(name, "linux-") || name == "kernel" || strings.HasPrefix(name, "kernel-")
}

func checkShortList(items []string) string {
	text := strings.Join(items[:min(len(items), checkRebootShown)], ", ")
	if len(items) > checkRebootShown {
		text += fmt.Sprintf(" (+%d)", len(items)-checkRebootShown)
	}
	return text
}

// checkRebootResult는 재부팅해야 적용되는 업데이트를 원인별로 알린다. 요약은 결과 줄에서 160 byte로 잘리므로 언제부터 기다렸는지는 근거에 둔다.
func checkRebootResult(facts checkFacts) Result {
	const id = "reboot"
	reboot := facts.Reboot
	if reboot.Err != nil {
		return checkSkip(id, "/var/run/reboot-required", reboot.Err)
	}
	// 실행 중인 커널이 /boot에 없으면 직접 넣은 커널이나 container다. 설치된 커널과 비교할 기준이 없다.
	newest := ""
	if reboot.Running != "" && slices.Contains(reboot.Kernels, reboot.Running) {
		newest = reboot.Running
		for _, release := range reboot.Kernels {
			if compareKernelReleases(release, newest) > 0 {
				newest = release
			}
		}
	}
	kernelPending := newest != "" && newest != reboot.Running
	if !reboot.Flag && !kernelPending {
		if newest == "" {
			return checkResult(id, StatusPass, T("check.reboot.none"))
		}
		return checkResult(id, StatusPass, T("check.reboot.ok", reboot.Running))
	}
	var others []string
	for _, name := range reboot.Packages {
		if !checkKernelPackage(name) {
			others = append(others, name)
		}
	}
	var summary string
	switch {
	case kernelPending && len(others) > 0:
		summary = T("check.reboot.kernel_packages", reboot.Running, newest, len(others))
	case kernelPending:
		summary = T("check.reboot.kernel", reboot.Running, newest)
	case len(others) > 0:
		summary = T("check.reboot.packages", checkShortList(others))
	case len(reboot.Packages) > 0:
		summary = T("check.reboot.flag", checkShortList(reboot.Packages))
	default:
		summary = T("check.reboot.flag", "/var/run/reboot-required")
	}
	result := checkResult(id, StatusWarn, summary)
	if reboot.Flag && !reboot.Since.IsZero() {
		now := facts.Now
		if now.IsZero() {
			now = time.Now()
		}
		days := int(now.Sub(reboot.Since) / (24 * time.Hour))
		result.Evidence = append(result.Evidence, Evidence{Label: T("check.reboot.evidence_request"), Value: T("check.reboot.since", auditLoginTime(reboot.Since), days)})
	}
	if len(reboot.Kernels) > 0 {
		kernels := slices.Clone(reboot.Kernels)
		slices.SortFunc(kernels, func(a, b string) int { return compareKernelReleases(b, a) })
		for index, release := range kernels {
			switch {
			case release == reboot.Running && !reboot.Boot.IsZero():
				kernels[index] += "  " + T("check.reboot.kernel_running_since", auditLoginTime(reboot.Boot))
			case release == reboot.Running:
				kernels[index] += "  " + T("check.reboot.kernel_running")
			}
		}
		result.Evidence = append(result.Evidence, Evidence{Label: T("check.reboot.evidence_kernels"), Value: strings.Join(kernels, "\n")})
	}
	if len(reboot.Packages) > 0 {
		result.Evidence = append(result.Evidence, Evidence{Label: T("check.reboot.evidence_packages"), Value: strings.Join(reboot.Packages, "\n")})
	}
	return result
}

// aptCheckPath는 Ubuntu의 apt-check다. 로컬 apt 캐시만 읽는다.
const aptCheckPath = "/usr/lib/update-notifier/apt-check"

var (
	// errCheckNoAptCheck는 apt-check가 없는 Linux다. Ubuntu가 아니면 미적용 업데이트를 셀 원천이 없다.
	errCheckNoAptCheck      = &messageError{key: "check.updates.no_apt_check"}
	errCheckAptCheckTimeout = &messageError{key: "check.updates.timed_out"}
)

func init() {
	// 수는 마지막 apt update 기준이라, 그 시각이 오래됐으면 warn의 수도 믿기 어렵다. -v 없이도 시각을 보인다.
	warnEvidenceProbes["check.updates"] = true
}

// parseAptCheck는 apt-check의 결과를 읽는다. apt-check는 "<전체>;<보안>"을 stdout이 아니라 stderr에 쓴다.
// --human-readable의 문장은 시스템 언어를 따르므로 쓰지 않는다.
func parseAptCheck(stderr string, runErr error) (total, security int, err error) {
	output := strings.TrimSpace(stderr)
	switch {
	case errors.Is(runErr, context.DeadlineExceeded):
		return 0, 0, errCheckAptCheckTimeout
	case runErr != nil && output != "":
		return 0, 0, fmt.Errorf("%w: %s", runErr, output)
	case runErr != nil:
		return 0, 0, runErr
	}
	fields := strings.Split(output, ";")
	if len(fields) == 2 {
		total, totalErr := strconv.Atoi(fields[0])
		security, securityErr := strconv.Atoi(fields[1])
		if totalErr == nil && securityErr == nil && total >= 0 && security >= 0 {
			return total, security, nil
		}
	}
	return 0, 0, fmt.Errorf("unexpected output %q", output)
}

// checkUpdatesResult는 미적용 보안 업데이트를 알린다. 서버에 묻거나 CVE와 대조하지 않고 마지막 apt update의 목록만 센다.
func checkUpdatesResult(facts checkFacts) Result {
	const id = "updates"
	updates := facts.Updates
	switch {
	case errors.Is(updates.Err, errCheckNoAptCheck), errors.Is(updates.Err, errCheckAptCheckTimeout):
		return checkResult(id, StatusSkip, updates.Err.Error())
	// apt-check는 root가 아니어도 실행된다. 권한 오류는 실행 권한이나 noexec mount 때문이라 root가 필요하다고 적지 않는다.
	case updates.Err != nil:
		return checkResult(id, StatusSkip, T("check.skip.unreadable", "apt-check", infoSingleLine(updates.Err.Error())))
	}
	summary := T("check.updates.count", updates.Security, updates.Total)
	result := checkResult(id, StatusPass, summary)
	if updates.Security > 0 {
		result = checkResult(id, StatusWarn, summary)
		result.Next = "apt list --upgradable"
	}
	if !updates.Updated.IsZero() {
		now := facts.Now
		if now.IsZero() {
			now = time.Now()
		}
		value := T("check.updates.since", auditLoginTime(updates.Updated), int(now.Sub(updates.Updated)/(24*time.Hour)))
		// 시계를 뒤로 맞췄거나 미래 mtime인 스냅샷을 복원하면 기록 시각이 지금보다 뒤다. 지난 일수를 음수로 적지 않는다.
		if updates.Updated.After(now) {
			value = T("check.updates.since_future", auditLoginTime(updates.Updated))
		}
		result.Evidence = append(result.Evidence, Evidence{Label: T("check.updates.evidence_updated"), Value: value})
	}
	return result
}

// checkThermal은 macOS의 thermal pressure다. heavy부터 CPU 속도를 크게 낮추고, trapping부터는 장치를 보호하려고 일을 멈춘다.
// moderate는 부하가 걸리면 흔히 오는 단계라 판정하지 않고 요약에만 적는다.
func checkThermal(facts checkFacts) Result {
	const id = "thermal"
	if facts.ThermalErr != nil {
		return checkSkip(id, "notifyutil", facts.ThermalErr)
	}
	names := []string{"nominal", "moderate", "heavy", "trapping", "sleeping"}
	name := fmt.Sprint(facts.Thermal)
	if facts.Thermal >= 0 && facts.Thermal < len(names) {
		name = names[facts.Thermal]
	}
	text := T("check.thermal.level", name)
	var issues checkIssues
	switch {
	case facts.Thermal >= 3:
		issues.add(StatusFail, text)
	case facts.Thermal == 2:
		issues.add(StatusWarn, text)
	}
	return issues.result(id, text, "pmset -g therm")
}

func checkBackupResult(facts checkFacts) Result {
	const id = "backup"
	backup := facts.Backup
	switch {
	case backup.Err != nil:
		return checkSkip(id, "tmutil", backup.Err)
	case !backup.Configured:
		return checkResult(id, StatusSkip, T("check.backup.none"))
	case backup.Latest.IsZero():
		return checkResult(id, StatusSkip, T("check.backup.unknown"))
	}
	now := facts.Now
	if now.IsZero() {
		now = time.Now()
	}
	age := now.Sub(backup.Latest)
	text := T("check.backup.latest", backup.Latest.Format(eventsTimeLayout), eventsDurationText(age.Truncate(time.Hour)))
	var issues checkIssues
	if age > checkBackupAge {
		issues.add(StatusWarn, text)
	}
	return issues.result(id, text, "tmutil latestbackup")
}
