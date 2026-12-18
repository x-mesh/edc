package edc

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// infoSignals는 자원의 양이 아니라 장애의 원인이 되곤 하는 상태다. 모두 파일, syscall, sysctl로만 읽는다.
// 외부 명령을 띄우면 info가 다시 느려진다. 읽지 못한 값은 비워 두고 그 줄을 출력하지 않는다.
type infoSignals struct {
	// Platform은 하드웨어나 VM의 이름이다. Virtual은 hypervisor를 확인했을 때만 채운다.
	Platform, Virtual, Container string
	Clock                        *infoClock
	DNS                          infoDNS
	OOMKills                     *uint64
	// Pressure는 PSI some avg10의 CPU, memory, I/O 순서다. 없으면 nil이다.
	Pressure []float64
	Disks    map[string]diskSignal
	// LinkSpeeds는 인터페이스 이름별 링크 속도다. 기본 출력의 Local IP 줄에 붙는다. 속도를 알려 주지 않는 장치는 빠진다.
	LinkSpeeds map[string]string

	// 아래는 -v에서만 읽는다.
	Interfaces []infoInterface
	// PhysicalDisks는 물리 디스크와 그 위에 있는 마운트다. Linux에서만 -v일 때 채운다.
	PhysicalDisks []infoPhysicalDisk
	// RAID는 하드웨어 RAID 컨트롤러와 그 뒤의 디스크다. Linux에서 root로 -v일 때만 채운다.
	RAID []checkRAIDController
	// ThreadStates는 thread별 state 수와 D 상태 thread다. Linux에서만 -v일 때 채운다.
	ThreadStates *infoThreadStates
	// TCP는 TCP 연결의 상태별 수와 대기 포트별 수신 연결 수다. Linux에서만 -v일 때 채운다.
	TCP *infoTCPConnections
	// KernelLimits는 PID, thread, inotify, memory map의 커널 한도다. Linux에서만 -v일 때 채운다.
	KernelLimits *infoKernelLimits
	// System은 CPU 구성, firmware, 보안 모듈, 커널 taint다. Linux에서만 -v일 때 채운다.
	System *infoSystemDetails
	// Bonds는 bond마다 slave별 속도와 상태다. Linux에서만 채운다.
	Bonds       []checkBond
	IPv6Default string
	FileHandles *infoFileHandles
}

type infoInterface struct {
	Name string
	MTU  int
	MAC  string
	IPv6 []string
	// Link는 물리 NIC가 알려 주는 속도와 duplex다. 가상 장치와 Wi-Fi는 비어 있다.
	Link string
	// Unaddressed는 쓰는 주소가 없는 물리 NIC다. 링크가 올라와 있어도 Local IP 목록에는 나오지 않는다.
	Unaddressed bool
}

type infoFileHandles struct{ Used, Max uint64 }

// infoClock은 커널의 동기화 표시만 담는다. adjtimex의 오차 값은 쓰지 않는다. maxerror는 마지막 갱신 뒤 늘어나기만 하는
// 상한이라 실제 오차가 0.7 ms인 OCI에서 2273 ms를 보였고, esterror는 systemd-timesyncd가 갱신하지 않아 0이었다.
type infoClock struct {
	Synced bool
}

type infoDNS struct {
	Config resolvConfig
	// Source는 resolv.conf가 local stub을 가리킬 때 실제 서버를 읽어 온 곳이다.
	Source string
	Err    error
}

type diskSignal struct {
	ReadOnly                bool
	InodesUsed, InodesTotal uint64
	// Options와 FSType은 -v에서 보여 주는 마운트 옵션과 파일시스템 종류다. FSType은 Linux에서만 채운다.
	Options, FSType string
	// DeletedOpen은 지워졌지만 process가 아직 열고 있는 파일이다. du에는 보이지 않는데 df에는 잡히는 공간이다.
	DeletedOpen deletedOpenSummary
}

type deletedOpenFile struct {
	Path string
	Size uint64
	PID  int
	Comm string
}

type deletedOpenSummary struct {
	Files uint64
	Bytes uint64
	// Partial은 fd를 하나라도 읽지 못한 것이다. root가 아니면 다른 사용자의 process를 읽지 못한다. 값은 하한이다.
	Partial bool
	// Top은 크기순 상위 파일이다. 잡고 있는 process가 다음 조치다.
	Top []deletedOpenFile
}

type deletedOpenStat struct {
	Dev, Inode, Size, Links uint64
	Regular                 bool
}

const (
	infoDeletedOpenTop = 5
	// infoDeletedOpenFDLimit은 한 번에 보는 fd 수의 상한이다. 큰 호스트에서도 info가 일정하게 끝나게 한다.
	infoDeletedOpenFDLimit = 200000
	// infoDeletedOpenWarnPercent 이상을 지워진 파일이 잡고 있으면 snapshot이 warn을 낸다. 그 아래는 정보로만 보인다.
	infoDeletedOpenWarnPercent = 10
	deletedOpenSuffix          = " (deleted)"
)

// scanDeletedOpen은 /proc/<pid>/fd의 link 가운데 " (deleted)"로 끝나는 것을 st_dev별로 모은다.
// 같은 inode를 여러 fd나 process가 열고 있으면 한 번만 센다. hard link가 남은 파일은 지워진 것이 아니라 뺀다.
// stat은 fd link를 따라가 inode를 읽는다. /proc의 magic link는 지워진 파일도 따라간다.
func scanDeletedOpen(procRoot string, stat func(path string) (deletedOpenStat, error), limit int) map[uint64]*deletedOpenSummary {
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return nil
	}
	summaries := map[uint64]*deletedOpenSummary{}
	seen := map[[2]uint64]bool{}
	partial := false
	examined := 0
	unreadable := func(err error) {
		// 사라진 process나 닫힌 fd는 빈틈이 아니다.
		if !errors.Is(err, fs.ErrNotExist) {
			partial = true
		}
	}
scan:
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || !entry.IsDir() {
			continue
		}
		fdDir := filepath.Join(procRoot, entry.Name(), "fd")
		fds, err := os.ReadDir(fdDir)
		if err != nil {
			unreadable(err)
			continue
		}
		comm := ""
		for _, fd := range fds {
			examined++
			if examined > limit {
				partial = true
				break scan
			}
			path := filepath.Join(fdDir, fd.Name())
			target, err := os.Readlink(path)
			if err != nil {
				unreadable(err)
				continue
			}
			if !strings.HasSuffix(target, deletedOpenSuffix) {
				continue
			}
			info, err := stat(path)
			if err != nil {
				unreadable(err)
				continue
			}
			if !info.Regular || info.Links != 0 {
				continue
			}
			key := [2]uint64{info.Dev, info.Inode}
			if seen[key] {
				continue
			}
			seen[key] = true
			summary := summaries[info.Dev]
			if summary == nil {
				summary = &deletedOpenSummary{}
				summaries[info.Dev] = summary
			}
			if comm == "" {
				data, _ := os.ReadFile(filepath.Join(procRoot, entry.Name(), "comm"))
				comm = strings.TrimSpace(string(data))
			}
			summary.Files++
			summary.Bytes += info.Size
			summary.add(deletedOpenFile{Path: strings.TrimSuffix(target, deletedOpenSuffix), Size: info.Size, PID: pid, Comm: comm})
		}
	}
	if partial {
		for _, summary := range summaries {
			summary.Partial = true
		}
	}
	return summaries
}

func (summary *deletedOpenSummary) add(file deletedOpenFile) {
	summary.Top = append(summary.Top, file)
	sort.SliceStable(summary.Top, func(i, j int) bool { return summary.Top[i].Size > summary.Top[j].Size })
	if len(summary.Top) > infoDeletedOpenTop {
		summary.Top = summary.Top[:infoDeletedOpenTop]
	}
}

// deletedOpenText는 디스크 줄 끝과 snapshot 요약에 쓰는 한 구절이다. 하한이면 ≥를 붙인다.
func deletedOpenText(summary deletedOpenSummary) string {
	bound := ""
	if summary.Partial {
		bound = "≥"
	}
	text := fmt.Sprintf("deleted-open %s%s in %d files", bound, formatSizeShort(summary.Bytes), summary.Files)
	if summary.Files == 1 {
		text = fmt.Sprintf("deleted-open %s%s in 1 file", bound, formatSizeShort(summary.Bytes))
	}
	if len(summary.Top) > 0 && summary.Top[0].Comm != "" {
		text += ", " + summary.Top[0].Comm
	}
	return text
}

// deletedOpenLines는 상위 파일을 한 줄씩 적는다. 크기, process, 경로 순서라 무엇을 재시작할지 바로 보인다.
func deletedOpenLines(summary deletedOpenSummary) []string {
	lines := make([]string, 0, len(summary.Top))
	for _, file := range summary.Top {
		lines = append(lines, fmt.Sprintf("%9s  pid %d %s  %s", formatSizeShort(file.Size), file.PID, file.Comm, file.Path))
	}
	return lines
}

// formatSizeShort는 B부터 TB까지 단위를 고르고 소수 한 자리로 적는다. formatBytes는 디스크 크기용이라 작은 파일이 0.00 GB로 보인다.
func formatSizeShort(bytes uint64) string {
	units := []string{"B", "KB", "MB", "GB", "TB"}
	value := float64(bytes)
	index := 0
	for value >= 1024 && index < len(units)-1 {
		value /= 1024
		index++
	}
	if index == 0 {
		return fmt.Sprintf("%d B", bytes)
	}
	return fmt.Sprintf("%.1f %s", value, units[index])
}

// infoInodeWarnPercent를 넘으면 inode 사용률을 보여 준다. inode가 바닥나면 용량이 남아도 파일을 만들지 못한다.
const infoInodeWarnPercent = 80

// infoDNSShown은 기본 출력에 적는 nameserver의 수다. 나머지는 개수만 적는다.
const infoDNSShown = 3

// systemdResolvedStub은 systemd-resolved가 resolv.conf에 적는 local 주소다. 실제 서버는 따로 읽어야 보인다.
const systemdResolvedStub = "127.0.0.53"

func readInfoDNS(root string) infoDNS {
	data, err := os.ReadFile(filepath.Join(root, "etc/resolv.conf"))
	if err != nil {
		return infoDNS{Err: err}
	}
	dns := infoDNS{Config: parseResolvConf(string(data))}
	if !slices.Equal(dns.Config.Nameservers, []string{systemdResolvedStub}) {
		return dns
	}
	upstream, err := os.ReadFile(filepath.Join(root, "run/systemd/resolve/resolv.conf"))
	if err != nil {
		return dns
	}
	config := parseResolvConf(string(upstream))
	if len(config.Nameservers) == 0 {
		return dns
	}
	// search domain은 stub 쪽 파일에도 같은 값이 있다. 서버만 바꾼다.
	dns.Config.Nameservers, dns.Source = config.Nameservers, "systemd-resolved"
	return dns
}

// collectInfoInterfaces는 주소를 가진 인터페이스의 MTU, MAC, IPv6 주소를 읽는다. 기본 출력의 Local IP는 IPv4만 보여 준다.
// unaddressed가 true를 돌려주는 장치는 주소가 없어도 넣는다. 꽂혀 있지만 설정하지 않은 NIC를 보여 주려는 것이다.
func collectInfoInterfaces(link func(name string) string, unaddressed func(name string) bool) []infoInterface {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var result []infoInterface
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		item := infoInterface{Name: iface.Name, MTU: iface.MTU, MAC: iface.HardwareAddr.String()}
		routable := false
		addresses, _ := iface.Addrs()
		for _, address := range addresses {
			ipnet, ok := address.(*net.IPNet)
			if !ok {
				continue
			}
			if ipnet.IP.To4() != nil {
				routable = true
				continue
			}
			item.IPv6 = append(item.IPv6, ipnet.String())
			routable = routable || !ipnet.IP.IsLinkLocalUnicast()
		}
		// 링크 로컬 IPv6만 가진 장치는 모든 인터페이스가 자동으로 받는 주소뿐이다. macOS에는 이런 가상 장치가 수십 개다.
		if !routable {
			if !unaddressed(iface.Name) {
				continue
			}
			item.Unaddressed = true
		}
		item.Link = link(iface.Name)
		result = append(result, item)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return result
}

// formatLinkSpeed는 NIC가 Mb/s로 알려 주는 속도를 1000 이상이면 Gb/s로 바꾼다. 2500은 2.5 Gb/s가 된다.
func formatLinkSpeed(mbps int) string {
	if mbps >= 1000 {
		return strconv.FormatFloat(float64(mbps)/1000, 'f', -1, 64) + " Gb/s"
	}
	return fmt.Sprintf("%d Mb/s", mbps)
}

func infoInterfaceLine(iface infoInterface) string {
	parts := []string{fmt.Sprintf("mtu %d", iface.MTU)}
	if iface.Link != "" {
		parts = append(parts, iface.Link)
	}
	if iface.MAC != "" {
		parts = append(parts, "MAC "+iface.MAC)
	}
	if len(iface.IPv6) > 0 {
		parts = append(parts, "IPv6 "+strings.Join(iface.IPv6, ", "))
	}
	if iface.Unaddressed {
		parts = append(parts, "no address")
	}
	return fmt.Sprintf("%-15s: %s", iface.Name, strings.Join(parts, " · "))
}

func infoFileHandlesLine(handles *infoFileHandles) string {
	if handles == nil {
		return ""
	}
	// 최근 Linux는 fs.file-max를 LONG_MAX로 두어 사실상 한도가 없다. 그 비율은 늘 0%라 뜻이 없다.
	if handles.Max >= math.MaxInt64 {
		return fmt.Sprintf("%d / unlimited", handles.Used)
	}
	line := fmt.Sprintf("%d / %d", handles.Used, handles.Max)
	if handles.Max > 0 {
		line += fmt.Sprintf(" (%.2f%%)", float64(handles.Used)/float64(handles.Max)*100)
	}
	return line
}

func infoPlatformLine(signals infoSignals) string {
	var parts []string
	for _, value := range []string{signals.Platform, signals.Virtual} {
		if value != "" {
			parts = append(parts, value)
		}
	}
	if signals.Container != "" {
		parts = append(parts, "container: "+signals.Container)
	}
	return strings.Join(parts, " · ")
}

func infoClockLine(clock *infoClock) string {
	if clock == nil {
		return ""
	}
	if !clock.Synced {
		return "not synchronized (kernel reports STA_UNSYNC)"
	}
	return "synchronized"
}

func infoDNSLine(dns infoDNS) string {
	if dns.Err != nil {
		return "unavailable: " + infoSingleLine(dns.Err.Error())
	}
	if len(dns.Config.Nameservers) == 0 {
		return "no nameserver in /etc/resolv.conf"
	}
	shown := dns.Config.Nameservers[:min(len(dns.Config.Nameservers), infoDNSShown)]
	line := strings.Join(shown, ", ")
	if hidden := len(dns.Config.Nameservers) - len(shown); hidden > 0 {
		line += fmt.Sprintf(" (+%d)", hidden)
	}
	if dns.Source != "" {
		line += " via " + dns.Source
	}
	if len(dns.Config.Search) > 0 {
		line += " · search " + strings.Join(dns.Config.Search, " ")
	}
	return line
}

func infoPressureLine(signals infoSignals, color bool) string {
	style := textStyle{color: color}
	var parts []string
	if len(signals.Pressure) == 3 {
		psi := newTopLimits(1, false).psi
		value := func(label string, percent float64) string {
			return label + " " + style.level(fmt.Sprintf("%.2f%%", percent), psi.level(percent))
		}
		parts = append(parts, style.kv("Pressure (some avg10)", style.join(" · ", value("CPU", signals.Pressure[0]), value("Memory", signals.Pressure[1]), value("I/O", signals.Pressure[2]))))
	}
	if signals.OOMKills != nil {
		// 누적 횟수라 한 번이라도 있으면 원인을 볼 일이다. 0과 같은 모양이면 줄 끝에 묻혀 놓친다.
		level := topLevelNormal
		if *signals.OOMKills > 0 {
			level = topLevelWarn
		}
		parts = append(parts, style.kv("OOM kills since boot", style.level(fmt.Sprint(*signals.OOMKills), level)))
	}
	return style.join(" · ", parts...)
}

// diskSignalSuffix는 디스크 줄 끝에 붙일 경고다. 정상이면 빈 문자열이다.
func diskSignalSuffix(signal diskSignal) string {
	var parts []string
	if signal.ReadOnly {
		parts = append(parts, "read-only")
	}
	if signal.InodesTotal > 0 {
		percent := float64(signal.InodesUsed) / float64(signal.InodesTotal) * 100
		if percent >= infoInodeWarnPercent {
			parts = append(parts, fmt.Sprintf("inodes %.0f%%", percent))
		}
	}
	if signal.DeletedOpen.Files > 0 {
		parts = append(parts, deletedOpenText(signal.DeletedOpen))
	}
	if len(parts) == 0 {
		return ""
	}
	return "  (" + strings.Join(parts, " · ") + ")"
}

// infoPhysicalDisk는 물리 디스크 하나다. Kind는 커널의 rotational 값으로 정한 SSD나 HDD다. RAID 컨트롤러가 만든 가상 디스크는
// 컨트롤러가 알려 주는 값이라 실제 매체와 다를 수 있다. Mounts는 파티션, LVM, multipath를 거쳐 이 디스크 위에 놓인 마운트다.
type infoPhysicalDisk struct {
	Name, Kind, Model string
	Size              uint64
	Mounts            []string
	// Health는 NVMe의 SMART/Health 로그다. NVMe가 아니거나 읽지 못했으면 nil이다.
	Health *nvmeHealth
	// ATA와 SAS는 RAID 없이 붙은 SATA·SAS 디스크에서 SG_IO로 읽은 SMART다. 그런 디스크가 아니거나 읽지 못했으면 nil이다.
	ATA *checkATAHealth
	SAS *checkSASHealth
}

// infoSystemDetails는 system 섹션의 -v 줄이다. 읽지 못한 값은 0이나 빈 문자열이고, Taint는 nil이다.
type infoSystemDetails struct {
	Sockets, Cores, Threads, NUMANodes int
	// Virtualization은 CPU flag의 하드웨어 가상화 지원이다. VT-x나 AMD-V다.
	Virtualization       string
	Governor, FreqDriver string
	Firmware, Security   string
	Taint                *uint64
}

// infoKernelLimits는 network 밖의 커널 한도다. 읽지 못한 값은 nil이다. Tasks는 /proc/loadavg의 전체 task 수로,
// thread도 PID를 하나씩 쓰므로 pid_max와 비교한다.
type infoKernelLimits struct {
	Tasks, PIDMax, ThreadsMax, InotifyWatches, InotifyInstances, MaxMapCount *uint64
}

// infoTCPConnections는 대기 소켓을 뺀 TCP 연결의 상태별 수와, 대기 포트마다 받은 established 연결 수다.
type infoTCPConnections struct {
	States  map[string]int
	Inbound map[int]int
}

// infoThreadStates는 모든 thread의 state 수다. /proc/<pid>/stat의 state는 main thread 하나의 것이라, vCPU thread가 도는
// qemu도 main thread가 기다리면 S로 보이고 I/O thread만 D인 process도 놓친다. 그래서 task마다 센다.
type infoThreadStates struct {
	Counts map[string]int
	// Unread는 권한 등으로 stat을 읽지 못한 thread 수이고, Hidden은 /proc의 hidepid로 다른 계정 process가 보이지 않는 것이다.
	// 둘 중 하나라도 있으면 Counts는 일부만 센 값이다.
	Unread int
	Hidden bool
	// Stuck은 D 상태 thread다. 앞의 몇 개만 담고, Counts["D"]가 전체 수다.
	Stuck []infoStuckThread
}

type infoStuckThread struct {
	PID, TID int
	Command  string
}
