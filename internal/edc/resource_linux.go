//go:build linux

package edc

import (
	"bufio"
	"cmp"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/cilium/ebpf"
	"github.com/cilium/ebpf/btf"
)

// linuxClockTicks는 /proc이 CPU 시간을 세는 단위(USER_HZ)다. kernel HZ와 달리 userspace에는 100으로 고정돼 나온다.
const linuxClockTicks = 100

// linuxTicksDuration은 USER_HZ tick을 시간으로 바꾼다. tick에 time.Second를 먼저 곱하면 약 92억 tick(100 Hz에서 2.9 CPU-년)에서
// 넘치므로 초와 나머지를 나눠 곱한다.
func linuxTicksDuration(ticks uint64) time.Duration {
	return time.Duration(ticks/linuxClockTicks)*time.Second + time.Duration(ticks%linuxClockTicks)*time.Second/linuxClockTicks
}

// newTopProcessReader는 /proc/<pid>/stat의 CPU tick을 직전 읽기와 비교한다. 첫 읽기는 기준점만 만든다.
// procFileReader는 /proc의 작은 파일을 버퍼 하나로 읽는다. os.ReadFile은 파일마다 netpoller 등록을 시도하고(fcntl,
// 실패하는 epoll_ctl) 크기를 알려고 fstat을 부르는데, /proc 파일은 등록되지 않고 크기도 0으로 나온다. top은 매 interval
// process마다 이 파일들을 읽으므로 open, read, close만 부르고 버퍼를 다시 쓴다.
type procFileReader struct{ buffer []byte }

// read가 돌려준 slice는 다음 read까지만 유효하다. 버퍼를 나눠 쓰므로 동시에 부르지 않는다. top에서는
// topProcessSampler.refreshing이 process 읽기를 하나씩만 돌린다.
func (reader *procFileReader) read(path string) ([]byte, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	defer syscall.Close(fd)
	if reader.buffer == nil {
		reader.buffer = make([]byte, 4096)
	}
	size := 0
	for {
		if size == len(reader.buffer) {
			reader.buffer = append(reader.buffer, make([]byte, len(reader.buffer))...)
		}
		read, err := syscall.Read(fd, reader.buffer[size:])
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return nil, &os.PathError{Op: "read", Path: path, Err: err}
		}
		if read == 0 {
			return reader.buffer[:size], nil
		}
		size += read
	}
}

// linuxSwapRefresh는 process마다 VmSwap을 다시 읽는 간격이다. status는 stat만큼 비싼데 swap 사용량은 천천히 바뀐다.
const linuxSwapRefresh = 5 * time.Second

type linuxCachedSwap struct {
	start      uint64
	swap       uint64
	valid      bool
	at         time.Time
	generation uint64
}

// linuxSwapCache는 process마다 마지막으로 읽은 VmSwap을 둔다. 시작 tick이 다르면 PID를 다시 쓴 process라 바로 읽는다.
type linuxSwapCache struct {
	entries    map[int]linuxCachedSwap
	generation uint64
}

// get은 캐시가 오래됐을 때만 read를 부른다. read가 파일이 없다고 하면 gone이 true다.
func (cache *linuxSwapCache) get(pid int, start uint64, now time.Time, read func() ([]byte, error)) (swap uint64, valid, gone bool) {
	if cache.entries == nil {
		cache.entries = map[int]linuxCachedSwap{}
	}
	entry, ok := cache.entries[pid]
	if ok && entry.start == start && now.Sub(entry.at) < linuxSwapRefresh && !now.Before(entry.at) {
		entry.generation = cache.generation
		cache.entries[pid] = entry
		return entry.swap, entry.valid, false
	}
	data, err := read()
	if errors.Is(err, os.ErrNotExist) {
		return 0, false, true
	}
	entry = linuxCachedSwap{start: start, at: now, generation: cache.generation}
	if !ok {
		// 처음 본 process들이 같은 interval에 한꺼번에 다시 읽히지 않게 PID로 읽는 시점을 나눈다.
		entry.at = now.Add(-time.Duration(pid%5) * linuxSwapRefresh / 5)
	}
	if err == nil {
		entry.swap, entry.valid = parseLinuxProcessSwap(string(data))
	}
	cache.entries[pid] = entry
	return entry.swap, entry.valid, false
}

// sweep은 이번 읽기에서 보지 못한 process를 지운다. 다음 읽기 전에 부른다.
func (cache *linuxSwapCache) sweep() {
	for pid, entry := range cache.entries {
		if entry.generation != cache.generation {
			delete(cache.entries, pid)
		}
	}
	cache.generation++
}

func newTopProcessReader() func() ([]topProcess, bool) {
	tracker := &topProcessTracker{clockTicks: linuxClockTicks, pageSize: uint64(os.Getpagesize()), boot: readLinuxBootTime()}
	files := &procFileReader{}
	swaps := &linuxSwapCache{}
	return func() ([]topProcess, bool) {
		defer swaps.sweep()
		now := time.Now()
		memory, memoryErr := readMemInfo()
		readSwap := linuxProcessSwapRead(memory, memoryErr)
		entries, err := os.ReadDir("/proc")
		if err != nil {
			return nil, false
		}
		stats := make([]linuxProcessStat, 0, len(entries))
		for _, entry := range entries {
			pid, err := strconv.Atoi(entry.Name())
			if err != nil {
				continue
			}
			// 목록을 읽은 뒤 끝난 process는 파일이 없다.
			data, err := files.read("/proc/" + entry.Name() + "/stat")
			if err != nil {
				continue
			}
			if stat, ok := parseLinuxProcessStat(pid, string(data)); ok {
				if readSwap {
					var gone bool
					stat.Swap, stat.SwapValid, gone = swaps.get(pid, stat.StartTicks, now, func() ([]byte, error) {
						return files.read("/proc/" + entry.Name() + "/status")
					})
					// stat을 읽은 뒤 끝난 process다. 남기면 swap을 모르는 process로 세여 묶음의 memory 합이 추정값이 된다.
					if gone {
						continue
					}
				}
				if topFullCommand {
					if argv, err := files.read("/proc/" + entry.Name() + "/cmdline"); err == nil {
						if line := linuxProcessCommandLine(argv); line != "" {
							stat.Command = line
						}
					}
				}
				stats = append(stats, stat)
			}
		}
		return tracker.update(time.Now(), stats)
	}
}

func newTopProcessGroupCWDResolver() func([]topProcess) {
	return func(processes []topProcess) {
		fillTopProcessCWDForDuplicateCommands(processes, func(pid int) string {
			// 다른 계정의 cwd는 root가 아니면 읽을 수 없다. 그 process는 작업 디렉터리를 모르는 채로 묶인다.
			cwd, _ := os.Readlink("/proc/" + strconv.Itoa(pid) + "/cwd")
			return cwd
		})
	}
}

func newTopProcessCWDResolver() func([]topProcess) {
	return func(processes []topProcess) {
		for index := range processes {
			if processes[index].CWD != "" {
				continue
			}
			processes[index].CWD, _ = os.Readlink("/proc/" + strconv.Itoa(processes[index].PID) + "/cwd")
		}
	}
}

func newTopProcessThreadFiller() func([]topProcess) { return nil }

// readLinuxBootTime은 /proc/stat의 btime(부팅 시각, Unix 초)을 읽는다. 없으면 zero다.
func readLinuxBootTime() time.Time {
	data, err := os.ReadFile("/proc/stat")
	if err != nil {
		return time.Time{}
	}
	for _, line := range strings.Split(string(data), "\n") {
		if value, ok := strings.CutPrefix(line, "btime "); ok {
			seconds, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
			if err != nil {
				return time.Time{}
			}
			return time.Unix(seconds, 0)
		}
	}
	return time.Time{}
}

// newTopProcessEnricher는 목록에 남은 process의 I/O rate와 fd 수를 채운다. 모든 process가 아니라 남은 것만 읽어
// 필터를 걸지 않을 때 비용이 늘지 않는다. 다른 사용자의 process는 root가 아니면 /proc/<pid>/io와 fd를 읽을 수 없어 비워 둔다.
func newTopProcessEnricher() func([]topProcess) {
	tracker := &topProcessIOTracker{}
	limits := newLinuxProcessLimits("/proc")
	return func(processes []topProcess) {
		now := time.Now()
		limits.enrich(processes, now)
		tracker.fill(processes, now)
	}
}

func newTopProcessIOFiller() func([]topProcess) {
	tracker := &topProcessIOTracker{}
	return func(processes []topProcess) { tracker.fill(processes, time.Now()) }
}

// newTopProcessFDCounter는 /proc/<pid>/fd의 항목 수를 센다. root가 아니면 다른 사용자의 process는 읽지 못해 0으로 남는다.
func newTopProcessFDCounter() func([]topProcess) {
	return func(processes []topProcess) {
		for index := range processes {
			if entries, err := os.ReadDir("/proc/" + strconv.Itoa(processes[index].PID) + "/fd"); err == nil {
				processes[index].FDs = len(entries)
			}
		}
	}
}

func collectResourceSnapshot() (resourceSnapshot, error) {
	snapshot := resourceSnapshot{TakenAt: time.Now(), NetworkHealth: collectNetworkHealth()}
	stat, err := os.ReadFile("/proc/stat")
	if err != nil {
		return snapshot, err
	}
	lines := strings.Split(string(stat), "\n")
	if created, ok := parseLinuxProcessesCreated(string(stat)); ok {
		snapshot.ProcsCreated, snapshot.ProcsCreatedValid, snapshot.ProcsCreatedSource = created, true, "kernel"
	}
	fields := strings.Fields(lines[0])
	if len(fields) < 8 {
		return snapshot, fmt.Errorf("invalid /proc/stat cpu line")
	}
	values := make([]uint64, len(fields)-1)
	for i, field := range fields[1:] {
		values[i], _ = strconv.ParseUint(field, 10, 64)
		snapshot.CPUTotal += values[i]
	}
	snapshot.CPUUser = values[0] + values[1]
	snapshot.CPUSystem = values[2] + values[5] + values[6]
	snapshot.CPUIdle = values[3]
	snapshot.CPUIOWait, snapshot.CPUIOWaitValid = values[4], true
	if len(values) > 7 {
		snapshot.CPUSteal, snapshot.CPUStealValid = values[7], true
	}
	for _, line := range lines[1:] {
		parts := strings.Fields(line)
		if len(parts) == 2 && parts[0] == "procs_blocked" {
			snapshot.ProcsBlocked, snapshot.ProcsBlockedSource = parseUint(parts[1]), topBlockedKernelTasks
			continue
		}
		if len(parts) < 5 || !strings.HasPrefix(parts[0], "cpu") || len(parts[0]) == 3 {
			continue
		}
		core := resourceCPU{}
		for _, value := range parts[1:] {
			core.Total += parseUint(value)
		}
		core.Idle = parseUint(parts[4])
		snapshot.Cores = append(snapshot.Cores, core)
	}
	// memory와 io의 full 행은 PSI가 처음 들어간 4.20부터 some과 함께 있다. cpu의 full은 5.13부터 나오지만
	// system 수준에서는 kernel이 항상 0을 쓰므로 읽지 않는다.
	psiCPU, okCPU := readLinuxPressure("/proc/pressure/cpu", "some")
	psiMemory, okMemory := readLinuxPressure("/proc/pressure/memory", "some", "full")
	psiIO, okIO := readLinuxPressure("/proc/pressure/io", "some", "full")
	if okCPU && okMemory && okIO {
		snapshot.PSICPU, snapshot.PSIMemory, snapshot.PSIIO, snapshot.PSIValid = psiCPU[0], psiMemory[0], psiIO[0], true
		snapshot.PSIMemoryFull, snapshot.PSIIOFull = psiMemory[1], psiIO[1]
	}
	if loads, err := os.ReadFile("/proc/loadavg"); err == nil {
		fmt.Sscan(string(loads), &snapshot.Load1)
	}
	if memory, err := readMemInfo(); err == nil {
		snapshot.MemoryTotal = memory["MemTotal"]
		snapshot.MemoryUsed = snapshot.MemoryTotal - memory["MemAvailable"]
		snapshot.SwapTotal, snapshot.SwapUsed, snapshot.SwapUsageValid = linuxSwapUsage(memory)
	}
	if vmstat, err := os.ReadFile("/proc/vmstat"); err == nil {
		pages, ok := parseLinuxSwapOutPages(string(vmstat))
		snapshot.SwapOutBytes, snapshot.SwapMissing = pages*uint64(os.Getpagesize()), !ok
	} else {
		snapshot.SwapMissing = true
	}
	if network, err := os.ReadFile("/proc/net/dev"); err == nil {
		snapshot.NetInterfaces = parseLinuxNetDev(string(network))
		snapshot.NetHealthValid = len(snapshot.NetInterfaces) > 0
	} else {
		snapshot.NetMissing = true
	}
	if disks, err := os.ReadFile("/proc/diskstats"); err == nil {
		for _, line := range strings.Split(string(disks), "\n") {
			parts := strings.Fields(line)
			if len(parts) < 14 || !isPhysicalLinuxDisk(parts[2]) {
				continue
			}
			snapshot.DiskRead += parseUint(parts[5]) * 512
			snapshot.DiskWrite += parseUint(parts[9]) * 512
			snapshot.DiskOps += parseUint(parts[3]) + parseUint(parts[7])
			snapshot.DiskWaitMS += parseUint(parts[6]) + parseUint(parts[10])
			snapshot.DiskBusyMS += parseUint(parts[12])
			snapshot.DiskQueueMS += parseUint(parts[13])
			snapshot.DiskHealthValid, snapshot.DiskBusyValid = true, true
		}
	} else {
		snapshot.DiskMissing = true
	}
	snapshot.ThrottleMS, snapshot.ThrottleValid = readLinuxPackageThrottle()
	snapshot.TempC, snapshot.TempValid = readLinuxMaxValue("/sys/class/thermal/thermal_zone*/temp", 1000)
	snapshot.GPUBusy, snapshot.GPUValid = readLinuxMaxValue("/sys/class/drm/card*/device/gpu_busy_percent", 1)
	return snapshot, nil
}

// topPhysicalSupported는 --interface physical을 판정할 수 있는지다.
const topPhysicalSupported = true

// linuxPhysicalInterface는 장치(PCI, virtio, USB)가 뒤에 있는 interface인지 본다. bridge, veth, bond, VLAN, tunnel에는
// device가 없으므로, 이 interface만 더하면 같은 packet을 두 번 세지 않는다.
func linuxPhysicalInterface(classNet, name string) bool {
	_, err := os.Stat(filepath.Join(classNet, name, "device"))
	return err == nil
}

func topInterfacePhysical(name string) bool { return linuxPhysicalInterface("/sys/class/net", name) }

// parseLinuxNetDev는 /proc/net/dev에서 loopback을 뺀 interface마다 counter를 읽는다. 이 file은 edc가 있는 network namespace의
// interface만 보인다.
func parseLinuxNetDev(data string) []netInterfaceCounters {
	var interfaces []netInterfaceCounters
	for _, line := range strings.Split(data, "\n") {
		parts := strings.Fields(strings.Replace(line, ":", " ", 1))
		if len(parts) < 17 || parts[0] == "lo" {
			continue
		}
		interfaces = append(interfaces, netInterfaceCounters{
			Name:       parts[0],
			BytesIn:    parseUint(parts[1]),
			PacketsIn:  parseUint(parts[2]),
			Errors:     parseUint(parts[3]) + parseUint(parts[11]),
			Drops:      parseUint(parts[4]) + parseUint(parts[12]),
			BytesOut:   parseUint(parts[9]),
			PacketsOut: parseUint(parts[10]),
		})
	}
	return interfaces
}

func readLinuxPressure(path string, kinds ...string) ([]float64, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	values := make([]float64, len(kinds))
	for index, kind := range kinds {
		value, ok := parsePressureAvg10(string(data), kind)
		if !ok {
			return nil, false
		}
		values[index] = value
	}
	return values, true
}

func collectHostDetails() (hostDetails, error) {
	var details hostDetails
	details.Hostname, _ = os.Hostname()
	details.System = "Linux"
	details.Machine = runtimeMachine()
	if data, err := os.ReadFile("/etc/os-release"); err == nil {
		values := parseKeyValues(string(data))
		details.OS = strings.Trim(values["ID"], "\"")
		details.Version = strings.Trim(values["PRETTY_NAME"], "\"")
	}
	if output, err := exec.Command("uname", "-r").Output(); err == nil {
		details.Release = strings.TrimSpace(string(output))
	}
	if output, err := exec.Command("uname", "-v").Output(); err == nil {
		details.Processor = strings.TrimSpace(string(output))
	}
	if data, err := os.ReadFile("/proc/cpuinfo"); err == nil {
		details.Model = linuxCPUModel(string(data))
	}
	details.Cores = runtime.NumCPU()
	memory, err := readMemInfo()
	if err != nil {
		return details, err
	}
	details.MemoryTotal = memory["MemTotal"]
	details.SwapTotal = memory["SwapTotal"]
	details.SwapUsed = details.SwapTotal - memory["SwapFree"]
	if loads, err := os.ReadFile("/proc/loadavg"); err == nil {
		fmt.Sscan(string(loads), &details.Load[0], &details.Load[1], &details.Load[2])
	}
	if uptime, err := os.ReadFile("/proc/uptime"); err == nil {
		var seconds float64
		fmt.Sscan(string(uptime), &seconds)
		details.Uptime = time.Duration(seconds * float64(time.Second))
	}
	var limits syscall.Rlimit
	if syscall.Getrlimit(syscall.RLIMIT_NOFILE, &limits) == nil {
		details.RLimitSoft, details.RLimitHard = limits.Cur, limits.Max
	}
	return details, nil
}

func collectInfoMemory() (infoMemory, error) {
	values, err := readMemInfo()
	if err != nil {
		return infoMemory{}, err
	}
	memory, err := infoMemoryFromLinux(values)
	if err == nil {
		memory.Kernel = linuxMemoryKernelLines(values, "/", func(path string) string {
			data, _ := os.ReadFile(path)
			return strings.TrimSpace(string(data))
		})
	}
	return memory, err
}

// linuxOvercommitModes는 vm.overcommit_memory 값의 뜻이다. CommitLimit은 2일 때만 할당을 막는다.
var linuxOvercommitModes = map[string]string{"0": "heuristic", "1": "always", "2": "strict"}

// linuxMemoryKernelLines는 edc info -v의 메모리 상세 줄이다. values는 readMemInfo의 바이트 값이고, HugePages_* 개수는
// readMemInfo가 1024를 곱했으므로 다시 나눈다. root는 테스트에서 /proc과 /sys를 바꿔 끼우는 자리다.
func linuxMemoryKernelLines(values map[string]uint64, root string, read func(path string) string) [][]infoMemoryValue {
	path := func(parts ...string) string { return filepath.Join(append([]string{root}, parts...)...) }
	bytes := func(key string) string { return formatBytes(values[key]) }
	// 커널 메모리와 dirty 페이지는 MB 단위인 경우가 많아 formatBytes로 쓰면 0.00 GB가 된다.
	small := func(key string) string { return formatSizeShort(values[key]) }
	var lines [][]infoMemoryValue
	add := func(line ...infoMemoryValue) {
		if len(line) > 0 {
			lines = append(lines, line)
		}
	}
	add(infoMemoryValue{"Anonymous", bytes("AnonPages")}, infoMemoryValue{"Shared (tmpfs/shm)", small("Shmem")})
	add(infoMemoryValue{"Unreclaimable slab", small("SUnreclaim")}, infoMemoryValue{"Page tables", small("PageTables")}, infoMemoryValue{"Kernel stacks", small("KernelStack")})
	add(infoMemoryValue{"Dirty", small("Dirty")}, infoMemoryValue{"Writeback", small("Writeback")})
	if limit, found := values["CommitLimit"]; found && limit > 0 {
		commit := []infoMemoryValue{{"Committed", fmt.Sprintf("%s of %s limit (%.0f%%)", bytes("Committed_AS"), formatBytes(limit), float64(values["Committed_AS"])/float64(limit)*100)}}
		if mode := read(path("proc", "sys", "vm", "overcommit_memory")); mode != "" {
			commit = append(commit, infoMemoryValue{"Overcommit", cmp.Or(linuxOvercommitModes[mode], mode)})
		}
		add(commit...)
	}
	var huge []infoMemoryValue
	// enabled 파일은 "always [madvise] never"처럼 고른 값을 대괄호로 감싼다.
	if enabled := read(path("sys", "kernel", "mm", "transparent_hugepage", "enabled")); enabled != "" {
		if start, end := strings.Index(enabled, "["), strings.Index(enabled, "]"); start >= 0 && end > start {
			enabled = enabled[start+1 : end]
		}
		huge = append(huge, infoMemoryValue{"THP", enabled})
	}
	if anonHuge, found := values["AnonHugePages"]; found {
		huge = append(huge, infoMemoryValue{"THP in use", formatBytes(anonHuge)})
	}
	if total := values["HugePages_Total"] / 1024; total > 0 {
		huge = append(huge, infoMemoryValue{"Huge pages", fmt.Sprintf("%d free of %d × %s", values["HugePages_Free"]/1024, total, formatLinuxPageSize(values["Hugepagesize"]))})
	}
	add(huge...)
	if swappiness := read(path("proc", "sys", "vm", "swappiness")); swappiness != "" {
		add(infoMemoryValue{"Swappiness", swappiness})
	}
	// NUMA 노드가 하나면 위의 합계와 같으므로 쓰지 않는다.
	nodes, _ := filepath.Glob(path("sys", "devices", "system", "node", "node[0-9]*"))
	if len(nodes) > 1 {
		sort.Slice(nodes, func(i, j int) bool { return linuxNodeNumber(nodes[i]) < linuxNodeNumber(nodes[j]) })
		var line []infoMemoryValue
		for _, node := range nodes {
			total, free := linuxNodeMemory(read(filepath.Join(node, "meminfo")))
			if total > 0 {
				line = append(line, infoMemoryValue{"Node " + strconv.Itoa(linuxNodeNumber(node)), formatBytes(total-free) + " / " + formatBytes(total)})
			}
		}
		add(line...)
	}
	if corrupted := values["HardwareCorrupted"]; corrupted > 0 {
		add(infoMemoryValue{"Hardware corrupted", formatSizeShort(corrupted)})
	}
	return lines
}

func formatLinuxPageSize(size uint64) string {
	if size >= 1<<30 {
		return fmt.Sprintf("%d GB", size>>30)
	}
	return fmt.Sprintf("%d MB", size>>20)
}

func linuxNodeNumber(path string) int {
	number, _ := strconv.Atoi(strings.TrimPrefix(filepath.Base(path), "node"))
	return number
}

// linuxNodeMemory는 노드의 meminfo에서 MemTotal과 MemFree를 바이트로 읽는다. 줄은 "Node 0 MemTotal: 263552072 kB" 꼴이다.
func linuxNodeMemory(meminfo string) (total, free uint64) {
	for _, line := range strings.Split(meminfo, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		switch fields[2] {
		case "MemTotal:":
			total = parseUint(fields[3]) * 1024
		case "MemFree:":
			free = parseUint(fields[3]) * 1024
		}
	}
	if free > total {
		free = total
	}
	return total, free
}

func infoMemoryFromLinux(values map[string]uint64) (infoMemory, error) {
	total, available := values["MemTotal"], values["MemAvailable"]
	if _, found := values["MemAvailable"]; !found || total == 0 || available > total {
		return infoMemory{}, fmt.Errorf("missing or invalid MemTotal/MemAvailable")
	}
	memory := infoMemory{Total: total, Available: available, Basis: "used = MemTotal - MemAvailable; availability estimate, not pressure"}
	for _, field := range []struct{ key, name string }{{"Cached", "Page cache (includes tmpfs/shmem)"}, {"Buffers", "Buffers"}, {"SReclaimable", "Reclaimable slab"}, {"Zswap", "Zswap compressed pool"}} {
		if value, found := values[field.key]; found {
			memory.Details = append(memory.Details, infoMemoryDetail{field.name, value})
		}
	}
	return memory, nil
}

func collectInfoProcesses() ([]topProcess, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	var processes []topProcess
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		data, err := os.ReadFile("/proc/" + entry.Name() + "/stat")
		if err != nil {
			continue
		}
		if stat, valid := parseLinuxProcessStat(pid, string(data)); valid {
			processes = append(processes, topProcess{PID: pid, PPID: stat.PPID, Command: stat.Command, RSS: stat.RSSPages * uint64(os.Getpagesize()), Threads: stat.Threads,
				State: stat.State, CPUTime: linuxTicksDuration(stat.Ticks)})
		}
	}
	if len(processes) == 0 {
		return nil, fmt.Errorf("no readable process statistics")
	}
	return processes, nil
}

func collectInfoCapabilities() []infoCapability {
	ioSupport := infoCapability{"Process I/O", "available for current process", "/proc; access to other PIDs can differ"}
	if data, err := os.ReadFile("/proc/self/io"); err != nil {
		ioSupport.State, ioSupport.Detail = "unavailable", err.Error()
	} else if _, valid := parseLinuxProcessIO(string(data)); !valid {
		ioSupport.State, ioSupport.Detail = "unknown", "invalid /proc/self/io counters"
	}
	psi := infoCapability{"PSI", "available", "CPU, memory and I/O some avg10 can be read"}
	for _, resource := range []string{"cpu", "memory", "io"} {
		path := "/proc/pressure/" + resource
		data, err := os.ReadFile(path)
		if err != nil {
			psi.State, psi.Detail = "unavailable", err.Error()
			break
		}
		if _, valid := parsePressureAvg10(string(data), "some"); !valid {
			psi.State, psi.Detail = "unknown", "invalid PSI counters in "+path
			break
		}
	}
	return []infoCapability{ioSupport, psi, infoTopDetailCapability()}
}

func infoTopDetailCapability() infoCapability {
	status := infoCapability{"CPU wait / I/O latency", "prerequisites met", "edc top -d; program attachment not tested"}
	kernel, err := btf.LoadKernelSpec()
	if err != nil {
		status.State, status.Detail = "unknown", err.Error()
		if errors.Is(err, ebpf.ErrNotSupported) {
			status.State = "unsupported"
		}
		return status
	}
	if err := topProcessKernelSupported(kernel); err != nil {
		status.State, status.Detail = "unsupported", err.Error()
		return status
	}
	capabilities, err := effectiveCapabilities()
	if err != nil {
		status.State, status.Detail = "unknown", err.Error()
		return status
	}
	if missing := missingCapabilities(bpfTraceCapabilities, capabilities); missing != "" {
		status.State, status.Detail = "permission required", "missing "+missing
	}
	return status
}

func collectDefaultRoute() (string, string) {
	file, err := os.Open("/proc/net/route")
	if err != nil {
		return "", ""
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 3 || fields[1] != "00000000" {
			continue
		}
		value, _ := strconv.ParseUint(fields[2], 16, 32)
		gateway := fmt.Sprintf("%d.%d.%d.%d", byte(value), byte(value>>8), byte(value>>16), byte(value>>24))
		return fields[0], gateway
	}
	return "", ""
}

func collectDisks() ([]diskDetails, error) { return collectDisksFromDF() }

func readMemInfo() (map[string]uint64, error) {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return nil, err
	}
	result := map[string]uint64{}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 {
			result[strings.TrimSuffix(fields[0], ":")] = parseUint(fields[1]) * 1024
		}
	}
	return result, nil
}
func parseUint(value string) uint64 { number, _ := strconv.ParseUint(value, 10, 64); return number }
func isPhysicalLinuxDisk(name string) bool {
	_, err := os.Stat("/sys/block/" + name)
	return err == nil && !strings.HasPrefix(name, "loop") && !strings.HasPrefix(name, "ram")
}
func parseKeyValues(input string) map[string]string {
	result := map[string]string{}
	for _, line := range strings.Split(input, "\n") {
		key, value, ok := strings.Cut(line, "=")
		if ok {
			result[key] = value
		}
	}
	return result
}

// readLinuxPackageThrottle은 x86 CPU package가 열 때문에 속도를 낮춘 누적 ms다. 같은 package의 CPU는 모두 같은 값을 보이므로
// physical_package_id마다 한 번만 더한다. thermal_throttle이 없는 CPU(ARM, VM)는 값이 없다.
func readLinuxPackageThrottle() (uint64, bool) {
	paths, _ := filepath.Glob("/sys/devices/system/cpu/cpu[0-9]*/thermal_throttle/package_throttle_total_time_ms")
	seen := map[string]bool{}
	var total uint64
	for _, path := range paths {
		cpu := filepath.Dir(filepath.Dir(path))
		id, err := os.ReadFile(filepath.Join(cpu, "topology", "physical_package_id"))
		if err != nil || seen[strings.TrimSpace(string(id))] {
			continue
		}
		value, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		seen[strings.TrimSpace(string(id))] = true
		total += parseUint(strings.TrimSpace(string(value)))
	}
	return total, len(seen) > 0
}

// readLinuxMaxValue는 glob에 맞는 파일 중 가장 큰 정수 값을 scale로 나눈다. thermal zone은 milli-degree다.
func readLinuxMaxValue(pattern string, scale float64) (float64, bool) {
	paths, _ := filepath.Glob(pattern)
	best, ok := 0.0, false
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		value, err := strconv.ParseFloat(strings.TrimSpace(string(data)), 64)
		if err != nil {
			continue
		}
		if !ok || value/scale > best {
			best, ok = value/scale, true
		}
	}
	return best, ok
}
