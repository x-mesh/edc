//go:build linux

package edc

import (
	"bufio"
	"context"
	"encoding/hex"
	"errors"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

func collectInfoSignals(verbose bool, want func(section string) bool) infoSignals {
	signals := infoSignals{DNS: readInfoDNS("/")}
	signals.Platform, signals.Virtual = linuxPlatform("/")
	signals.Container = linuxContainer("/", os.Getenv("KUBERNETES_SERVICE_HOST") != "")
	signals.Clock = linuxClock()
	if data, err := os.ReadFile("/proc/vmstat"); err == nil {
		if value, ok := parseLinuxVMStatValue(string(data), "oom_kill"); ok {
			signals.OOMKills = &value
		}
	}
	var pressure []float64
	for _, resource := range []string{"cpu", "memory", "io"} {
		values, ok := readLinuxPressure("/proc/pressure/"+resource, "some")
		if !ok {
			pressure = nil
			break
		}
		pressure = append(pressure, values[0])
	}
	signals.Pressure = pressure
	signals.LinkSpeeds = linuxLinkSpeeds("/sys/class/net")
	if !verbose {
		return signals
	}
	// 상세 신호는 각각 한 섹션에서만 쓴다. 스레드 순회와 소켓 열거는 프로세스가 많은 호스트에서 무거우므로 고른 섹션 것만 읽는다.
	if want("network") {
		signals.Interfaces = collectInfoInterfaces(func(name string) string {
			_, detail := readLinuxLink("/sys/class/net", name)
			return detail
		}, func(name string) bool { return linuxStandaloneNIC("/sys/class/net", name) })
		signals.Bonds = readLinuxCheckBonds("/sys/class/net")
		if data, err := os.ReadFile("/proc/net/ipv6_route"); err == nil {
			signals.IPv6Default = parseLinuxIPv6Default(string(data))
		}
	}
	if want("process") {
		signals.ThreadStates = readLinuxThreadStates("/proc")
	}
	if want("listen") {
		signals.TCP = readLinuxTCPConnections("/proc/net")
	}
	if want("limits") {
		signals.KernelLimits = readLinuxKernelLimits("/proc")
	}
	if want("system") {
		signals.System = readLinuxSystemDetails("/")
		if data, err := os.ReadFile("/proc/sys/fs/file-nr"); err == nil {
			signals.FileHandles = parseLinuxFileNr(string(data))
		}
	}
	return signals
}

// linuxUplink는 속도를 실제로 알려 주는 장치 하나다. name은 물리 NIC나 bond의 이름이다.
type linuxUplink struct{ name, speed, duplex string }

// linuxLinkMaxDepth는 bridge → VLAN → bond처럼 내려가는 단계의 상한이다. 순환 구성에서도 끝나게 한다.
const linuxLinkMaxDepth = 4

// readLinuxLink는 name의 링크 속도다. brief는 기본 출력용 속도이고, detail은 -v용으로 duplex를 더한 것이다.
// 물리 NIC와 bond는 자기 값을 쓴다. bond는 커널이 활성 slave 속도를 더해 준다. bridge와 VLAN은 자기 speed가 실제 회선
// 속도가 아니므로(bridge는 10000을 주기도 한다) lower_* 링크를 따라 내려가 물리 NIC나 bond에 닿으면 그 값을 쓰고
// "via <이름>"을 붙인다. VM 탭, veth, vxlan 같은 장치는 속도가 없다.
func readLinuxLink(classNet, name string) (brief, detail string) {
	uplinks := linuxUplinks(classNet, name, 0)
	if len(uplinks) == 1 && uplinks[0].name == name {
		return uplinks[0].speed, strings.TrimSpace(uplinks[0].speed + " " + uplinks[0].duplex)
	}
	var briefs, details []string
	for _, uplink := range uplinks {
		briefs = append(briefs, uplink.speed+" via "+uplink.name)
		details = append(details, strings.TrimSpace(uplink.speed+" "+uplink.duplex)+" via "+uplink.name)
	}
	return strings.Join(briefs, ", "), strings.Join(details, ", ")
}

func linuxUplinks(classNet, name string, depth int) []linuxUplink {
	directory := filepath.Join(classNet, name)
	kind := linuxDevType(directory)
	if kind == "bond" || (kind == "" && linuxPhysicalInterface(classNet, name)) {
		speed, duplex := readLinuxSpeedFiles(directory)
		if speed == "" {
			return nil
		}
		return []linuxUplink{{name: name, speed: speed, duplex: duplex}}
	}
	if (kind != "bridge" && kind != "vlan") || depth >= linuxLinkMaxDepth {
		return nil
	}
	lowers, _ := filepath.Glob(filepath.Join(directory, "lower_*"))
	var uplinks []linuxUplink
	for _, lower := range lowers {
		uplinks = append(uplinks, linuxUplinks(classNet, strings.TrimPrefix(filepath.Base(lower), "lower_"), depth+1)...)
	}
	return uplinks
}

// linuxStandaloneNIC는 위에 다른 장치가 없고 링크가 올라온 물리 NIC다. 주소가 없어도 -v에 보여 줄 장치다.
// bond slave, bridge 포트, VLAN을 얹은 NIC는 위쪽 장치의 "via"로 이미 보이므로 뺀다. 그런 NIC에는 master나
// bridge·VLAN을 가리키는 upper_* 링크가 있다. macvlan처럼 linuxUplinks가 따라 내려오지 않는 상위 장치만 있으면 남긴다.
// 링크가 내려간 빈 포트도 뺀다.
func linuxStandaloneNIC(classNet, name string) bool {
	directory := filepath.Join(classNet, name)
	if linuxDevType(directory) != "" || !linuxPhysicalInterface(classNet, name) {
		return false
	}
	if _, err := os.Lstat(filepath.Join(directory, "master")); err == nil {
		return false
	}
	uppers, _ := filepath.Glob(filepath.Join(directory, "upper_*"))
	for _, upper := range uppers {
		if kind := linuxDevType(filepath.Join(classNet, strings.TrimPrefix(filepath.Base(upper), "upper_"))); kind == "bridge" || kind == "vlan" {
			return false
		}
	}
	speed, _ := readLinuxSpeedFiles(directory)
	return speed != ""
}

// linuxDevType은 uevent의 DEVTYPE이다. 물리 NIC, VM 탭, veth는 비어 있다.
func linuxDevType(directory string) string {
	data, err := os.ReadFile(filepath.Join(directory, "uevent"))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		if value, ok := strings.CutPrefix(line, "DEVTYPE="); ok {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// readLinuxSpeedFiles는 speed와 duplex 파일을 읽는다. 링크가 내려가 있으면 읽기가 실패하거나 -1이라 speed가 비어 있다.
func readLinuxSpeedFiles(directory string) (speed, duplex string) {
	data, err := os.ReadFile(filepath.Join(directory, "speed"))
	if err != nil {
		return "", ""
	}
	mbps, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || mbps <= 0 {
		return "", ""
	}
	if data, err := os.ReadFile(filepath.Join(directory, "duplex")); err == nil {
		if value := strings.TrimSpace(string(data)); value != "unknown" {
			duplex = value
		}
	}
	return formatLinkSpeed(mbps), duplex
}

// linuxLinkSpeeds는 인터페이스마다 링크 속도를 읽는다. 기본 출력에도 쓰므로 -v가 아니어도 읽는다.
func linuxLinkSpeeds(classNet string) map[string]string {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	speeds := map[string]string{}
	for _, iface := range interfaces {
		if speed, _ := readLinuxLink(classNet, iface.Name); speed != "" {
			speeds[iface.Name] = speed
		}
	}
	return speeds
}

const (
	linuxRouteUp      = 0x1   // RTF_UP
	linuxRouteGateway = 0x2   // RTF_GATEWAY
	linuxRouteReject  = 0x200 // RTF_REJECT
)

// parseLinuxIPv6Default는 /proc/net/ipv6_route에서 metric이 가장 낮은 기본 경로를 고른다. 열은 목적지, 길이, 출발지, 길이,
// next hop, metric, refcnt, use, flags, 장치 순서이고 주소는 32자리 16진수다.
func parseLinuxIPv6Default(input string) string {
	best, bestMetric := "", uint64(0)
	for _, line := range strings.Split(input, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 10 || fields[0] != strings.Repeat("0", 32) || fields[1] != "00" || fields[9] == "lo" {
			continue
		}
		metric, err1 := strconv.ParseUint(fields[5], 16, 32)
		flags, err2 := strconv.ParseUint(fields[8], 16, 32)
		if err1 != nil || err2 != nil || flags&linuxRouteUp == 0 || flags&linuxRouteReject != 0 {
			continue
		}
		route := "dev " + fields[9]
		if flags&linuxRouteGateway != 0 {
			if raw, err := hex.DecodeString(fields[4]); err == nil && len(raw) == 16 {
				route = netip.AddrFrom16([16]byte(raw)).String() + " " + route
			}
		}
		if best == "" || metric < bestMetric {
			best, bestMetric = route, metric
		}
	}
	return best
}

// parseLinuxFileNr는 할당한 수, 쓰지 않는 수, 한도 순서인 file-nr에서 사용 중인 수와 한도를 읽는다.
func parseLinuxFileNr(input string) *infoFileHandles {
	fields := strings.Fields(input)
	if len(fields) < 3 {
		return nil
	}
	allocated, err1 := strconv.ParseUint(fields[0], 10, 64)
	unused, err2 := strconv.ParseUint(fields[1], 10, 64)
	limit, err3 := strconv.ParseUint(fields[2], 10, 64)
	if err1 != nil || err2 != nil || err3 != nil || unused > allocated {
		return nil
	}
	return &infoFileHandles{Used: allocated - unused, Max: limit}
}

func collectDiskSignals(disks []diskDetails, verbose bool) map[string]diskSignal {
	var options, types map[string]string
	if verbose {
		if data, err := os.ReadFile("/proc/self/mounts"); err == nil {
			options = parseLinuxMountOptions(string(data))
			types = parseLinuxMountTypes(string(data))
		}
	}
	signals := map[string]diskSignal{}
	deleted := scanDeletedOpen("/proc", linuxDeletedOpenStat, infoDeletedOpenFDLimit)
	for _, disk := range visibleDisks(disks) {
		if signal, ok := statfsDiskSignal(disk.Mount); ok {
			signal.Options, signal.FSType = options[disk.Mount], types[disk.Mount]
			if dev, ok := mountDevice(disk.Mount); ok && deleted[dev] != nil {
				signal.DeletedOpen = *deleted[dev]
			}
			signals[disk.Mount] = signal
		}
	}
	return signals
}

func linuxDeletedOpenStat(path string) (deletedOpenStat, error) {
	var stat unix.Stat_t
	if err := unix.Stat(path, &stat); err != nil {
		return deletedOpenStat{}, err
	}
	size := stat.Size
	if size < 0 {
		size = 0
	}
	return deletedOpenStat{Dev: uint64(stat.Dev), Inode: stat.Ino, Size: uint64(size), Links: uint64(stat.Nlink), Regular: stat.Mode&unix.S_IFMT == unix.S_IFREG}, nil
}

// mountDevice는 마운트 지점의 st_dev다. 같은 파일 시스템의 파일은 같은 값을 가지므로 fd의 st_dev와 맞춘다.
func mountDevice(mount string) (uint64, bool) {
	var stat unix.Stat_t
	if err := unix.Stat(mount, &stat); err != nil {
		return 0, false
	}
	return uint64(stat.Dev), true
}

// parseLinuxMountOptions는 /proc/self/mounts에서 마운트 지점마다 옵션을 읽는다. 같은 곳에 겹쳐 붙이면 마지막 것이 보인다.
func parseLinuxMountOptions(input string) map[string]string {
	options := map[string]string{}
	for _, line := range strings.Split(input, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 4 {
			options[unescapeMountField(fields[1])] = fields[3]
		}
	}
	return options
}

// parseLinuxMountTypes는 /proc/self/mounts에서 마운트 지점마다 파일시스템 종류를 읽는다.
func parseLinuxMountTypes(input string) map[string]string {
	types := map[string]string{}
	for _, line := range strings.Split(input, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 3 {
			types[unescapeMountField(fields[1])] = fields[2]
		}
	}
	return types
}

// collectRAIDControllers는 MegaRAID 컨트롤러를 읽는다. root가 아니면 관리 장치를 열 수 없어 비워 두고, 이유는 edc check가 알린다.
func collectRAIDControllers() []checkRAIDController {
	controllers, _ := readLinuxMegaRAID("/proc/devices", "/sys/class/scsi_host")
	return controllers
}

func collectPhysicalDisks(disks []diskDetails) []infoPhysicalDisk {
	physical := linuxPhysicalDisks("/sys/block", visibleDisks(disks), func(device string) string {
		// /dev/mapper/onn-var는 /dev/dm-10을 가리킨다. 커널 이름을 알아야 /sys/block에서 찾을 수 있다.
		if resolved, err := filepath.EvalSymlinks(device); err == nil {
			device = resolved
		}
		return filepath.Base(device)
	})
	// root가 아니면 ioctl이 거절되므로 건강 값 없이 보여 준다. 이유는 edc check가 알린다.
	direct := map[string]checkStorageDevice{}
	devices, _ := readLinuxDirectDisks(context.Background(), "/sys/block", "/sys/class/scsi_host", "/dev")
	for _, device := range devices {
		direct[filepath.Base(device.Name)] = device
	}
	for index := range physical {
		if controller := linuxNVMeController(physical[index].Name); controller != "" {
			if health, err := readLinuxNVMeHealth(filepath.Join("/dev", controller)); err == nil {
				physical[index].Health = &health
			}
		}
		if device, ok := direct[physical[index].Name]; ok {
			physical[index].ATA, physical[index].SAS = device.ATA, device.SAS
		}
	}
	return physical
}

// linuxPhysicalDisks는 /sys/block에서 device 링크가 있고 크기가 0이 아닌 디스크를 고르고, 광학 드라이브는 뺀다. dm, md, loop, zram은 device 링크가
// 없어 빠진다. 마운트는 장치의 커널 이름에서 시작해 파티션이면 부모 디스크로, dm이나 md면 slaves로 내려가 닿은 디스크에 붙인다.
func linuxPhysicalDisks(sysBlock string, disks []diskDetails, kernelName func(device string) string) []infoPhysicalDisk {
	entries, err := os.ReadDir(sysBlock)
	if err != nil {
		return nil
	}
	read := func(parts ...string) string {
		data, _ := os.ReadFile(filepath.Join(append([]string{sysBlock}, parts...)...))
		return strings.TrimSpace(string(data))
	}
	parent := map[string]string{}
	var physical []infoPhysicalDisk
	index := map[string]int{}
	for _, entry := range entries {
		name := entry.Name()
		if children, err := os.ReadDir(filepath.Join(sysBlock, name)); err == nil {
			for _, child := range children {
				if _, err := os.Stat(filepath.Join(sysBlock, name, child.Name(), "partition")); err == nil {
					parent[child.Name()] = name
				}
			}
		}
		if _, err := os.Stat(filepath.Join(sysBlock, name, "device")); err != nil {
			continue
		}
		// SCSI type 5는 광학 드라이브다. 미디어가 없어도 1 GB 가까운 크기를 보고하므로 디스크로 보지 않는다.
		if read(name, "device", "type") == "5" {
			continue
		}
		sectors, err := strconv.ParseUint(read(name, "size"), 10, 64)
		if err != nil || sectors == 0 {
			continue
		}
		disk := infoPhysicalDisk{Name: name, Size: sectors * 512}
		switch read(name, "queue", "rotational") {
		case "0":
			disk.Kind = "SSD"
		case "1":
			disk.Kind = "HDD"
		}
		vendor := read(name, "device", "vendor")
		// SATA 디스크는 vendor가 모두 ATA라 구분에 쓸모가 없다.
		if vendor == "ATA" {
			vendor = ""
		}
		disk.Model = strings.TrimSpace(vendor + " " + read(name, "device", "model"))
		index[name] = len(physical)
		physical = append(physical, disk)
	}
	// slaves 링크는 순환하지 않지만, 깊이 대신 이미 방문한 장치로 멈춰 dm·md 계층이 몇 단계든 끝까지 따라간다.
	var leaves func(name string, visited map[string]bool) []string
	leaves = func(name string, visited map[string]bool) []string {
		if disk, ok := parent[name]; ok {
			name = disk
		}
		if _, ok := index[name]; ok {
			return []string{name}
		}
		if visited[name] {
			return nil
		}
		visited[name] = true
		slaves, _ := os.ReadDir(filepath.Join(sysBlock, name, "slaves"))
		var found []string
		for _, slave := range slaves {
			found = append(found, leaves(slave.Name(), visited)...)
		}
		return found
	}
	for _, disk := range disks {
		if !strings.HasPrefix(disk.Device, "/dev/") {
			continue
		}
		seen := map[string]bool{}
		for _, leaf := range leaves(kernelName(disk.Device), map[string]bool{}) {
			if position, ok := index[leaf]; ok && !seen[leaf] {
				seen[leaf] = true
				physical[position].Mounts = append(physical[position].Mounts, disk.Mount)
			}
		}
	}
	return physical
}

// readLinuxSystemDetails는 /sys의 CPU topology와 cpufreq, DMI의 BIOS, LSM 상태, /proc의 taint와 CPU flag를 읽는다.
func readLinuxSystemDetails(root string) *infoSystemDetails {
	text := func(path string) string {
		data, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(data))
	}
	details := &infoSystemDetails{}
	cpus, _ := filepath.Glob(filepath.Join(root, "sys/devices/system/cpu/cpu[0-9]*"))
	packages, cores := map[string]bool{}, map[string]bool{}
	for _, cpu := range cpus {
		relative, _ := filepath.Rel(root, cpu)
		pkg, core := text(filepath.Join(relative, "topology/physical_package_id")), text(filepath.Join(relative, "topology/core_id"))
		// offline CPU에는 topology가 없다. 켜진 CPU만 센다.
		if pkg == "" || core == "" {
			continue
		}
		details.Threads++
		packages[pkg] = true
		cores[pkg+"/"+core] = true
	}
	details.Sockets, details.Cores = len(packages), len(cores)
	nodes, _ := filepath.Glob(filepath.Join(root, "sys/devices/system/node/node[0-9]*"))
	details.NUMANodes = len(nodes)
	details.Governor = text("sys/devices/system/cpu/cpu0/cpufreq/scaling_governor")
	details.FreqDriver = text("sys/devices/system/cpu/cpu0/cpufreq/scaling_driver")
	details.Firmware = strings.Join(strings.Fields(text("sys/class/dmi/id/bios_vendor")+" "+text("sys/class/dmi/id/bios_version")), " ")
	if date := text("sys/class/dmi/id/bios_date"); date != "" && details.Firmware != "" {
		details.Firmware += " (" + date + ")"
	}
	switch enforce := text("sys/fs/selinux/enforce"); {
	case enforce == "1":
		details.Security = "SELinux enforcing"
	case enforce == "0":
		details.Security = "SELinux permissive"
	case text("sys/module/apparmor/parameters/enabled") == "Y":
		details.Security = "AppArmor enabled"
	default:
		details.Security = linuxSecurityFromLSMList(text("sys/kernel/security/lsm"))
	}
	if value, err := strconv.ParseUint(text("proc/sys/kernel/tainted"), 10, 64); err == nil {
		details.Taint = &value
	}
	if file, err := os.Open(filepath.Join(root, "proc/cpuinfo")); err == nil {
		scanner := bufio.NewScanner(file)
		scanner.Buffer(make([]byte, 64*1024), 1024*1024)
		for scanner.Scan() {
			name, flags, found := strings.Cut(scanner.Text(), ":")
			if !found || strings.TrimSpace(name) != "flags" {
				continue
			}
			for _, flag := range strings.Fields(flags) {
				switch flag {
				case "vmx":
					details.Virtualization = "VT-x"
				case "svm":
					details.Virtualization = "AMD-V"
				}
			}
			break
		}
		file.Close()
	}
	return details
}

// readLinuxKernelLimits는 /proc/sys의 커널 한도와 /proc/loadavg의 task 수를 읽는다. 하나도 읽지 못하면 nil이다.
func readLinuxKernelLimits(proc string) *infoKernelLimits {
	read := func(path string, field int) *uint64 {
		data, err := os.ReadFile(filepath.Join(proc, path))
		fields := strings.Fields(string(data))
		if err != nil || len(fields) <= field {
			return nil
		}
		value, err := strconv.ParseUint(fields[field], 10, 64)
		if err != nil {
			return nil
		}
		return &value
	}
	limits := &infoKernelLimits{
		PIDMax: read("sys/kernel/pid_max", 0), ThreadsMax: read("sys/kernel/threads-max", 0),
		InotifyWatches: read("sys/fs/inotify/max_user_watches", 0), InotifyInstances: read("sys/fs/inotify/max_user_instances", 0),
		MaxMapCount: read("sys/vm/max_map_count", 0),
	}
	// loadavg의 넷째 칸은 "실행 중/전체" task 수다.
	if data, err := os.ReadFile(filepath.Join(proc, "loadavg")); err == nil {
		if fields := strings.Fields(string(data)); len(fields) > 3 {
			if _, total, found := strings.Cut(fields[3], "/"); found {
				if value, err := strconv.ParseUint(total, 10, 64); err == nil {
					limits.Tasks = &value
				}
			}
		}
	}
	if *limits == (infoKernelLimits{}) {
		return nil
	}
	return limits
}

// readLinuxTCPConnections는 /proc/net/tcp와 tcp6에서 대기 socket을 뺀 연결을 상태별로 세고, 대기 포트를 local port로
// 쓰는 established 연결을 그 포트가 받은 연결로 센다. 두 파일을 모두 읽지 못하면 nil이다.
func readLinuxTCPConnections(procNet string) *infoTCPConnections {
	// 연결이 수백만 개인 host도 있어 행 전체를 담지 않고 상태와 로컬 포트만 남긴다.
	type socket struct {
		state string
		port  uint16
	}
	var sockets []socket
	read := false
	for _, name := range []string{"tcp", "tcp6"} {
		file, err := os.Open(filepath.Join(procNet, name))
		if err != nil {
			continue
		}
		scanner := bufio.NewScanner(file)
		for scanner.Scan() {
			fields := strings.Fields(scanner.Text())
			if len(fields) < 4 || fields[0] == "sl" {
				continue
			}
			_, portText, ok := strings.Cut(fields[1], ":")
			port, err := strconv.ParseUint(portText, 16, 16)
			if !ok || err != nil {
				continue
			}
			state := linuxTCPStates[strings.ToUpper(fields[3])]
			if state == "" {
				state = fields[3]
			}
			sockets = append(sockets, socket{state: state, port: uint16(port)})
		}
		file.Close()
		read = true
	}
	if !read {
		return nil
	}
	listening := map[uint16]bool{}
	for _, socket := range sockets {
		if socket.state == "LISTEN" {
			listening[socket.port] = true
		}
	}
	connections := &infoTCPConnections{States: map[string]int{}, Inbound: map[int]int{}}
	for _, socket := range sockets {
		if socket.state == "LISTEN" {
			continue
		}
		connections.States[strings.ToLower(strings.ReplaceAll(socket.state, "_", "-"))]++
		if socket.state == "ESTABLISHED" && listening[socket.port] {
			connections.Inbound[int(socket.port)]++
		}
	}
	return connections
}

// infoStuckThreadRows는 D 상태 thread를 몇 개까지 담을지다. 수는 Counts가 전부 센다.
const infoStuckThreadRows = 5

// readLinuxThreadStates는 /proc/<pid>/task/<tid>/stat마다 state를 센다. 읽는 사이에 끝난 thread는 건너뛴다.
func readLinuxThreadStates(proc string) *infoThreadStates {
	tasks, _ := filepath.Glob(filepath.Join(proc, "[0-9]*", "task", "[0-9]*", "stat"))
	if len(tasks) == 0 {
		return nil
	}
	states := &infoThreadStates{Counts: map[string]int{}, Hidden: os.Geteuid() != 0 && linuxProcHidesPIDs(filepath.Join(proc, "self", "mounts"))}
	for _, task := range tasks {
		data, err := os.ReadFile(task)
		// 끝난 thread의 파일은 ENOENT나 ESRCH를 낸다. 그 밖의 실패는 세지 못한 thread로 남긴다.
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, unix.ESRCH) {
				states.Unread++
			}
			continue
		}
		text := string(data)
		open, end := strings.IndexByte(text, '('), strings.LastIndexByte(text, ')')
		fields := strings.Fields(text[min(end+1, len(text)):])
		if open < 0 || end < open || len(fields) == 0 {
			continue
		}
		state := fields[0]
		states.Counts[state]++
		if state == "D" && len(states.Stuck) < infoStuckThreadRows {
			tid, _ := strconv.Atoi(filepath.Base(filepath.Dir(task)))
			pid, _ := strconv.Atoi(filepath.Base(filepath.Dir(filepath.Dir(filepath.Dir(task)))))
			states.Stuck = append(states.Stuck, infoStuckThread{PID: pid, TID: tid, Command: text[open+1 : end]})
		}
	}
	return states
}

// linuxMajorLSMs는 접근 통제를 맡는 보안 모듈이다. capability, yama, lockdown, landlock, bpf 같은 모듈은 늘 켜져 있거나
// 프로그램이 스스로 거는 것이라 보안 모듈이 있다고 보지 않는다.
var linuxMajorLSMs = []struct{ name, label string }{{"selinux", "SELinux"}, {"apparmor", "AppArmor"}, {"smack", "Smack"}, {"tomoyo", "TOMOYO"}}

// linuxSecurityFromLSMList는 /sys/kernel/security/lsm의 켜진 모듈 목록으로 보안 모듈을 정한다. SELinux와 AppArmor 파일로
// 판정하지 못했을 때만 쓴다. 목록이 없으면(4.15 이전 커널이나 securityfs 미마운트) 모른다는 뜻의 빈 값이고, 목록에 주요 모듈이
// 없을 때만 none이다. 목록에 SELinux나 AppArmor가 있는데 상태 파일을 읽지 못했으면 상태를 모르므로 이름만 적는다.
func linuxSecurityFromLSMList(list string) string {
	if list == "" {
		return ""
	}
	enabled := strings.Split(list, ",")
	for _, module := range linuxMajorLSMs {
		if slices.Contains(enabled, module.name) {
			return module.label
		}
	}
	return "none"
}

// linuxProcHidesPIDs는 /proc가 hidepid로 마운트되어 다른 계정의 process가 보이지 않는지 본다.
func linuxProcHidesPIDs(mounts string) bool {
	data, err := os.ReadFile(mounts)
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 || fields[1] != "/proc" || fields[2] != "proc" {
			continue
		}
		for _, option := range strings.Split(fields[3], ",") {
			if value, ok := strings.CutPrefix(option, "hidepid="); ok && value != "0" && value != "off" {
				return true
			}
		}
	}
	return false
}

// linuxCloudAssetTags는 제조사 이름에 클라우드가 드러나지 않는 곳의 chassis asset tag다. OCI는 sys_vendor를 QEMU로 둔다.
var linuxCloudAssetTags = map[string]string{"OracleCloud.com": "Oracle Cloud"}

// linuxPlatform은 DMI의 제조사와 제품 이름을 잇는다. 클라우드는 이 값에 서비스와 instance type을 적는다
// (예: Amazon EC2 m5.large). VM은 CPU의 hypervisor flag나 QEMU/KVM의 DMI 이름으로만 판단하고, 아니라고 bare metal로 단정하지 않는다.
// ARM은 cpuinfo에 hypervisor flag가 없어 DMI 이름이 유일한 단서다.
func linuxPlatform(root string) (platform, virtual string) {
	read := func(name string) string {
		data, _ := os.ReadFile(filepath.Join(root, "sys/class/dmi/id", name))
		return strings.TrimSpace(string(data))
	}
	vendor, product := read("sys_vendor"), read("product_name")
	switch {
	case product == "":
		platform = vendor
	case vendor == "" || strings.HasPrefix(product, vendor):
		platform = product
	default:
		platform = vendor + " " + product
	}
	if cloud := linuxCloudAssetTags[read("chassis_asset_tag")]; cloud != "" {
		platform = strings.TrimSuffix(cloud+" · "+platform, " · ")
	}
	isVirtual := vendor == "QEMU" || strings.Contains(product, "Virtual Machine")
	if cpuinfo, err := os.ReadFile(filepath.Join(root, "proc/cpuinfo")); err == nil && linuxCPUHasHypervisor(string(cpuinfo)) {
		isVirtual = true
	}
	// 제품 이름이 이미 VM이라고 말하면 되풀이하지 않는다.
	if isVirtual && !strings.Contains(strings.ToLower(platform), "virtual machine") {
		virtual = "virtual machine"
	}
	return platform, virtual
}

func linuxCPUHasHypervisor(cpuinfo string) bool {
	for _, line := range strings.Split(cpuinfo, "\n") {
		key, value, found := strings.Cut(line, ":")
		if found && strings.TrimSpace(key) == "flags" {
			return strings.Contains(" "+value+" ", " hypervisor ")
		}
	}
	return false
}

// linuxContainer는 runtime이 남기는 표식으로 container 안인지 본다. 표식이 없으면 비워 둔다.
func linuxContainer(root string, kubernetes bool) string {
	if kubernetes {
		return "kubernetes"
	}
	if _, err := os.Stat(filepath.Join(root, ".dockerenv")); err == nil {
		return "docker"
	}
	if _, err := os.Stat(filepath.Join(root, "run/.containerenv")); err == nil {
		return "podman"
	}
	return ""
}

// linuxClock은 adjtimex를 읽기만 한다. modes가 0이면 시계를 바꾸지 않아 권한이 필요 없다.
func linuxClock() *infoClock {
	var timex unix.Timex
	state, err := unix.Adjtimex(&timex)
	if err != nil {
		return nil
	}
	return &infoClock{Synced: timex.Status&unix.STA_UNSYNC == 0 && state != unix.TIME_ERROR}
}

func parseLinuxVMStatValue(input, name string) (uint64, bool) {
	for _, line := range strings.Split(input, "\n") {
		key, value, found := strings.Cut(line, " ")
		if found && key == name {
			parsed, err := strconv.ParseUint(strings.TrimSpace(value), 10, 64)
			return parsed, err == nil
		}
	}
	return 0, false
}

func statfsDiskSignal(path string) (diskSignal, bool) {
	var stat unix.Statfs_t
	if err := unix.Statfs(path, &stat); err != nil {
		return diskSignal{}, false
	}
	signal := diskSignal{ReadOnly: stat.Flags&unix.ST_RDONLY != 0}
	// btrfs처럼 inode 수를 정하지 않는 파일 시스템은 0을 준다.
	if stat.Files > 0 && stat.Ffree <= stat.Files {
		signal.InodesUsed, signal.InodesTotal = stat.Files-stat.Ffree, stat.Files
	}
	return signal, true
}
