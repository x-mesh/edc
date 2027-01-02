package edc

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"os"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/miekg/dns"
)

const author = "jinwoo"

type publicNetworkInfo struct {
	IP, City, Region, Country, Timezone, Org string
}

func runInfo(args []string, version string) int {
	set := newFlagSet("info")
	set.SetOutput(os.Stderr)
	config := activeConfig.Defaults.Info
	includePublic := set.Bool("public", configuredBool(config.Public, true), T("command.info.option.public"))
	timeout := durationFlag(set, "timeout", configuredDurationFallback(config.Timeout, activeConfig.Defaults.Common.Timeout, 3*time.Second), T("command.info.option.timeout"))
	verbose := configuredBoolFallback(config.Verbose, activeConfig.Defaults.Common.Verbose, false)
	set.BoolVar(&verbose, "verbose", verbose, T("command.info.option.verbose"))
	set.BoolVar(&verbose, "v", verbose, T("option.verbose"))
	positional, err := parseInterspersed(set, args)
	if err != nil {
		return 2
	}
	sections, err := parseInfoSections(positional)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		fmt.Fprintln(os.Stderr, T("cli.usage", infoUsage))
		return 2
	}
	explicitVerbose := false
	set.Visit(func(flag *flag.Flag) { explicitVerbose = explicitVerbose || flag.Name == "v" || flag.Name == "verbose" })
	verbose = infoSectionVerbose(sections, verbose, explicitVerbose)
	want := func(section string) bool { return sections == nil || sections[section] }
	// 수집기는 서로 의존하지 않는다. 공인 IP 조회와 python shim 확인은 각각 수백 ms가 걸리므로 순서대로 돌리면 시간이 더해진다.
	var (
		collectors                                            sync.WaitGroup
		details                                               hostDetails
		hostErr, interfaceErr, diskErr, memoryErr, processErr error
		interfaces                                            []interfaceDetails
		disks                                                 []diskDetails
		memory                                                infoMemory
		processes                                             []topProcess
		capabilities                                          []infoCapability
		listen                                                Result
		health                                                *networkHealth
		public                                                *publicNetworkInfo
		publicErr, publicIPErr                                error
		publicIP, pythonVersion                               string
		signals                                               infoSignals
		diskSignals                                           map[string]diskSignal
		physicalDisks                                         []infoPhysicalDisk
		raidControllers                                       []checkRAIDController
	)
	// 섹션을 고르면 그 섹션에 쓰는 수집기만 돌린다. host 정보는 swap과 CPU 수를 다른 섹션도 써서 늘 읽는다.
	collectors.Go(func() { details, hostErr = collectHostDetails() })
	// python 확인은 shim에 따라 수백 ms가 걸려 info 기본 실행에서 가장 느렸다. top과 info 기본 실행에서는 빼고 -v에서만 한다.
	if verbose && want("system") {
		collectors.Go(func() { pythonVersion = detectPythonVersion() })
		collectors.Go(func() { capabilities = collectInfoCapabilities() })
	}
	if want("network") {
		collectors.Go(func() {
			defaultInterface, gateway := collectDefaultRoute()
			interfaces, interfaceErr = networkInterfaces(defaultInterface, gateway)
		})
	}
	if want("disk") {
		collectors.Go(func() {
			disks, diskErr = collectDisks()
			diskSignals = collectDiskSignals(disks, verbose)
			if verbose {
				physicalDisks = collectPhysicalDisks(disks)
				raidControllers = collectRAIDControllers()
			}
		})
	}
	collectors.Go(func() { signals = collectInfoSignals(verbose, want) })
	if want("memory") {
		collectors.Go(func() { memory, memoryErr = collectInfoMemory() })
	}
	if want("process") {
		collectors.Go(func() { processes, processErr = collectInfoProcesses() })
	}
	if want("listen") {
		collectors.Go(func() { listen = probeListen(context.Background(), defaultListenFamilies()) })
	}
	if want("limits") {
		collectors.Go(func() { health = collectNetworkHealth() })
	}
	// 기본은 DNS로 IP만 받는다. ipinfo.io는 TLS 뒤 첫 응답까지 약 190ms가 걸려 info에서 가장 느린 항목이었다.
	// 기관과 지역은 ipinfo만 주므로 -v에서만 함께 묻는다.
	if *includePublic && want("network") {
		collectors.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), *timeout)
			defer cancel()
			publicIP, publicIPErr = fetchPublicIPByDNS(ctx)
		})
	}
	if *includePublic && verbose && want("network") {
		collectors.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), *timeout)
			defer cancel()
			value, err := fetchPublicNetworkInfo(ctx)
			if err == nil {
				public = &value
			}
			publicErr = err
		})
	}
	collectors.Wait()
	if hostErr != nil {
		fmt.Fprintln(os.Stderr, T("cli.info.host_failed", hostErr))
		return 1
	}
	details.PythonVersion = pythonVersion
	signals.Disks, signals.PhysicalDisks, signals.RAID = diskSignals, physicalDisks, raidControllers
	// 조회는 기본 동작이므로 실패해도 줄만 빼고 진단은 계속한다. 원인은 -v로 본다.
	if verbose {
		for _, err := range []error{publicIPErr, publicErr} {
			if err != nil {
				fmt.Fprintln(os.Stderr, T("cli.info.public_failed", err))
			}
		}
	}
	// -v에서 ipinfo가 실패해도 DNS로 받은 IP는 보여 준다.
	if public == nil && publicIPErr == nil && publicIP != "" {
		public = &publicNetworkInfo{IP: publicIP}
	}
	color := richEnabled(os.Stdout)
	memory.SwapUsed, memory.SwapTotal = details.SwapUsed, details.SwapTotal
	hidesOtherAccounts := runtime.GOOS == "darwin" && os.Geteuid() != 0
	if sections == nil {
		printInfo(os.Stdout, version, details, interfaces, disks, public, signals, color, verbose)
		printInfoResources(os.Stdout, memory, memoryErr, signals, processes, processErr, capabilities, color, verbose)
		printInfoListen(os.Stdout, listen, signals.TCP, hidesOtherAccounts, color, verbose)
		printInfoNetworkHealth(os.Stdout, health, color, verbose)
		if verbose {
			printInfoKernelLimits(os.Stdout, signals.KernelLimits, color)
		}
	} else {
		// 섹션을 고르면 banner 없이 그 섹션만 정해진 순서로 출력한다. 섹션은 빈 줄로 시작하므로 맨 앞의 빈 줄만 뗀다.
		var output bytes.Buffer
		for _, section := range infoSectionNames {
			if !sections[section] {
				continue
			}
			switch section {
			case "system":
				printInfoSystem(&output, details, signals, color, verbose)
				if verbose {
					printInfoCapabilities(&output, capabilities, color)
				}
			case "network":
				printInfoNetwork(&output, interfaces, public, signals, color, verbose)
			case "disk":
				printDiskUsage(&output, disks, signals.Disks, color, verbose)
				printInfoPhysicalDisks(&output, signals.PhysicalDisks, color)
				printInfoRAID(&output, signals.RAID, color)
			case "memory":
				printInfoMemory(&output, memory, memoryErr, signals, color, verbose)
			case "process":
				printInfoProcesses(&output, processes, processErr, signals.ThreadStates, color, verbose)
			case "listen":
				printInfoListen(&output, listen, signals.TCP, hidesOtherAccounts, color, verbose)
			case "limits":
				// 기본 출력은 지원하지 않는 OS에서 이 섹션을 뺀다. 직접 고른 섹션은 Unsupported라도 보여 준다.
				printInfoNetworkHealth(&output, health, color, verbose || health == nil || !health.Supported)
				if verbose {
					printInfoKernelLimits(&output, signals.KernelLimits, color)
				}
			}
		}
		os.Stdout.WriteString(strings.TrimPrefix(output.String(), "\n"))
	}
	// 포트 요약은 info에 새로 붙은 섹션이다. sock_diag나 libproc을 막는 sandbox에서 읽지 못해도 섹션에 Unavailable만 적고,
	// 전에 0으로 끝나던 info의 exit code는 바꾸지 않는다.
	if interfaceErr != nil || diskErr != nil || memoryErr != nil || processErr != nil {
		return 1
	}
	return 0
}

const infoUsage = "edc info [section...] [--public=false] [--timeout 3s] [-v]"

// infoSectionNames는 edc info가 인자로 받는 섹션 이름이다. 순서는 전체 출력의 순서와 같고, 섹션을 고르면 이 순서로 출력한다.
var infoSectionNames = []string{"system", "network", "disk", "memory", "process", "listen", "limits"}

// infoSectionVerbose는 섹션을 골랐을 때 상세 출력을 기본으로 한다. 섹션을 고른 것은 그 부분을 자세히 보려는 것이고, 출력이
// 그 섹션으로 좁혀져 길이도 문제가 되지 않는다. 명령줄에서 -v나 --verbose를 직접 주면 그 값을 따르므로 -v=false로 짧게 볼 수 있다.
func infoSectionVerbose(sections map[string]bool, verbose, explicit bool) bool {
	if sections == nil || explicit {
		return verbose
	}
	return true
}

// parseInfoSections는 인자로 받은 섹션 이름을 모은다. 인자가 없으면 nil이고, 전체를 출력한다는 뜻이다.
func parseInfoSections(args []string) (map[string]bool, error) {
	if len(args) == 0 {
		return nil, nil
	}
	sections := map[string]bool{}
	for _, arg := range args {
		if !slices.Contains(infoSectionNames, arg) {
			return nil, errors.New(T("cli.info.unknown_section", arg, strings.Join(infoSectionNames, ", ")))
		}
		sections[arg] = true
	}
	return sections, nil
}

type infoMemory struct {
	Total, Available    uint64
	SwapUsed, SwapTotal uint64
	Basis               string
	Details             []infoMemoryDetail
	// Kernel은 -v에서만 보여 주는 줄이다. 줄마다 이름과 값의 쌍을 가진다. Linux에서만 채운다.
	Kernel [][]infoMemoryValue
}

type infoMemoryValue struct{ Name, Value string }

type infoMemoryDetail struct {
	Name  string
	Bytes uint64
}

type infoCapability struct {
	Name, State, Detail string
}

// infoSwapText는 swap 사용량이다. swap이 없는 호스트는 0 B가 아니라 none으로 적어 값이 0인 것과 구분한다.
func infoSwapText(style textStyle, used, total uint64) string {
	if total == 0 {
		return style.dim("none")
	}
	percent := float64(used) / float64(total) * 100
	return formatBytes(used) + " / " + formatBytes(total) + " " + style.level(fmt.Sprintf("(%.2f%%)", percent), newTopLimits(1, false).memory.level(percent))
}

func printInfoResources(writer io.Writer, memory infoMemory, memoryErr error, signals infoSignals, processes []topProcess, processErr error, capabilities []infoCapability, color, verbose bool) {
	printInfoMemory(writer, memory, memoryErr, signals, color, verbose)
	printInfoProcesses(writer, processes, processErr, signals.ThreadStates, color, verbose)
	if verbose {
		printInfoCapabilities(writer, capabilities, color)
	}
}

func printInfoMemory(writer io.Writer, memory infoMemory, memoryErr error, signals infoSignals, color, verbose bool) {
	style := newInfoStyle(color)
	fmt.Fprintln(writer)
	style.line(writer, style.heading("📊 Memory Status"))
	if memoryErr != nil {
		// swap은 호스트 정보에서 따로 읽으므로 메모리를 읽지 못해도 보여 준다.
		style.tree(writer, "├──", infoUnavailable(style.textStyle, memoryErr.Error()))
		style.tree(writer, "└──", style.kv("Swap", infoSwapText(style.textStyle, memory.SwapUsed, memory.SwapTotal)))
	} else {
		used := memory.Total - memory.Available
		percent := float64(used) / float64(memory.Total) * 100
		usage := formatBytes(used) + " / " + formatBytes(memory.Total) + " " + style.level(fmt.Sprintf("(%.2f%%)", percent), newTopLimits(1, false).memory.level(percent))
		headline := style.join(" · ", style.kv("Used", usage), style.kv("Available", formatBytes(memory.Available)))
		swap := style.kv("Swap", infoSwapText(style.textStyle, memory.SwapUsed, memory.SwapTotal))
		combined := style.join(" · ", headline, swap)
		if style.width > 0 && liveWidth(combined)+4 <= style.width {
			style.tree(writer, "├──", combined)
		} else {
			style.tree(writer, "├──", headline)
			style.tree(writer, "├──", swap)
		}
		if line := infoPressureLine(signals, color); line != "" {
			style.tree(writer, "├──", line)
		}
		for index := 0; index < len(memory.Details); index += 2 {
			parts := []string{style.kv(memory.Details[index].Name, formatBytes(memory.Details[index].Bytes))}
			if index+1 < len(memory.Details) {
				parts = append(parts, style.kv(memory.Details[index+1].Name, formatBytes(memory.Details[index+1].Bytes)))
			}
			branch := "├──"
			if !verbose && index+2 >= len(memory.Details) {
				branch = "└──"
			}
			style.tree(writer, branch, style.join(" · ", parts...))
		}
		if verbose {
			for _, line := range memory.Kernel {
				var parts []string
				for _, value := range line {
					parts = append(parts, style.kv(value.Name, value.Value))
				}
				style.tree(writer, "├──", style.join(" · ", parts...))
			}
			style.tree(writer, "├──", style.kv("Basis", memory.Basis))
			style.tree(writer, "└──", style.dim("Detail counters can overlap; they are not parts to add together."))
		}
	}
}

func printInfoProcesses(writer io.Writer, processes []topProcess, processErr error, threadStates *infoThreadStates, color, verbose bool) {
	style := newInfoStyle(color)
	fmt.Fprintln(writer)
	style.line(writer, style.heading("Process Snapshot"))
	if processErr != nil {
		style.tree(writer, "└──", infoUnavailable(style.textStyle, processErr.Error()))
	} else {
		threads, known := 0, 0
		for _, process := range processes {
			if process.Threads > 0 {
				threads, known = threads+process.Threads, known+1
			}
		}
		line := style.kv("Processes observed", fmt.Sprint(len(processes))) + style.dim(" · ")
		if known > 0 {
			value := fmt.Sprint(threads)
			// 읽지 못한 프로세스가 있으면 합계가 그 프로세스를 빼고 센 값이라는 것을 밝힌다.
			if known < len(processes) {
				value += " " + style.dim(fmt.Sprintf("(counted for %d of %d processes)", known, len(processes)))
			}
			line += style.kv("Threads observed", value)
		} else {
			line += style.kv("Threads", style.dim("unavailable"))
		}
		style.tree(writer, "├──", line)
		var groups []infoProcessGroup
		if verbose {
			if states := infoThreadStateLine(style, threadStates); states != "" {
				style.tree(writer, "├──", style.kv("Thread states", states))
			}
			if threadStates != nil && len(threadStates.Stuck) > 0 {
				title := "Uninterruptible (D) threads"
				if more := threadStates.Counts["D"] - len(threadStates.Stuck); more > 0 {
					title += fmt.Sprintf(" · %d more", more)
				}
				style.tree(writer, "├──", style.dim(title))
				for _, thread := range threadStates.Stuck {
					style.line(writer, style.dim("│   PID")+" "+fmt.Sprintf("%-7d ", thread.PID)+style.dim("TID")+" "+fmt.Sprintf("%-7d ", thread.TID)+thread.Command)
				}
			}
			groups = append(groups, infoZombieGroup(processes))
		}
		rows := 3
		if verbose {
			rows = 10
		}
		groups = append(groups, infoProcessGroup{title: "Top RSS", processes: infoTopProcesses(processes, rows, func(process topProcess) uint64 { return process.RSS }),
			value: func(process topProcess) string {
				return style.paint(fmt.Sprintf("%9s", infoProcessSize(process.RSS)), richSizeColor(int64(process.RSS)))
			}})
		if verbose {
			groups[len(groups)-1].note = "Resident memory; shared pages can appear in multiple processes."
			groups = append(groups,
				infoProcessGroup{title: "Top CPU time", note: "user + system time since the process started",
					processes: infoTopProcesses(processes, 5, func(process topProcess) uint64 { return uint64(process.CPUTime) }),
					value:     func(process topProcess) string { return fmt.Sprintf("%9s", svcFormatUptime(process.CPUTime)) }},
				infoProcessGroup{title: "Top threads", processes: infoTopProcesses(processes, 5, func(process topProcess) uint64 { return uint64(process.Threads) }),
					value: func(process topProcess) string { return fmt.Sprintf("%9d", process.Threads) }})
		}
		var shown []infoProcessGroup
		for _, group := range groups {
			if len(group.processes) > 0 {
				shown = append(shown, group)
			}
		}
		for index, group := range shown {
			branch, indent := "├──", "│   "
			if index == len(shown)-1 {
				branch, indent = "└──", "    "
			}
			style.tree(writer, branch, style.dim(group.title))
			if group.note != "" {
				style.line(writer, style.dim(indent+group.note))
			}
			for _, process := range group.processes {
				nameWidth := 36
				if style.width > 0 {
					nameWidth = max(8, style.width-27)
				}
				name := liveCell(ansi.Truncate(topProcessName(process.Command, 4096), nameWidth, "…"), nameWidth)
				// D 목록처럼 값이 없는 줄은 이름 칸의 공백을 끝에 남기지 않는다.
				style.write(writer, indent, indent, strings.TrimRight(style.dim("PID")+" "+fmt.Sprintf("%-7d ", process.PID)+name+" "+group.value(process), " "))
			}
		}
	}
}

// infoProcessGroup은 Process Snapshot 아래의 목록 하나다. 고른 process가 없으면 제목도 쓰지 않는다.
type infoProcessGroup struct {
	title, note string
	processes   []topProcess
	value       func(topProcess) string
}

// infoTopProcesses는 key가 큰 순서로 limit개를 고른다. key가 0인 process는 값을 모르거나 해당이 없으므로 뺀다.
func infoTopProcesses(processes []topProcess, limit int, key func(topProcess) uint64) []topProcess {
	var ordered []topProcess
	for _, process := range processes {
		if key(process) > 0 {
			ordered = append(ordered, process)
		}
	}
	sort.SliceStable(ordered, func(i, j int) bool { return key(ordered[i]) > key(ordered[j]) })
	return ordered[:min(limit, len(ordered))]
}

// infoProcessStateNames는 Linux thread state 문자를 사람이 읽는 이름으로 바꾼다. 출력 순서도 이 순서다.
var infoProcessStateNames = []struct{ code, name string }{
	{"R", "running"}, {"S", "sleeping"}, {"I", "idle kernel"}, {"D", "uninterruptible (D)"}, {"Z", "zombie"}, {"T", "stopped"}, {"t", "traced"},
}

// infoThreadStateLine은 state별 thread 수다. 세지 못했으면 빈 문자열이다. D와 zombie는 경고색으로 쓴다.
func infoThreadStateLine(style infoStyle, threads *infoThreadStates) string {
	if threads == nil || len(threads.Counts) == 0 {
		return ""
	}
	counts := maps.Clone(threads.Counts)
	var parts []string
	for _, state := range infoProcessStateNames {
		if counts[state.code] == 0 {
			continue
		}
		text := fmt.Sprintf("%d %s", counts[state.code], state.name)
		if state.code == "D" || state.code == "Z" {
			text = style.warn(text)
		}
		parts = append(parts, text)
		delete(counts, state.code)
	}
	// 위 목록에 없는 state(X, W 등)는 합쳐서 센다.
	other := 0
	for _, count := range counts {
		other += count
	}
	if other > 0 {
		parts = append(parts, fmt.Sprintf("%d other", other))
	}
	switch {
	case threads.Hidden:
		parts = append(parts, style.dim("other users' processes hidden (hidepid)"))
	case threads.Unread > 0:
		parts = append(parts, style.dim(infoCount(threads.Unread, "thread")+" unreadable"))
	}
	return strings.Join(parts, style.dim(" · "))
}

// infoZombieGroup은 zombie process 목록이다. zombie는 부모가 거두지 않은 process라 PID를 차지하고, 부모를 고쳐야 사라진다.
func infoZombieGroup(processes []topProcess) infoProcessGroup {
	var zombies []topProcess
	for _, process := range processes {
		if process.State == "Z" {
			zombies = append(zombies, process)
		}
	}
	sort.SliceStable(zombies, func(i, j int) bool { return zombies[i].PID < zombies[j].PID })
	return infoProcessGroup{title: "Zombie", processes: zombies[:min(5, len(zombies))],
		value: func(process topProcess) string { return fmt.Sprintf("parent %d", process.PPID) }}
}

// printInfoCapabilities는 -v에서만 보이는 진단 도구 지원 여부다. 섹션을 고르면 system에 붙는다.
func printInfoCapabilities(writer io.Writer, capabilities []infoCapability, color bool) {
	style := newInfoStyle(color)
	fmt.Fprintln(writer)
	style.line(writer, style.heading("Diagnostic Support"))
	for index, capability := range capabilities {
		branch := "├──"
		if index == len(capabilities)-1 {
			branch = "└──"
		}
		style.tree(writer, branch, style.kv(capability.Name, infoCapabilityState(style.textStyle, capability.State)+style.dim(" · "+infoSingleLine(capability.Detail))))
	}
}

// infoListenRows는 -v 없이 보여 줄 노출 포트의 줄 수다. info는 요약이고 전체 목록은 edc listen이 맡는다.
const infoListenRows = 5

// printInfoListen은 TCP와 UDP의 대기 소켓을 요약한다. 밖에서 닿을 수 있는지가 요약에서 묻는 것이므로
// loopback은 개수만 세고, 주소를 해석하지 못한 소켓은 노출된 쪽으로 센다. -v는 loopback까지 모두 보여 준다.
// hidesOtherAccounts는 macOS에서 root가 아니라 다른 계정의 소켓이 목록에서 빠진다는 뜻이다.
func printInfoListen(writer io.Writer, result Result, connections *infoTCPConnections, hidesOtherAccounts, color, verbose bool) {
	style := newInfoStyle(color)
	fmt.Fprintln(writer)
	style.line(writer, style.heading("Listening Ports"))
	sockets, ok := result.Metrics["sockets"].([]listenSocket)
	if !ok {
		style.tree(writer, "└──", infoUnavailable(style.textStyle, result.Summary))
		return
	}
	var tcp, udp, loopback int
	scopes := map[string]int{}
	var shown []listenSocket
	for _, socket := range sockets {
		switch socket.Proto {
		case "tcp":
			tcp++
		case "udp":
			udp++
		}
		scope := listenBindingScope(socket.Proto, socket.Address)
		scopes[scope]++
		local := scope == "loopback"
		if local {
			loopback++
		}
		if verbose || !local {
			shown = append(shown, socket)
		}
	}
	count := func(label string, value int) string { return style.dim(label) + " " + fmt.Sprint(value) }
	lines := []string{style.join(" · ", count("TCP", tcp), count("UDP", udp), infoListenExposed(style.textStyle, len(sockets)-loopback, scopes), count("Loopback", loopback))}
	lines = append(lines, style.dim("External reachability is not checked"))
	var groups []infoListenGroup
	if verbose {
		if connections != nil {
			lines = append(lines, style.kv("TCP connections", infoTCPStateLine(style.textStyle, connections.States)))
		}
		groups = infoListenGroups(style.textStyle, sockets, connections)
	}
	summaryEnd := len(lines)
	// 개수는 소켓 단위로 세고, 목록은 주소만 다른 소켓을 한 줄로 모아 그린다.
	rows := groupListenSockets(shown)
	limit := len(rows)
	if !verbose {
		limit = min(limit, infoListenRows)
	}
	// 주소 칸은 가장 긴 주소 하나의 폭이다. 넘치는 주소는 개수로 줄인다. 요약에서 긴 IPv6 주소 쌍이 모든 줄을 넓히지 않게 한다.
	widest := 0
	for _, row := range rows[:limit] {
		for _, address := range row.addresses() {
			widest = max(widest, len(address))
		}
	}
	addresses := make([]string, limit)
	addressWidth, scopeWidth := 0, 0
	for index, row := range rows[:limit] {
		all := row.addresses()
		first := packListenAddresses(all, widest)[0]
		addresses[index] = first
		if shown := strings.Count(first, ", ") + 1; shown < len(all) {
			addresses[index] = strings.TrimSuffix(first, ",") + fmt.Sprintf(" +%d", len(all)-shown)
		}
		addressWidth = max(addressWidth, len(addresses[index]))
		scopeWidth = max(scopeWidth, len(infoListenScopeLabels[row.scope()]))
	}
	for index, row := range rows[:limit] {
		socket := row.first()
		process := listenCell(socket.Process)
		if pids := row.pids(); len(pids) > 0 {
			process += style.dim(" (" + strings.Join(pids, ", ") + ")")
		}
		color := listenScopeColor(row.scope())
		address := style.paint(fmt.Sprintf("%-*s", addressWidth, addresses[index]), color)
		scope := style.paint(fmt.Sprintf("%-*s", scopeWidth, infoListenScopeLabels[row.scope()]), color)
		lines = append(lines, fmt.Sprintf("%-6d ", socket.Port)+style.dim(fmt.Sprintf("%-4s", socket.Proto))+" "+address+"  "+scope+"  "+process)
	}
	if hidden := len(rows) - limit; hidden > 0 {
		lines = append(lines, style.dim(fmt.Sprintf("… %d more · ", hidden))+style.command("edc listen"))
	}
	for _, warning := range result.Warnings {
		lines = append(lines, style.warn("Warning: "+infoSingleLine(warning)))
	}
	if hidesOtherAccounts {
		lines = append(lines, style.dim("Sockets of other accounts are hidden without root"))
	}
	// 요약 그룹은 socket 목록 앞에 둔다. -v의 목록은 수백 줄일 수 있어서 무엇이 바쁜지를 먼저 보여 준다.
	head, rest := lines[:summaryEnd], lines[summaryEnd:]
	total := len(head) + len(groups) + len(rest)
	index := 0
	next := func() (string, string) {
		index++
		if index == total {
			return "└──", "    "
		}
		return "├──", "│   "
	}
	for _, line := range head {
		branch, _ := next()
		style.tree(writer, branch, line)
	}
	for _, group := range groups {
		branch, indent := next()
		style.tree(writer, branch, style.dim(group.title))
		for _, row := range group.rows {
			style.write(writer, indent, indent, row)
		}
	}
	for _, line := range rest {
		branch, _ := next()
		style.tree(writer, branch, line)
	}
}

// printInfoKernelLimits는 network 밖에서 자주 닿는 커널 한도다. 값을 하나도 읽지 못한 OS에서는 섹션을 쓰지 않는다.
func printInfoKernelLimits(writer io.Writer, limits *infoKernelLimits, color bool) {
	if limits == nil {
		return
	}
	style := newInfoStyle(color)
	value := func(number *uint64) string {
		if number == nil {
			return "unavailable"
		}
		return fmt.Sprint(*number)
	}
	tasks := value(limits.Tasks) + " / " + value(limits.PIDMax) + " pid_max"
	if limits.Tasks != nil && limits.PIDMax != nil && *limits.PIDMax > 0 {
		usage := float64(*limits.Tasks) / float64(*limits.PIDMax) * 100
		tasks += " " + style.level(fmt.Sprintf("(%.1f%%)", usage), topThreshold{warn: 80, danger: 95}.level(usage))
	}
	lines := []string{
		style.kv("Tasks", style.join(" · ", tasks, "threads-max="+value(limits.ThreadsMax))),
		style.kv("inotify per user", style.join(" · ", "watches="+value(limits.InotifyWatches), "instances="+value(limits.InotifyInstances))),
		style.kv("Memory maps per process", value(limits.MaxMapCount)),
	}
	fmt.Fprintln(writer)
	style.line(writer, style.heading("Kernel Limits"))
	for index, line := range lines {
		branch := "├──"
		if index == len(lines)-1 {
			branch = "└──"
		}
		style.tree(writer, branch, line)
	}
}

// infoListenGroupRows는 -v의 요약 목록 하나에 담는 줄 수다.
const infoListenGroupRows = 5

// infoListenGroup은 -v에서 socket 목록 앞에 두는 요약 하나다. 줄이 없으면 제목도 쓰지 않는다.
type infoListenGroup struct {
	title string
	rows  []string
}

// infoTCPStateOrder는 연결 상태를 적는 순서다. established는 0이어도 적고 나머지는 0이 아닐 때만 적는다.
var infoTCPStateOrder = []string{"established", "syn-sent", "syn-recv", "fin-wait1", "fin-wait2", "time-wait", "close", "close-wait", "last-ack", "closing"}

func infoTCPStateLine(style textStyle, states map[string]int) string {
	var parts []string
	for _, state := range infoTCPStateOrder {
		if count := states[state]; count > 0 || state == "established" {
			parts = append(parts, fmt.Sprintf("%d %s", count, state))
		}
	}
	return style.join(" · ", parts...)
}

// infoListenGroups는 받은 연결이 많은 포트, 대기 socket이 많은 process, accept 큐가 쌓인 TCP listener를 고른다.
func infoListenGroups(style textStyle, sockets []listenSocket, tcp *infoTCPConnections) []infoListenGroup {
	owner := map[int]string{}
	type processCount struct {
		name    string
		sockets int
		pids    map[string]bool
	}
	var processes []*processCount
	byName := map[string]*processCount{}
	var backlog []string
	for _, socket := range sockets {
		name := listenCell(socket.Process)
		if socket.Proto == "tcp" && owner[socket.Port] == "" {
			owner[socket.Port] = name
		}
		count := byName[name]
		if count == nil {
			count = &processCount{name: name, pids: map[string]bool{}}
			byName[name] = count
			processes = append(processes, count)
		}
		count.sockets++
		if socket.PID != "" {
			count.pids[socket.PID] = true
		}
		if socket.Proto == "tcp" && socket.HasQueue && socket.RecvQ > 0 {
			backlog = append(backlog, style.warn(fmt.Sprintf("%-6d %-20s %d/%d", socket.Port, name, socket.RecvQ, socket.SendQ)))
		}
	}
	var groups []infoListenGroup
	if tcp != nil {
		ports := slices.Collect(maps.Keys(tcp.Inbound))
		slices.SortFunc(ports, func(a, b int) int { return cmp.Or(tcp.Inbound[b]-tcp.Inbound[a], a-b) })
		var rows []string
		for _, port := range ports[:min(len(ports), infoListenGroupRows)] {
			rows = append(rows, fmt.Sprintf("%-6d %-20s %d", port, cmp.Or(owner[port], "-"), tcp.Inbound[port]))
		}
		groups = append(groups, infoListenGroup{"Inbound connections by port (established)", rows})
	}
	slices.SortStableFunc(processes, func(a, b *processCount) int { return b.sockets - a.sockets })
	var rows []string
	for _, process := range processes[:min(len(processes), infoListenGroupRows)] {
		row := fmt.Sprintf("%-20s %s", process.name, infoCount(process.sockets, "socket"))
		if len(process.pids) > 1 {
			row += style.dim(fmt.Sprintf(" · %d processes", len(process.pids)))
		}
		rows = append(rows, row)
	}
	groups = append(groups, infoListenGroup{"Listening sockets by process", rows})
	if len(backlog) > 0 {
		groups = append(groups, infoListenGroup{"Accept queue backlog (queued/limit)", backlog[:min(len(backlog), infoListenGroupRows)]})
	}
	var shown []infoListenGroup
	for _, group := range groups {
		if len(group.rows) > 0 {
			shown = append(shown, group)
		}
	}
	return shown
}

// infoListenScopeLabels는 바인딩 범위를 info에 적는 말이다. info는 영어로 적으므로 edc listen의 번역 키를 쓰지 않는다.
var infoListenScopeLabels = map[string]string{
	"all":      "all interfaces",
	"specific": "specific address",
	"loopback": "loopback",
	"unknown":  "unknown",
}

// infoListenExposed는 노출된 소켓의 수와 범위별 내역이다. 0인 범위는 적지 않는다.
func infoListenExposed(style textStyle, exposed int, scopes map[string]int) string {
	var parts []string
	for _, scope := range []string{"all", "specific", "unknown"} {
		if scopes[scope] > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", scope, scopes[scope]))
		}
	}
	text := style.dim("Non-loopback bindings") + " " + fmt.Sprint(exposed)
	if len(parts) > 0 {
		text += style.dim(" (" + strings.Join(parts, " · ") + ")")
	}
	return text
}

func infoSingleLine(value string) string {
	return strings.Join(strings.Fields(value), " ")
}

// infoUnavailable은 읽지 못한 섹션의 줄이다. 값이 0인 것과 구분되도록 노랑이다.
func infoUnavailable(style textStyle, reason string) string {
	return style.warn("Unavailable: " + infoSingleLine(reason))
}

// infoCapabilityState는 진단 기능의 상태 색이다. 이 OS에서 원래 없는 기능은 문제가 아니라서 회색이다.
func infoCapabilityState(style textStyle, state string) string {
	switch state {
	case "available", "available for current process", "prerequisites met":
		return style.good(state)
	case "unavailable", "unknown", "permission required":
		return style.warn(state)
	case "unsupported":
		return style.dim(state)
	}
	return state
}

func printInfo(writer io.Writer, version string, details hostDetails, interfaces []interfaceDetails, disks []diskDetails, public *publicNetworkInfo, signals infoSignals, color, verbose bool) {
	style := newInfoStyle(color)
	// banner가 이미 버전을 담으므로 Version 줄을 따로 두지 않는다.
	fmt.Fprintf(writer, "%s\n", formatBanner(version, color))
	if verbose {
		fmt.Fprintln(writer)
		style.line(writer, style.dim("Description :")+" This command displays server resource information.")
		style.line(writer, style.dim("Author      :")+" "+author)
	}
	printInfoSystem(writer, details, signals, color, verbose)
	printInfoNetwork(writer, interfaces, public, signals, color, verbose)
	printDiskUsage(writer, disks, signals.Disks, color, verbose)
	printInfoPhysicalDisks(writer, signals.PhysicalDisks, color)
	printInfoRAID(writer, signals.RAID, color)
}

// printInfoRAID는 RAID 컨트롤러마다 배터리, 가상 디스크, 물리 디스크를 쓴다. 디스크 줄의 SAS 값은 check.storage와 같은 기준으로
// 색을 칠한다. 컨트롤러가 없으면 아무것도 쓰지 않는다.
func printInfoRAID(writer io.Writer, controllers []checkRAIDController, color bool) {
	if len(controllers) == 0 {
		return
	}
	style := newInfoStyle(color)
	fmt.Fprintln(writer)
	style.line(writer, style.heading("🧱 RAID Controllers"))
	for index, controller := range controllers {
		branch, indent := "├──", "│   "
		if index == len(controllers)-1 {
			branch, indent = "└──", "    "
		}
		battery := "no battery"
		if controller.Battery != nil {
			battery = style.good("battery ok")
			if problems := controller.Battery.problems(); len(problems) > 0 {
				battery = style.warn("battery: " + strings.Join(problems, ", "))
			}
		}
		style.tree(writer, branch, style.kv(controller.Name, battery))
		for _, volume := range controller.Volumes {
			parts := []string{megaraidLDState(volume.State)}
			if volume.State != 3 {
				parts[0] = style.bad(parts[0])
			}
			if volume.CacheKnown {
				cache := "write-through"
				if volume.CurrentCache&megaraidCacheWriteBack != 0 {
					cache = "write-back"
				}
				if volume.writeThrough() {
					cache = style.warn(cache + " (fell back from write-back)")
				}
				parts = append(parts, cache)
			}
			style.write(writer, indent, indent, style.kv(fmt.Sprintf("virtual disk %d", volume.Target), strings.Join(parts, style.dim(" · "))))
		}
		for _, disk := range controller.Disks {
			style.write(writer, indent, indent, style.kv(fmt.Sprintf("slot %d", disk.Slot), infoRAIDDiskLine(style.textStyle, disk)))
		}
	}
}

// infoRAIDDiskLine은 RAID 디스크 한 줄이다. SAS 값 가운데 읽지 못한 것은 뺀다.
func infoRAIDDiskLine(style textStyle, disk checkRAIDDisk) string {
	state := megaraidPDState(disk.State)
	switch disk.State {
	case 0x01, 0x10, 0x11:
		state = style.bad(state)
	case 0x14, 0x20:
		state = style.warn(state)
	}
	parts := []string{disk.Model, state}
	counter := func(label string, value uint64) {
		text := fmt.Sprintf("%s %d", label, value)
		if value > 0 {
			text = style.warn(text)
		}
		parts = append(parts, text)
	}
	counter("media errors", uint64(disk.MediaErrors))
	if disk.PredFail > 0 {
		counter("predictive failures", uint64(disk.PredFail))
	}
	if ata := disk.ATA; ata != nil {
		parts = append(parts, infoATAParts(style, ata)...)
	}
	if sas := disk.SAS; sas != nil {
		parts = append(parts, infoSASParts(style, sas)...)
	}
	return strings.Join(parts, style.dim(" · "))
}

// infoSASParts는 SAS 디스크가 log page로 알려 준 값이다. check.storage와 같은 기준으로 색을 칠한다.
func infoSASParts(style textStyle, sas *checkSASHealth) []string {
	var parts []string
	counter := func(label string, value uint64) {
		text := fmt.Sprintf("%s %d", label, value)
		if value > 0 {
			text = style.warn(text)
		}
		parts = append(parts, text)
	}
	if sas.IE != nil {
		health := style.good("SMART ok")
		if sas.IE[0] != 0 {
			health = style.warn("SMART " + sasIECode(*sas.IE))
			if sas.failing() {
				health = style.bad("SMART failure predicted (" + sasIECode(*sas.IE) + ")")
			}
		}
		parts = append(parts, health)
	}
	if sas.Temperature != nil {
		text := fmt.Sprintf("%d °C", *sas.Temperature)
		if sas.hot() {
			text = style.bad(text)
		}
		parts = append(parts, text)
	}
	if powerOn, ok := sas.powerOn(); ok {
		parts = append(parts, fmt.Sprintf("%d power-on hours", int(powerOn.Hours())))
	}
	for _, uncorrected := range []struct {
		label string
		value *uint64
	}{{"uncorrected reads", sas.ReadUncorrected}, {"uncorrected writes", sas.WriteUncorrected}, {"uncorrected verifies", sas.VerifyUncorrected}} {
		if uncorrected.value != nil {
			counter(uncorrected.label, *uncorrected.value)
		}
	}
	if sas.GrownDefects != nil {
		counter("grown defects", *sas.GrownDefects)
	}
	return parts
}

// printInfoPhysicalDisks는 물리 디스크마다 크기, 종류, 모델을 쓰고 그 아래에 디스크 위의 마운트를 쓴다. 디스크가 없으면 아무것도
// 쓰지 않는다. 마운트 목록만으로는 LVM이나 multipath 아래의 실제 디스크가 보이지 않는다.
func printInfoPhysicalDisks(writer io.Writer, disks []infoPhysicalDisk, color bool) {
	if len(disks) == 0 {
		return
	}
	style := newInfoStyle(color)
	fmt.Fprintln(writer)
	style.line(writer, style.heading("💽 Physical Disks"))
	for index, disk := range disks {
		branch, indent := "├──", "│   "
		if index == len(disks)-1 {
			branch, indent = "└──", "    "
		}
		parts := []string{formatBytes(disk.Size)}
		for _, part := range []string{disk.Kind, disk.Model} {
			if part != "" {
				parts = append(parts, part)
			}
		}
		style.tree(writer, branch, style.kv(fmt.Sprintf("%-10s", disk.Name), strings.Join(parts, style.dim(" · "))))
		if disk.Health != nil {
			style.write(writer, indent, indent, style.kv("health", infoNVMeHealthLine(style.textStyle, *disk.Health)))
		}
		var health []string
		if disk.ATA != nil {
			health = infoATAParts(style.textStyle, disk.ATA)
		}
		if disk.SAS != nil {
			health = infoSASParts(style.textStyle, disk.SAS)
		}
		if len(health) > 0 {
			style.write(writer, indent, indent, style.kv("health", strings.Join(health, style.dim(" · "))))
		}
		if len(disk.Mounts) > 0 {
			style.write(writer, indent, indent, style.kv("mounts", strings.Join(disk.Mounts, ", ")))
		}
	}
}

// infoNVMeHealthLine은 NVMe 건강 줄이다. check.storage와 같은 기준으로 색을 칠한다. 누적 쓰기는 TB로, 1000 TB부터는 PB로 적는다.
func infoNVMeHealthLine(style textStyle, health nvmeHealth) string {
	wear := float64(health.PercentageUsed)
	written := float64(health.DataUnitsWritten) * 512000 / 1e12
	writtenText := fmt.Sprintf("%.1f TB written", written)
	if written >= 1000 {
		writtenText = fmt.Sprintf("%.2f PB written", written/1000)
	}
	parts := []string{
		style.level(fmt.Sprintf("wear %d%%", health.PercentageUsed), checkWearLimits.level(wear)),
		fmt.Sprintf("spare %d%%", health.AvailableSpare),
		fmt.Sprintf("%d °C", health.TemperatureC),
		writtenText,
		fmt.Sprintf("%d power-on hours", health.PowerOnHours),
	}
	if health.spareLow() {
		parts[1] = style.bad(parts[1] + " (below threshold)")
	}
	if health.MediaErrors > 0 {
		parts = append(parts, style.warn(fmt.Sprintf("media errors %d", health.MediaErrors)))
	} else {
		parts = append(parts, style.good("media errors 0"))
	}
	if health.CriticalWarning != 0 {
		parts = append(parts, style.bad(fmt.Sprintf("critical warning 0x%02x", health.CriticalWarning)))
	}
	return style.join(" · ", parts...)
}

// 아래 섹션 출력은 모두 빈 줄로 시작한다. 이어서 출력하면 섹션 사이가 한 줄씩 띄워진다.

func printInfoSystem(writer io.Writer, details hostDetails, signals infoSignals, color, verbose bool) {
	style := newInfoStyle(color)
	fmt.Fprintln(writer)
	style.line(writer, style.heading("🖥️  System Information"))
	limits := newTopLimits(details.Cores, false)
	loads := make([]string, 0, len(details.Load))
	for _, load := range details.Load {
		loads = append(loads, style.level(fmt.Sprintf("%.2f", load), limits.load.level(load)))
	}
	style.tree(writer, "├──", style.join(" · ", style.kv("Hostname", details.Hostname), topHostOS(details), details.Machine))
	style.tree(writer, "├──", style.join(" · ", style.kv("CPU", details.Model), fmt.Sprint(details.Cores)+" "+style.dim("cores"), style.dim("RAM")+" "+formatBytes(details.MemoryTotal)))
	style.tree(writer, "├──", style.join(" · ", style.kv("Load", strings.Join(loads, "/")+" "+style.dim("(1/5/15m)")), style.kv("Uptime", formatDuration(details.Uptime))))
	if details.PythonVersion != "" {
		style.tree(writer, "├──", style.kv("Runtime", style.join(" · ", "Python "+details.PythonVersion, "Go "+runtime.Version())))
	} else {
		style.tree(writer, "├──", style.kv("Runtime", "Go "+runtime.Version()))
	}
	if line := infoPlatformLine(signals); line != "" {
		style.tree(writer, "├──", style.kv("Platform", line))
	}
	if line := infoClockLine(signals.Clock); line != "" {
		style.tree(writer, "├──", style.kv("Clock", line))
	}
	if verbose {
		style.tree(writer, "├──", style.join(" · ", style.kv("System", details.System), style.kv("Release", details.Release)))
		style.tree(writer, "├──", style.kv("Processor", details.Processor))
		if line := infoFileHandlesLine(signals.FileHandles); line != "" {
			style.tree(writer, "├──", style.kv("Open files (system)", line))
		}
		for _, line := range infoSystemDetailLines(style.textStyle, signals.System) {
			style.tree(writer, "├──", line)
		}
		booted := time.Now().Add(-details.Uptime)
		style.tree(writer, "├──", style.join(" · ", style.kv("Booted", booted.Format("2006-01-02 15:04")), style.kv("Timezone", infoTimezone(booted))))
	}
	style.tree(writer, "└──", style.kv("Files (edc soft/hard)", formatLimit(details.RLimitSoft)+"/"+formatLimit(details.RLimitHard)))
}

// infoTaintFlags는 /proc/sys/kernel/tainted의 bit와 그 뜻이다. serious는 커널이 실제로 문제를 겪었다는 bit다.
var infoTaintFlags = []struct {
	bit     uint
	label   string
	serious bool
}{
	{0, "P proprietary module", false}, {1, "F module force-loaded", false}, {2, "S unsafe SMP", false},
	{3, "R module force-unloaded", false}, {4, "M machine check", true}, {5, "B bad page", true},
	{6, "U taint requested by user", false}, {7, "D kernel oops", true}, {8, "A ACPI table overridden", false},
	{9, "W kernel warning", true}, {10, "C staging driver", false}, {11, "I firmware workaround", false},
	{12, "O out-of-tree module", false}, {13, "E unsigned module", false}, {14, "L soft lockup", true},
	{15, "K live patched", false}, {16, "X auxiliary", false}, {17, "T randstruct build", false}, {18, "N in-kernel test", false},
}

// infoTaintText는 taint 값을 뜻으로 바꾼다. 배포판이 쓰는 그 밖의 bit는 번호로 적는다.
func infoTaintText(style textStyle, taint uint64) string {
	if taint == 0 {
		return style.good("none")
	}
	var parts []string
	for _, flag := range infoTaintFlags {
		if taint&(1<<flag.bit) == 0 {
			continue
		}
		taint &^= 1 << flag.bit
		if flag.serious {
			parts = append(parts, style.warn(flag.label))
		} else {
			parts = append(parts, flag.label)
		}
	}
	for bit := uint(0); bit < 64; bit++ {
		if taint&(1<<bit) != 0 {
			parts = append(parts, fmt.Sprintf("bit %d", bit))
		}
	}
	return style.join(" · ", parts...)
}

// infoSystemDetailLines는 Linux에서 읽은 CPU 구성과 firmware, 보안 모듈, taint 줄이다. 읽지 못한 줄은 뺀다.
func infoSystemDetailLines(style textStyle, details *infoSystemDetails) []string {
	if details == nil {
		return nil
	}
	var lines []string
	if details.Threads > 0 {
		parts := []string{infoCount(details.Sockets, "socket"), infoCount(details.Cores, "core"), infoCount(details.Threads, "thread")}
		if details.NUMANodes > 0 {
			parts = append(parts, infoCount(details.NUMANodes, "NUMA node"))
		}
		if details.Virtualization != "" {
			parts = append(parts, details.Virtualization)
		}
		lines = append(lines, style.kv("CPU topology", style.join(" · ", parts...)))
	}
	if details.Governor != "" || details.FreqDriver != "" {
		lines = append(lines, style.kv("CPU frequency", style.join(" · ", "governor="+cmp.Or(details.Governor, "unknown"), "driver="+cmp.Or(details.FreqDriver, "unknown"))))
	}
	if details.Firmware != "" {
		lines = append(lines, style.kv("Firmware", details.Firmware))
	}
	if details.Security != "" {
		lines = append(lines, style.kv("Security module", details.Security))
	}
	if details.Taint != nil {
		lines = append(lines, style.kv("Kernel taint", infoTaintText(style, *details.Taint)))
	}
	return lines
}

// infoCount는 수와 단위다. 1이면 단수로 적는다.
func infoCount(count int, unit string) string {
	if count == 1 {
		return "1 " + unit
	}
	return fmt.Sprintf("%d %ss", count, unit)
}

// infoTimezone은 /etc/localtime이 가리키는 zoneinfo 이름과 그 시각의 약어와 UTC 차이다. 링크가 아니면 약어만 쓴다.
func infoTimezone(at time.Time) string {
	abbreviation, _ := at.Zone()
	zone := abbreviation + " " + at.Format("-07:00")
	if target, err := os.Readlink("/etc/localtime"); err == nil {
		if _, name, found := strings.Cut(target, "zoneinfo/"); found {
			return name + " (" + zone + ")"
		}
	}
	return zone
}

func printInfoNetwork(writer io.Writer, interfaces []interfaceDetails, public *publicNetworkInfo, signals infoSignals, color, verbose bool) {
	style := newInfoStyle(color)
	fmt.Fprintln(writer)
	style.line(writer, style.heading("🛜 Network Interface"))
	// 조회하지 못하면 줄 자체를 빼서 없는 값을 설명하지 않는다.
	if public != nil {
		line := public.IP
		if public.Org != "" {
			line += style.dim(" · ") + public.Org
		}
		style.tree(writer, "├──", style.kv("Public IP", line))
		// 기관과 지역은 -v에서 ipinfo가 답했을 때만 있다.
		if public.City != "" || public.Region != "" || public.Country != "" || public.Timezone != "" {
			style.tree(writer, "├──", style.kv("Region", fmt.Sprintf("%s, %s, %s", public.City, public.Region, public.Country)+style.dim(" · ")+public.Timezone))
		}
	}
	dns := signals.DNS
	dns.Config.Search = nil
	style.tree(writer, "├──", style.kv("DNS", infoDNSLine(dns)))
	if len(signals.DNS.Config.Search) > 0 {
		style.tree(writer, "├──", style.kv("Search domains", style.join(" · ", signals.DNS.Config.Search...)))
	}
	if signals.IPv6Default != "" {
		style.tree(writer, "├──", style.kv("IPv6 default route", signals.IPv6Default))
	}
	// -v는 인터페이스와 bond 상세를 Local IP 아래에 더 붙이므로 Local IP가 마지막 가지가 아니다.
	showInterfaces := verbose && len(signals.Interfaces) > 0
	showBonds := verbose && len(signals.Bonds) > 0
	branch, indent := "└──", "    "
	if showInterfaces || showBonds {
		branch, indent = "├──", "│   "
	}
	style.tree(writer, branch, style.dim("Local IP"))
	for index, iface := range infoInterfacesByRoute(interfaces) {
		branch := "├──"
		if index == len(interfaces)-1 {
			branch = "└──"
		}
		detail := ""
		if speed := signals.LinkSpeeds[iface.Name]; speed != "" {
			detail = style.dim(" · ") + speed
		}
		if iface.Gateway != "" {
			detail += style.dim(" · default · ") + style.kv("Gateway", iface.Gateway)
		}
		tags := ""
		if kinds := infoInterfaceTags(iface); len(kinds) > 0 {
			tags = style.dim(" · " + strings.Join(kinds, ", "))
		}
		style.line(writer, style.dim(indent+branch)+" "+style.kv(fmt.Sprintf("%-15s", iface.Name), infoInterfaceCIDR(iface)+detail+tags))
	}
	if showInterfaces {
		branch, indent := "└──", "    "
		if showBonds {
			branch, indent = "├──", "│   "
		}
		style.tree(writer, branch, style.dim("Interfaces"))
		for index, iface := range signals.Interfaces {
			branch := "├──"
			if index == len(signals.Interfaces)-1 {
				branch = "└──"
			}
			style.line(writer, style.dim(indent+branch)+" "+infoInterfaceLine(iface))
		}
	}
	if showBonds {
		printInfoBonds(writer, style, signals.Bonds)
	}
}

// printInfoBonds는 bond마다 모드와 속도를 쓰고, 그 아래에 slave별 속도와 상태를 쓴다. active-backup의 bond 속도는 활성 slave의
// 속도뿐이라, 백업 slave가 느리거나 내려가 있어도 bond 줄에는 드러나지 않는다.
func printInfoBonds(writer io.Writer, style infoStyle, bonds []checkBond) {
	style.tree(writer, "└──", style.dim("Bonds"))
	for index, bond := range bonds {
		branch, indent := "├──", "    │   "
		if index == len(bonds)-1 {
			branch, indent = "└──", "        "
		}
		var parts []string
		if bond.Mode != "" {
			parts = append(parts, bond.Mode)
		}
		if bond.Mbps > 0 {
			parts = append(parts, formatLinkSpeed(bond.Mbps))
		}
		style.line(writer, style.dim("    "+branch)+" "+style.kv(fmt.Sprintf("%-15s", bond.Name), strings.Join(parts, style.dim(" · "))))
		for slaveIndex, slave := range bond.Slaves {
			branch := "├──"
			if slaveIndex == len(bond.Slaves)-1 {
				branch = "└──"
			}
			style.line(writer, style.dim(indent+branch)+" "+style.kv(fmt.Sprintf("%-11s", slave.Name), infoBondSlaveLine(style, bond, slave)))
		}
	}
}

// infoBondSlaveLine은 slave 하나의 속도와 상태다. mii_status가 up이 아니면 그 값을 그대로 보여 준다.
func infoBondSlaveLine(style infoStyle, bond checkBond, slave checkBondSlave) string {
	// speed를 읽지 못한 것과 링크가 없는 것은 다르다. MII가 down일 때만 링크가 없다고 적는다.
	speed := "speed unknown"
	switch {
	case slave.Mbps > 0:
		speed = formatLinkSpeed(slave.Mbps)
	case slave.MII == "down":
		speed = "no link"
	}
	var states []string
	if slave.MII != "" && slave.MII != "up" {
		states = append(states, slave.MII)
	}
	// balance-tlb·alb도 active_slave를 알리지만 backup 관계가 아니다.
	if bond.Mode == "active-backup" && bond.Active != "" {
		if slave.Name == bond.Active {
			states = append(states, "active")
		} else {
			states = append(states, "backup")
		}
	}
	if len(states) == 0 {
		return speed
	}
	return speed + style.dim(" · "+strings.Join(states, ", "))
}

// infoInterfacesByRoute는 기본 경로를 가진 인터페이스를 맨 위로 올린다. 나머지의 순서는 그대로다.
func infoInterfacesByRoute(interfaces []interfaceDetails) []interfaceDetails {
	ordered := append([]interfaceDetails(nil), interfaces...)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].Gateway != "" && ordered[j].Gateway == "" })
	return ordered
}

// infoTunnelPrefixes는 터널 인터페이스의 이름 규칙이다. 주소만으로는 터널을 알 수 없어 이름으로 판단한다.
var infoTunnelPrefixes = []string{"utun", "tun", "tap", "wg", "tailscale", "ppp"}

// infoInterfaceTags는 주소만 보고 헷갈리는 인터페이스에 붙이는 말이다. 링크 로컬은 DHCP를 받지 못해 자동으로 정한 주소이고,
// 네트워크 주소는 호스트 비트가 모두 0이라 보통 호스트 주소가 아니다. /31과 /32는 호스트 주소로 쓰므로 뺀다.
func infoInterfaceTags(iface interfaceDetails) []string {
	var tags []string
	for _, prefix := range infoTunnelPrefixes {
		if strings.HasPrefix(iface.Name, prefix) {
			tags = append(tags, "tunnel")
			break
		}
	}
	address, err := netip.ParseAddr(iface.Address)
	if err != nil {
		return tags
	}
	if address.IsLinkLocalUnicast() {
		tags = append(tags, "link-local")
	}
	if mask := net.ParseIP(iface.Mask).To4(); mask != nil {
		if ones, _ := net.IPMask(mask).Size(); ones > 0 && ones <= 30 && net.IP(address.AsSlice()).Equal(net.IP(address.AsSlice()).Mask(net.IPMask(mask))) {
			tags = append(tags, "network address")
		}
	}
	return tags
}

// infoProcessSize는 프로세스의 상주 메모리다. 다른 섹션이 GB로 적으므로 단위를 맞추고, 작은 값은 MB와 KB로 내려 0.00 GB가 되지 않게 한다.
func infoProcessSize(bytes uint64) string {
	const mib = 1024 * 1024
	switch {
	case bytes >= 1024*mib:
		return formatBytes(bytes)
	case bytes >= mib:
		return fmt.Sprintf("%.1f MB", float64(bytes)/mib)
	default:
		return fmt.Sprintf("%.0f KB", float64(bytes)/1024)
	}
}

// apfsVolumeDevice는 APFS 볼륨의 장치 이름이다. 한 컨테이너의 볼륨은 disk3s1, disk3s3, disk3s1s1처럼 같은 diskN을 앞에 둔다.
var apfsVolumeDevice = regexp.MustCompile(`^/dev/(disk\d+)s\d+(s\d+)*$`)

// diskFamily는 용량을 나눠 쓰는 장치의 묶음이다. 파일시스템이 APFS로 확인된 볼륨은 컨테이너 단위로 묶는다. 그 밖의 장치와 종류를 모르는
// 경우는 이름이 같을 때만 같은 묶음이다. diskNsM이라는 이름만으로는 APFS인지 알 수 없어, 한 디스크의 다른 파티션을 잘못 묶을 수 있다.
func diskFamily(device, fsType string) string {
	if fsType == "apfs" {
		if match := apfsVolumeDevice.FindStringSubmatch(device); match != nil {
			return match[1]
		}
	}
	return device
}

// collapseSharedDisks는 같은 장치 묶음에서 용량과 사용량이 바이트까지 같은 마운트를 한 줄로 접는다. APFS는 한 컨테이너의 볼륨이 용량을 나눠 쓰고,
// bind mount와 btrfs subvolume은 한 장치를 여러 경로에 붙이므로 같은 디스크가 여러 줄로 보인다. 장치가 다르면 수치가 같아도 접지 않는다.
// 대표는 경로가 가장 짧은 마운트이고, 두 번째 값은 대표 마운트가 대신한 마운트의 수이며 접은 것이 없으면 비어 있다.
func collapseSharedDisks(disks []diskDetails) ([]diskDetails, map[string]int) {
	type volume struct {
		family      string
		used, total uint64
	}
	representative := map[volume]string{}
	counts := map[volume]int{}
	for _, disk := range disks {
		key := volume{diskFamily(disk.Device, disk.FSType), disk.Used, disk.Total}
		counts[key]++
		if current, ok := representative[key]; !ok || len(disk.Mount) < len(current) {
			representative[key] = disk.Mount
		}
	}
	shown := make([]diskDetails, 0, len(disks))
	shared := map[string]int{}
	for _, disk := range disks {
		key := volume{diskFamily(disk.Device, disk.FSType), disk.Used, disk.Total}
		if representative[key] != disk.Mount {
			continue
		}
		shown = append(shown, disk)
		if counts[key] > 1 {
			shared[disk.Mount] = counts[key]
		}
	}
	return shown, shared
}

func printDiskUsage(writer io.Writer, disks []diskDetails, signals map[string]diskSignal, color, verbose bool) {
	printDiskUsageStyled(writer, disks, signals, newInfoStyle(color), verbose)
}

func printDiskUsageStyled(writer io.Writer, disks []diskDetails, signals map[string]diskSignal, style infoStyle, verbose bool) {
	color := style.color
	fmt.Fprintln(writer)
	style.line(writer, style.heading("💾 Disk Usage"))
	visible := visibleDisks(disks)
	shared := map[string]int{}
	if !verbose {
		visible, shared = collapseSharedDisks(visible)
	}
	for index, disk := range visible {
		branch := "├──"
		if index == len(visible)-1 {
			branch = "└──"
		}
		indent := "│   "
		if index == len(visible)-1 {
			indent = "    "
		}
		label := disk.Mount
		if !verbose && style.width > 0 {
			label = infoMountLabel(label, max(1, style.width-4))
		}
		usage := style.kv("Used", formatBytes(disk.Used)+" / "+formatBytes(disk.Total))
		free := uint64(0)
		if disk.Total > disk.Used {
			free = disk.Total - disk.Used
		}
		usage += style.dim(" · ") + style.kv("Free", formatBytes(free))
		bar := formatUsageBar(disk.Percent, color)
		row := label + "  " + usage + "  " + bar
		if style.width <= 0 || liveWidth(row)+4 <= style.width {
			style.tree(writer, branch, row)
		} else {
			style.tree(writer, branch, label)
			if liveWidth(usage+"  "+bar)+4 <= style.width {
				style.write(writer, indent, indent, usage+"  "+bar)
			} else {
				style.write(writer, indent, indent, usage)
				style.write(writer, indent, indent, bar)
			}
		}
		if warning := strings.TrimSpace(diskSignalSuffix(signals[disk.Mount])); warning != "" {
			style.write(writer, indent, indent, style.warn(warning))
		}
		device := style.kv("Device", disk.Device)
		if count := shared[disk.Mount]; count > 1 {
			device += style.dim(fmt.Sprintf(" · %d mounts", count))
		}
		if verbose {
			device += infoDiskFilesystem(style, disk, signals[disk.Mount])
		}
		style.write(writer, indent, indent, device)
		// 마운트 옵션은 -v에서만 읽으므로 기본 출력에서는 비어 있다.
		if options := signals[disk.Mount].Options; options != "" {
			style.write(writer, indent, indent, style.kv("options", options))
		}
		// 지워진 파일의 목록은 길어서 -v에서만 보인다.
		if verbose {
			for _, line := range deletedOpenLines(signals[disk.Mount].DeletedOpen) {
				style.write(writer, indent, indent, style.kv("deleted-open", line))
			}
		}
	}
	if images := countDiskImages(disks); images > 0 {
		noun := "disk images"
		if images == 1 {
			noun = "disk image"
		}
		style.line(writer, style.dim(fmt.Sprintf("    %d %s hidden · edc disk check", images, noun)))
	}
}

// infoDiskFilesystem은 -v의 Device 줄 뒤에 붙는 파일시스템 종류와 inode 사용률, 사용/전체 개수다. 기본 출력은 inode가 경고 수준일 때만 보인다.
func infoDiskFilesystem(style infoStyle, disk diskDetails, signal diskSignal) string {
	text := ""
	if fsType := cmp.Or(disk.FSType, signal.FSType); fsType != "" {
		text += style.dim(" · ") + fsType
	}
	if signal.InodesTotal > 0 {
		text += style.dim(" · ") + fmt.Sprintf("inodes %.1f%% (%d/%d)", float64(signal.InodesUsed)/float64(signal.InodesTotal)*100, signal.InodesUsed, signal.InodesTotal)
	}
	return text
}

func countDiskImages(disks []diskDetails) int {
	count := 0
	for _, disk := range disks {
		if disk.Image != "" {
			count++
		}
	}
	return count
}

const (
	// diskBarWidth는 사용률 막대의 칸 수다. 한 칸이 5%다.
	diskBarWidth = 20
	diskBarFull  = "█"
	diskBarEmpty = "░"
)

// diskPseudoDevices는 저장 장치를 쓰지 않는 파일 시스템이다. tmpfs는 램을 쓰고,
// overlay는 container layer라 그 아래 디스크를 다시 센다.
var diskPseudoDevices = map[string]bool{"tmpfs": true, "devtmpfs": true, "overlay": true, "shm": true}

// diskHiddenPrefixes는 숨기는 mount 경로다. snap은 package마다 읽기 전용 image를 하나씩 붙여
// 디스크 한 대를 수십 줄로 늘린다. loop device 자체는 숨기지 않으므로 직접 붙인 image는 남는다.
var diskHiddenPrefixes = []string{"/System/Volumes/", "/private/var/run/", "/snap/"}

// diskHiddenRoots는 그 자신과 하위 경로를 모두 숨기는 mount다.
var diskHiddenRoots = []string{"/dev", "/proc", "/sys"}

// hiddenDisk는 실제 저장 장치를 나타내지 않는 항목이다. os.Stat을 쓰지 않아 어느 platform에서도 검사할 수 있다.
func hiddenDisk(disk diskDetails) bool {
	if disk.Total == 0 || diskPseudoDevices[disk.Device] || disk.Image != "" {
		return true
	}
	for _, prefix := range diskHiddenPrefixes {
		if strings.HasPrefix(disk.Mount, prefix) {
			return true
		}
	}
	for _, root := range diskHiddenRoots {
		if disk.Mount == root || strings.HasPrefix(disk.Mount, root+"/") {
			return true
		}
	}
	return false
}

// diskLimits는 디스크 사용률의 경고와 위험 기준이다. top의 memory 기준과 같다.
var diskLimits = topThreshold{warn: 90, danger: 95}

// formatUsageBar는 사용률을 막대와 백분율로 그린다. 색을 못 쓰면 막대만으로도 정도를 알 수 있다.
func formatUsageBar(percent float64, color bool) string {
	filled := int(percent / 100 * diskBarWidth)
	if filled < 0 {
		filled = 0
	}
	if filled > diskBarWidth {
		filled = diskBarWidth
	}
	full, empty := strings.Repeat(diskBarFull, filled), strings.Repeat(diskBarEmpty, diskBarWidth-filled)
	text := fmt.Sprintf(" %6.2f%%", percent)
	if !color {
		return full + empty + text
	}
	level := diskLimits.level(percent)
	return richFill(full, levelColor(level)) + richDim(empty) + textStyle{color: true}.level(text, level)
}

// o-o.myaddr.l.google.com의 TXT는 질의를 보낸 주소다. 재귀 resolver를 거치면 resolver의 주소가 오므로 Google의
// 권한 서버에 직접 묻는다. 1.1.1.1의 whoami.cloudflare는 이 질의를 가로채는 망에서 다른 주소를 돌려줘서 쓰지 않는다.
const (
	publicIPDNSName   = "o-o.myaddr.l.google.com."
	publicIPDNSServer = "ns1.google.com:53"
)

func fetchPublicIPByDNS(ctx context.Context) (string, error) {
	message := new(dns.Msg)
	message.SetQuestion(publicIPDNSName, dns.TypeTXT)
	// IPv6로 물으면 IPv6 주소가 온다. ipinfo.io가 보여 주던 IPv4와 맞추려고 IPv4로 묻는다.
	client := &dns.Client{Net: "udp4"}
	response, _, err := client.ExchangeContext(ctx, message, publicIPDNSServer)
	if err != nil {
		return "", err
	}
	if response.Rcode != dns.RcodeSuccess {
		return "", fmt.Errorf("%s: %s", publicIPDNSName, dns.RcodeToString[response.Rcode])
	}
	for _, answer := range response.Answer {
		record, ok := answer.(*dns.TXT)
		if !ok {
			continue
		}
		for _, value := range record.Txt {
			if address, err := netip.ParseAddr(value); err == nil {
				return address.String(), nil
			}
		}
	}
	return "", fmt.Errorf("%s: no address in the TXT answer", publicIPDNSName)
}

func fetchPublicNetworkInfo(ctx context.Context) (publicNetworkInfo, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://ipinfo.io/json", nil)
	if err != nil {
		return publicNetworkInfo{}, err
	}
	response, err := (&http.Client{}).Do(request)
	if err != nil {
		return publicNetworkInfo{}, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return publicNetworkInfo{}, fmt.Errorf("HTTP %d", response.StatusCode)
	}
	var wire struct{ IP, City, Region, Country, Timezone, Org string }
	if err := json.NewDecoder(io.LimitReader(response.Body, 64*1024)).Decode(&wire); err != nil {
		return publicNetworkInfo{}, err
	}
	return publicNetworkInfo(wire), nil
}

func visibleDisks(disks []diskDetails) []diskDetails {
	result := make([]diskDetails, 0, len(disks))
	for _, disk := range disks {
		if hiddenDisk(disk) {
			continue
		}
		if info, err := os.Stat(disk.Mount); err != nil || !info.IsDir() {
			continue
		}
		result = append(result, disk)
	}
	return result
}
func formatLimit(value uint64) string {
	if value == ^uint64(0) {
		return "unlimited"
	}
	return fmt.Sprint(value)
}
func formatDuration(value time.Duration) string {
	days := int(value.Hours()) / 24
	hours := int(value.Hours()) % 24
	minutes := int(value.Minutes()) % 60
	return fmt.Sprintf("%d days, %d hours, %d minutes", days, hours, minutes)
}

// infoATAParts는 SATA 디스크 줄의 SMART 값이다. 디스크가 주지 않은 값은 뺀다. 임계값을 읽지 못했으면 SMART 판정을 쓰지 않는다.
func infoATAParts(style textStyle, ata *checkATAHealth) []string {
	var parts []string
	if len(ata.Failing) > 0 {
		parts = append(parts, style.bad("SMART attribute "+ata.failingNames()+" failing"))
	} else if ata.Judged {
		parts = append(parts, style.good("SMART ok"))
	}
	if ata.Temperature != nil {
		parts = append(parts, fmt.Sprintf("%d °C", *ata.Temperature))
	}
	if ata.PowerOnHours != nil {
		parts = append(parts, fmt.Sprintf("%d power-on hours", *ata.PowerOnHours))
	}
	if ata.Wear != nil {
		text := fmt.Sprintf("%d%% endurance used", *ata.Wear)
		if checkUsageStatus(float64(*ata.Wear), checkWearLimits) != StatusPass {
			text = style.warn(text)
		}
		parts = append(parts, text)
	}
	for _, sectors := range []struct {
		label string
		value *uint64
	}{{"reallocated", ata.Reallocated}, {"pending", ata.Pending}, {"uncorrectable", ata.Uncorrectable}} {
		if sectors.value == nil {
			continue
		}
		text := fmt.Sprintf("%s %d", sectors.label, *sectors.value)
		if *sectors.value > 0 {
			text = style.warn(text)
		}
		parts = append(parts, text)
	}
	return parts
}
