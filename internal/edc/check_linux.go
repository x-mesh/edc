//go:build linux

package edc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func hostCheckSources() (checkSources, bool) {
	return checkSources{
		services: func(ctx context.Context) ([]svcListItem, error) {
			sources, _ := hostSvcSources()
			return collectSvcList(ctx, sources, false)
		},
		processes: readCheckProcesses,
		load:      readCheckLoad,
		memory:    collectInfoMemory,
		disks:     readCheckDisks,
		kernel: func(ctx context.Context, since time.Duration) eventsFacts {
			sources, _ := hostEventsSources()
			// failed unit은 check.service가 지금 상태로 보고, 일반 오류 줄은 판정하지 않는다. 읽는 시간만 늘어난다.
			sources.failedUnits, sources.journalErrors = nil, nil
			return collectEventsFacts(ctx, sources, since)
		},
		clock:       linuxClock,
		network:     readCheckNetwork,
		containers:  readCheckContainers,
		fileHandles: readCheckFileHandles,
		reboot:      readCheckReboot,
		updates:     readCheckUpdates,
		storage:     readLinuxStorage,
		certs:       readCheckCerts,
		endpoints:   probeCheckEndpoints,
		configSafe:  func() error { return activeConfig.commandSafety },
		runCommand:  runCheckCommand,

		kernelHistory: readLinuxKernelHistory,
		bmc:           linuxBMCSource(),
	}, true
}

func readCheckLoad() (checkLoad, error) {
	data, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return checkLoad{}, err
	}
	averages, err := parseCheckLoad(string(data))
	if err != nil {
		return checkLoad{}, err
	}
	stat, err := os.ReadFile("/proc/stat")
	if err != nil {
		return checkLoad{}, err
	}
	cores, err := parseCheckCores(string(stat))
	return checkLoad{Averages: averages, Cores: cores}, err
}

func readCheckProcesses() ([]checkProcess, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	var processes []checkProcess
	unreadable := 0
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		data, err := os.ReadFile("/proc/" + entry.Name() + "/stat")
		// 목록을 읽은 뒤 끝난 process는 ENOENT나 ESRCH다. hidepid=1처럼 막힌 process만 세어 놓친 상태가 있음을 알린다.
		if errors.Is(err, fs.ErrPermission) {
			unreadable++
			continue
		}
		if err != nil {
			continue
		}
		stat, valid := parseLinuxProcessStat(pid, string(data))
		ppid, _, parents := parseLinuxProcessParents(string(data))
		if valid && parents {
			processes = append(processes, checkProcess{PID: pid, PPID: ppid, Command: stat.Command, State: stat.State, RSS: stat.RSSPages * uint64(os.Getpagesize()), startTicks: stat.StartTicks})
		}
	}
	if len(processes) == 0 {
		return nil, errors.New("no readable process statistics")
	}
	settleLinuxBlocked(processes, readLinuxProcessState, checkBlockedSamples, func() { time.Sleep(checkBlockedInterval) })
	if unreadable > 0 {
		return processes, checkPartialError{Unreadable: unreadable}
	}
	return processes, nil
}

// NFS나 디스크 I/O를 기다리는 thread와 kworker는 잠깐씩 D 상태에 들어간다. 한 번 본 D로 경고하면 VM이나 NFS가 바쁜
// host에서 늘 경고가 나므로, D였던 process만 간격을 두고 다시 읽어 1초 동안 계속 D인 것만 남긴다.
const (
	checkBlockedSamples  = 4
	checkBlockedInterval = 250 * time.Millisecond
)

// settleLinuxBlocked는 D 상태인 process를 samples번 다시 읽는다. 한 번이라도 D가 아니면 그때 읽은 상태로 바꾸고,
// 끝난 process는 빈 상태로 둔다. 시작 시각이 다르면 같은 PID를 받은 다른 process이므로 끝난 것으로 본다.
// D인 process가 없으면 기다리지 않는다.
func settleLinuxBlocked(processes []checkProcess, state func(pid int) (linuxProcessStat, bool), samples int, wait func()) {
	for range samples {
		if !slices.ContainsFunc(processes, func(process checkProcess) bool { return process.State == "D" }) {
			return
		}
		wait()
		for i := range processes {
			if processes[i].State != "D" {
				continue
			}
			current, ok := state(processes[i].PID)
			switch {
			case !ok || current.StartTicks != processes[i].startTicks:
				processes[i].State = ""
			case current.State != "D":
				processes[i].State = current.State
			}
		}
	}
}

func readLinuxProcessState(pid int) (linuxProcessStat, bool) {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return linuxProcessStat{}, false
	}
	return parseLinuxProcessStat(pid, string(data))
}

func readCheckDisks() ([]checkDisk, error) {
	disks, err := collectDisks()
	if err != nil {
		return nil, err
	}
	types := map[string]string{}
	if data, err := os.ReadFile("/proc/self/mounts"); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			if fields := strings.Fields(line); len(fields) >= 3 {
				types[unescapeMountField(fields[1])] = fields[2]
			}
		}
	}
	var result []checkDisk
	for _, disk := range visibleDisks(disks) {
		item := checkDisk{Mount: disk.Mount, FSType: types[disk.Mount], Percent: disk.Percent}
		if signal, ok := statfsDiskSignal(disk.Mount); ok {
			item.ReadOnly, item.InodesUsed, item.InodesTotal = signal.ReadOnly, signal.InodesUsed, signal.InodesTotal
		}
		result = append(result, item)
	}
	return result, nil
}

func readCheckNetwork(ctx context.Context) checkNetwork {
	// tailscaled 요청은 drop 카운터를 두 번 읽는 1초 동안 함께 돈다.
	tailscale := make(chan *checkTailscale, 1)
	go func() { tailscale <- readCheckTailscale(ctx, "linux") }()
	first, sampledAt := collectNetworkHealth(), time.Now()
	network := checkNetwork{DNS: readInfoDNS("/")}
	// collectDefaultRoute는 파일을 읽지 못해도 빈 값을 준다. route가 없다는 판정과 섞이지 않게 먼저 읽어 본다.
	if _, err := os.ReadFile("/proc/net/route"); err != nil {
		network.RouteErr = err
	} else if iface, gateway := collectDefaultRoute(); iface != "" {
		network.Route = gateway + " dev " + iface
	}
	if network.Route == "" {
		if data, err := os.ReadFile("/proc/net/ipv6_route"); err == nil {
			if route := parseLinuxIPv6Default(string(data)); route != "" {
				network.Route, network.RouteErr = route, nil
			}
		}
	}
	if gateway, iface := checkRouteParts(network.Route); iface != "" {
		network.Link = readLinuxCheckLink("/sys/class/net", iface)
		if address, ok := checkGatewayAddress(gateway); ok {
			network.GatewayNeighbor = readLinuxGatewayNeighbor(iface, address)
		}
	}
	health, nics := first, readLinuxCheckNICs("/sys/class/net")
	network.NICs = nics
	if waitCheckCounterSample(ctx, sampledAt, checkCounterInterval) {
		health = collectNetworkHealth()
		network.CountersGrown = checkCounterGrowth(first, health)
		network.NICsBefore, network.NICs = nics, readLinuxCheckNICs("/sys/class/net")
	} else {
		network.CountersSkipped = true
	}
	if data, err := os.ReadFile("/proc/uptime"); err == nil {
		if fields := strings.Fields(string(data)); len(fields) > 0 {
			if seconds, err := strconv.ParseFloat(fields[0], 64); err == nil {
				network.Uptime = time.Duration(seconds * float64(time.Second))
			}
		}
	}
	network.Conntrack, network.ConntrackOK = networkConntrackUsage(health)
	network.TCPMemory, network.TCPMemoryOK = networkTCPMemoryUsage(health)
	if data, err := os.ReadFile("/proc/sys/net/ipv4/tcp_max_orphans"); err == nil {
		limit, ok := parseNetworkUint(strings.TrimSpace(string(data)), 10)
		if orphans := health.Gauges["tcp_orphans"].Value; ok && limit > 0 && orphans != nil {
			network.Orphans, network.OrphansOK = float64(*orphans)/float64(limit)*100, true
		}
	}
	network.Bonds = readLinuxCheckBonds("/sys/class/net")
	network.Tailscale = <-tailscale
	return network
}

// readLinuxCheckBonds는 bond마다 모드, 활성 slave, 속도와 bonding/slaves에 적힌 slave의 mii_status와 speed를 읽는다.
// root가 필요 없다. edc info -v의 Bonds도 이 값을 쓴다.
func readLinuxCheckBonds(classNet string) []checkBond {
	lists, _ := filepath.Glob(filepath.Join(classNet, "*", "bonding", "slaves"))
	read := func(path string) string {
		data, _ := os.ReadFile(path)
		return strings.TrimSpace(string(data))
	}
	var bonds []checkBond
	for _, list := range lists {
		directory := filepath.Dir(filepath.Dir(list))
		bond := checkBond{Name: filepath.Base(directory), Active: read(filepath.Join(directory, "bonding", "active_slave"))}
		// mode 파일은 "active-backup 1"처럼 이름 뒤에 번호가 붙는다.
		if fields := strings.Fields(read(filepath.Join(directory, "bonding", "mode"))); len(fields) > 0 {
			bond.Mode = fields[0]
		}
		if mbps, err := strconv.Atoi(read(filepath.Join(directory, "speed"))); err == nil && mbps > 0 {
			bond.Mbps = mbps
		}
		for _, name := range strings.Fields(read(list)) {
			directory := filepath.Join(classNet, name)
			slave := checkBondSlave{Name: name, MII: read(filepath.Join(directory, "bonding_slave", "mii_status"))}
			if mbps, err := strconv.Atoi(read(filepath.Join(directory, "speed"))); err == nil && mbps > 0 {
				slave.Mbps = mbps
			}
			bond.Slaves = append(bond.Slaves, slave)
		}
		bonds = append(bonds, bond)
	}
	return bonds
}

// readLinuxCheckNICs는 device 링크가 있고 operstate가 up인 NIC를 읽는다. 쓰지 않아 내려간 포트는 판정하지 않는다. root가 필요 없다.
func readLinuxCheckNICs(classNet string) []checkNIC {
	entries, _ := os.ReadDir(classNet)
	read := func(name, file string) string {
		data, _ := os.ReadFile(filepath.Join(classNet, name, file))
		return strings.TrimSpace(string(data))
	}
	var nics []checkNIC
	for _, entry := range entries {
		name := entry.Name()
		if _, err := os.Stat(filepath.Join(classNet, name, "device")); err != nil || read(name, "operstate") != "up" {
			continue
		}
		nic := checkNIC{Name: name, CarrierChanges: -1}
		// 링크 속도를 모르면 speed는 -1이나 EINVAL이다. 0으로 두어 판정하지 않는다.
		if mbps, err := strconv.Atoi(read(name, "speed")); err == nil && mbps > 0 {
			nic.Mbps = mbps
		}
		if changes, err := strconv.Atoi(read(name, "carrier_changes")); err == nil {
			nic.CarrierChanges = changes
		}
		nic.RxErrorsOK = true
		for _, counter := range []string{"rx_crc_errors", "rx_frame_errors"} {
			value, err := strconv.ParseUint(read(name, filepath.Join("statistics", counter)), 10, 64)
			if err != nil {
				nic.RxErrorsOK = false
				continue
			}
			nic.RxErrors += value
		}
		nic.Advertised, nic.Partner, _ = readLinuxEthtoolModes(name)
		nics = append(nics, nic)
	}
	return nics
}

func readLinuxCheckLink(classNet, iface string) checkNetworkLink {
	read := func(name string) string {
		data, _ := os.ReadFile(filepath.Join(classNet, iface, name))
		return strings.TrimSpace(string(data))
	}
	return checkNetworkLink{State: read("operstate"), Carrier: read("carrier")}
}

// readLinuxGatewayNeighbor는 kernel neighbor table에서 gateway 항목의 NUD 상태를 읽는다. root가 필요 없다. 항목이 없거나
// table을 읽지 못하면 빈 문자열이다.
func readLinuxGatewayNeighbor(iface string, gateway netip.Addr) string {
	family := byte(unix.AF_INET)
	if gateway.Is6() {
		family = unix.AF_INET6
	}
	table, err := syscall.NetlinkRIB(unix.RTM_GETNEIGH, int(family))
	if err != nil {
		return ""
	}
	messages, err := syscall.ParseNetlinkMessage(table)
	if err != nil {
		return ""
	}
	names := neighborInterfaceNames{}
	for _, message := range messages {
		if neighbor, ok := parseNeighborMessage(message, family, names); ok && neighbor.iface == iface && neighbor.ip == gateway.String() && !neighbor.deleted {
			return neighbor.state
		}
	}
	return ""
}

func readCheckFileHandles() (*infoFileHandles, error) {
	data, err := os.ReadFile("/proc/sys/fs/file-nr")
	if err != nil {
		return nil, err
	}
	return parseLinuxFileNr(string(data)), nil
}

func readCheckReboot() checkReboot {
	var reboot checkReboot
	info, err := os.Stat("/var/run/reboot-required")
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		reboot.Err = err
	}
	if err == nil {
		reboot.Flag = true
		reboot.Since = info.ModTime()
		if data, err := os.ReadFile("/var/run/reboot-required.pkgs"); err == nil {
			reboot.Packages = uniqueFields(string(data))
		}
	}
	reboot.Running = runningKernelRelease()
	reboot.Boot = readAuditBootTime("/proc/stat")
	matches, _ := filepath.Glob("/boot/vmlinuz-*")
	for _, match := range matches {
		release := strings.TrimPrefix(filepath.Base(match), "vmlinuz-")
		if !strings.Contains(release, "rescue") {
			reboot.Kernels = append(reboot.Kernels, release)
		}
	}
	return reboot
}

// aptCheckTimeout은 apt-check 한 번의 제한이다. apt 캐시를 모두 읽어 1초쯤 걸린다.
const aptCheckTimeout = 10 * time.Second

func readCheckUpdates(ctx context.Context) checkUpdates {
	var updates checkUpdates
	if info, err := os.Stat("/var/lib/apt/periodic/update-success-stamp"); err == nil {
		updates.Updated = info.ModTime()
	}
	if _, err := os.Stat(aptCheckPath); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			err = errCheckNoAptCheck
		}
		updates.Err = err
		return updates
	}
	ctx, cancel := context.WithTimeout(ctx, aptCheckTimeout)
	defer cancel()
	var stderr strings.Builder
	command := exec.CommandContext(ctx, aptCheckPath)
	// apt-check의 출력 형식이 지역 설정을 따르지 않게 한다.
	command.Env = append(os.Environ(), "LC_ALL=C")
	command.Stderr = &stderr
	err := command.Run()
	// 시간이 끝나 죽인 process의 오류는 signal: killed라서 ctx로 판별한다.
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		err = ctx.Err()
	}
	updates.Total, updates.Security, updates.Err = parseAptCheck(stderr.String(), err)
	return updates
}

// smartctlTimeout은 장치 하나를 읽는 제한이다. 잠든 HDD는 깨어나는 데 몇 초가 걸린다.
const smartctlTimeout = 10 * time.Second

func readLinuxStorage(ctx context.Context) checkStorage {
	var storage checkStorage
	// md 모듈이 없는 커널에는 파일이 없다. RAID가 없는 것이고 읽기 실패가 아니다.
	data, err := os.ReadFile("/proc/mdstat")
	switch {
	case err == nil:
		storage.Arrays = parseMdstat(string(data))
	case !errors.Is(err, fs.ErrNotExist):
		storage.ArraysErr = err
	}
	// NVMe와 RAID 없이 붙은 SATA·SAS 디스크는 edc가 SMART를 직접 읽고, 그 밖의 디스크는 smartctl로 읽는다. smartctl이 없어도 edc가
	// 읽은 디스크는 판정한다.
	nvme, nvmeErr := readLinuxNVMeDevices("/sys/class/nvme", "/dev")
	direct, directErr := readLinuxDirectDisks(ctx, "/sys/block", "/sys/class/scsi_host", "/dev")
	readDirect := map[string]bool{}
	for _, device := range direct {
		readDirect[filepath.Base(device.Name)] = true
	}
	others, othersErr := readSmartctlDevices(ctx)
	direct, others = mergeSmartctlDisks(direct, others)
	// MegaRAID 컨트롤러는 edc가 직접 묻는다. 컨트롤러를 읽었으면 그 컨트롤러가 내보낸 VD는 smartctl 없이 판정한 디스크로 본다.
	storage.RAID, storage.RAIDErr = readLinuxMegaRAID("/proc/devices", "/sys/class/scsi_host")
	readRAID := len(storage.RAID) > 0
	storage.Devices, storage.DevicesErr = joinStorageDevices(append(nvme, direct...), errors.Join(nvmeErr, directErr), others, othersErr, readRAID, func() bool {
		return linuxHasNonNVMeDisks("/sys/block", func(name string) bool {
			return readDirect[name] || readRAID && linuxMegaRAIDDisk("/sys/block", "/sys/class/scsi_host", name)
		})
	})
	return storage
}

// readSmartctlDevices는 smartctl이 찾은 장치마다 SMART 판정과 속성을 읽는다. 장치를 열려면 root가 필요하다.
func readSmartctlDevices(ctx context.Context) ([]checkStorageDevice, error) {
	path, err := exec.LookPath("smartctl")
	if err != nil {
		return nil, errCheckNoSmartctl
	}
	if os.Geteuid() != 0 {
		return nil, fmt.Errorf("smartctl: %w", fs.ErrPermission)
	}
	run := func(args ...string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(ctx, smartctlTimeout)
		defer cancel()
		output, err := exec.CommandContext(ctx, path, args...).Output()
		// smartctl의 exit status는 판정 bit를 담으므로 출력이 있으면 오류로 보지 않는다.
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && len(output) > 0 {
			return output, nil
		}
		return output, err
	}
	output, err := run("--scan", "--json")
	if err != nil {
		return nil, fmt.Errorf("smartctl --scan: %w", err)
	}
	var scan smartctlScan
	if err := json.Unmarshal(output, &scan); err != nil {
		return nil, fmt.Errorf("smartctl --scan: %w", err)
	}
	var devices []checkStorageDevice
	var failures []string
	for _, entry := range scan.Devices {
		// NVMe는 readLinuxNVMeDevices가 직접 읽는다.
		if entry.Type == "nvme" {
			continue
		}
		output, err := run("--json", "-H", "-A", "-d", entry.Type, entry.Name)
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", entry.Name, err))
			continue
		}
		name := entry.Name
		// megaraid,N나 cciss,N처럼 한 경로 뒤에 여러 디스크가 있으면 종류까지 붙여야 줄이 구분된다.
		if strings.Contains(entry.Type, ",") {
			name += " [" + entry.Type + "]"
		}
		device, err := parseSmartctlReport(name, output)
		if err != nil {
			failures = append(failures, err.Error())
			continue
		}
		device.Next = "smartctl -a -d " + entry.Type + " " + entry.Name
		devices = append(devices, device)
	}
	if len(failures) > 0 {
		return devices, errors.New(strings.Join(failures, "; "))
	}
	return devices, nil
}

// readLinuxKernelHistory는 /dev/kmsg만 읽는다. journal을 부팅 이후 전체로 읽으면 오래 켜진 호스트에서 수백 MB가 되고, kmsg
// ring buffer는 크기가 정해져 있다. ring buffer가 넘쳤으면 남은 가장 오래된 기록의 시각을 Start로 둔다.
func readLinuxKernelHistory(ctx context.Context) eventsFacts {
	sources, _ := hostEventsSources()
	sources.journal = func(context.Context, time.Time) (io.Reader, []string, error) { return nil, nil, errEventsNoJournal }
	sources.tainted, sources.failedUnits, sources.journalErrors = nil, nil, nil
	var earliest time.Time
	kmsg := sources.kmsg
	sources.kmsg = func(ctx context.Context) ([]string, error) {
		records, err := kmsg(ctx)
		for _, text := range records {
			if record, ok := parseKmsgRecord(text); ok {
				earliest = sources.boot.Add(time.Duration(record.Micros) * time.Microsecond)
				break
			}
		}
		return records, err
	}
	facts := collectEventsFacts(ctx, sources, sources.now.Sub(sources.boot))
	if earliest.After(facts.Start) {
		facts.Start = earliest
	}
	return facts
}

// linuxIPMIDevices는 ipmi_devintf가 만드는 장치 경로다. 배포판과 udev 규칙에 따라 이름이 다르다.
var linuxIPMIDevices = []string{"/dev/ipmi0", "/dev/ipmi/0", "/dev/ipmidev/0"}

// linuxBMCSource는 IPMI 장치가 있을 때만 원천을 준다. VM이나 BMC가 없는 장비에서 매번 skip 줄이 남지 않게 한다.
func linuxBMCSource() func(ctx context.Context) checkBMC {
	for _, device := range linuxIPMIDevices {
		if _, err := os.Stat(device); err == nil {
			return func(ctx context.Context) checkBMC { return readLinuxBMC(ctx, device) }
		}
	}
	return nil
}

// readLinuxBMC는 ipmitool을 한 번만 부른다. sdr list full은 임계값 센서가 담긴 full record만 읽어 sdr elist보다 빠르지만,
// BMC를 거치므로 몇 초 걸린다. --timeout이 지나면 ctx가 process를 끝낸다.
func readLinuxBMC(ctx context.Context, device string) checkBMC {
	// 장치는 root만 열 수 있다. ipmitool의 오류 문장 대신 권한 오류를 받아 needs root로 알린다.
	file, err := os.Open(device)
	if err != nil {
		return checkBMC{Device: device, Err: err}
	}
	file.Close()
	path, err := exec.LookPath("ipmitool")
	if err != nil {
		return checkBMC{Device: device, Err: errCheckNoIpmitool}
	}
	output, err := exec.CommandContext(ctx, path, "sdr", "list", "full").Output()
	if err != nil {
		return checkBMC{Device: device, Err: err}
	}
	return checkBMC{Device: device, Sensors: parseIpmitoolSDR(string(output))}
}
