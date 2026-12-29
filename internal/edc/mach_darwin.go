//go:build darwin

package edc

import (
	"encoding/binary"
	"fmt"
	"net"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

// macOS에는 CPU tick을 주는 sysctl이 없고 release는 CGO_ENABLED=0으로 빌드한다.
// 그래서 golang.org/x/sys/unix처럼 libSystem의 Mach 함수를 mach_darwin.s의 trampoline으로 부른다.

//go:linkname darwinSyscall6 syscall.syscall6
func darwinSyscall6(fn, a1, a2, a3, a4, a5, a6 uintptr) (r1, r2 uintptr, err syscall.Errno)

var machHostSelfAddr uintptr

//go:cgo_import_dynamic libc_mach_host_self mach_host_self "/usr/lib/libSystem.B.dylib"

var taskSelfTrapAddr uintptr

//go:cgo_import_dynamic libc_task_self_trap task_self_trap "/usr/lib/libSystem.B.dylib"

var hostProcessorInfoAddr uintptr

//go:cgo_import_dynamic libc_host_processor_info host_processor_info "/usr/lib/libSystem.B.dylib"

var vmDeallocateAddr uintptr

//go:cgo_import_dynamic libc_vm_deallocate vm_deallocate "/usr/lib/libSystem.B.dylib"

const (
	machProcessorCPULoadInfo = 2 // PROCESSOR_CPU_LOAD_INFO
	machCPUStateCount        = 4 // core마다 user, system, idle, nice 순서로 온다
)

// darwinCoreTicks는 core 하나가 부팅 뒤 쌓은 CPU tick이다.
type darwinCoreTicks struct{ User, System, Idle, Nice uint64 }

// port를 돌려주는 Mach 호출은 부를 때마다 port 참조를 하나씩 늘리므로 process당 한 번만 받는다.
// arm64 호출 규약은 32비트 반환값의 상위 비트를 보장하지 않으므로 port와 kern_return_t는 32비트로 자른다.
var (
	darwinHostPort = sync.OnceValue(func() uint32 {
		port, _, _ := darwinSyscall6(machHostSelfAddr, 0, 0, 0, 0, 0, 0)
		return uint32(port)
	})
	// C의 mach_task_self()는 libSystem 변수 mach_task_self_를 읽는 매크로다. Go 1.25 링커는 그 변수 주소를
	// 어셈블리 DATA에 채우지 못해 잘못된 주소를 읽고 멈추므로, 그 변수를 초기화하는 task_self_trap을 직접 부른다.
	darwinTaskPort = sync.OnceValue(func() uint32 {
		port, _, _ := darwinSyscall6(taskSelfTrapAddr, 0, 0, 0, 0, 0, 0)
		return uint32(port)
	})
)

// readDarwinCoreTicks는 host_processor_info로 core별 누적 tick을 읽는다.
func readDarwinCoreTicks() ([]darwinCoreTicks, error) {
	var count, infoCount uint32
	var info *uint32
	result, _, _ := darwinSyscall6(hostProcessorInfoAddr, uintptr(darwinHostPort()), machProcessorCPULoadInfo,
		uintptr(unsafe.Pointer(&count)), uintptr(unsafe.Pointer(&info)), uintptr(unsafe.Pointer(&infoCount)), 0)
	if code := int32(result); code != 0 {
		return nil, fmt.Errorf("host_processor_info: kern_return_t %d", code)
	}
	values := unsafe.Slice(info, infoCount)
	cores := make([]darwinCoreTicks, 0, count)
	for index := 0; index+machCPUStateCount <= len(values); index += machCPUStateCount {
		cores = append(cores, darwinCoreTicks{User: uint64(values[index]), System: uint64(values[index+1]), Idle: uint64(values[index+2]), Nice: uint64(values[index+3])})
	}
	// kernel이 결과 배열을 이 process에 새로 매핑하므로 돌려주지 않으면 호출마다 메모리가 쌓인다.
	address, size := uintptr(unsafe.Pointer(info)), uintptr(infoCount)*unsafe.Sizeof(*info)
	// 해제한 주소를 pointer 변수에 남기지 않는다. 나중에 Go heap이 그 주소를 쓰면 GC가 잘못된 pointer로 멈춘다.
	info = nil
	if result, _, _ := darwinSyscall6(vmDeallocateAddr, uintptr(darwinTaskPort()), address, size, 0, 0, 0); int32(result) != 0 {
		return nil, fmt.Errorf("vm_deallocate: kern_return_t %d", int32(result))
	}
	return cores, nil
}

var hostStatistics64Addr uintptr

//go:cgo_import_dynamic libc_host_statistics64 host_statistics64 "/usr/lib/libSystem.B.dylib"

var hostPageSizeAddr uintptr

//go:cgo_import_dynamic libc_host_page_size host_page_size "/usr/lib/libSystem.B.dylib"

var sysctlbynameAddr uintptr

//go:cgo_import_dynamic libc_sysctlbyname sysctlbyname "/usr/lib/libSystem.B.dylib"

const machHostVMInfo64 = 4 // HOST_VM_INFO64

// darwinVMStatistics64는 <mach/vm_statistics.h>의 vm_statistics64와 같은 순서와 크기(152 byte)다.
// vm_stat 출력과 값을 대조해 offset을 확인했다. vm_stat의 "Pages free"는 FreeCount에서 SpeculativeCount를 뺀 값이다.
type darwinVMStatistics64 struct {
	FreeCount, ActiveCount, InactiveCount, WireCount                                          uint32
	ZeroFillCount, Reactivations, Pageins, Pageouts, Faults, CowFaults, Lookups, Hits, Purges uint64
	PurgeableCount, SpeculativeCount                                                          uint32
	Decompressions, Compressions, Swapins, Swapouts                                           uint64
	CompressorPageCount, ThrottledCount, ExternalPageCount, InternalPageCount                 uint32
	TotalUncompressedPagesInCompressor                                                        uint64
}

// darwinPageSize는 kernel page 크기다. Rosetta의 amd64 process에서 hw.pagesize는 4096이지만
// host_statistics64의 page 수는 kernel page(Apple Silicon 16384) 단위라 host_page_size를 쓴다.
var darwinPageSize = sync.OnceValues(func() (uint64, error) {
	var size uintptr
	result, _, _ := darwinSyscall6(hostPageSizeAddr, uintptr(darwinHostPort()), uintptr(unsafe.Pointer(&size)), 0, 0, 0, 0)
	if code := int32(result); code != 0 {
		return 0, fmt.Errorf("host_page_size: kern_return_t %d", code)
	}
	return uint64(size), nil
})

// readDarwinVMStatistics는 host_statistics64로 page 단위 memory 통계를 읽는다.
func readDarwinVMStatistics() (darwinVMStatistics64, error) {
	var stats darwinVMStatistics64
	count := uint32(unsafe.Sizeof(stats) / unsafe.Sizeof(int32(0)))
	result, _, _ := darwinSyscall6(hostStatistics64Addr, uintptr(darwinHostPort()), machHostVMInfo64, uintptr(unsafe.Pointer(&stats)), uintptr(unsafe.Pointer(&count)), 0, 0)
	if code := int32(result); code != 0 {
		return darwinVMStatistics64{}, fmt.Errorf("host_statistics64: kern_return_t %d", code)
	}
	return stats, nil
}

// darwinSysctl은 sysctlbyname으로 고정 크기 값을 읽는다. kernel이 준 길이가 다르면 구조를 잘못 안 것이므로 실패로 본다.
func darwinSysctl(name string, value unsafe.Pointer, size uintptr) error {
	cname, err := syscall.BytePtrFromString(name)
	if err != nil {
		return err
	}
	length := size
	if result, _, errno := darwinSyscall6(sysctlbynameAddr, uintptr(unsafe.Pointer(cname)), uintptr(value), uintptr(unsafe.Pointer(&length)), 0, 0, 0); int32(result) != 0 {
		return fmt.Errorf("sysctlbyname %s: %w", name, errno)
	}
	if length != size {
		return fmt.Errorf("sysctlbyname %s: %d bytes, want %d", name, length, size)
	}
	return nil
}

// darwinLoadAverage는 <sys/sysctl.h>의 struct loadavg다. fixpt_t 세 개 뒤에 long fscale이 온다.
type darwinLoadAverage struct {
	Load  [3]uint32
	Scale int64
}

// readDarwinLoadAverages는 vm.loadavg에서 1분, 5분, 15분 load average를 읽는다.
func readDarwinLoadAverages() ([3]float64, error) {
	var load darwinLoadAverage
	var averages [3]float64
	if err := darwinSysctl("vm.loadavg", unsafe.Pointer(&load), unsafe.Sizeof(load)); err != nil {
		return averages, err
	}
	if load.Scale == 0 {
		return averages, fmt.Errorf("vm.loadavg: zero fscale")
	}
	for index, value := range load.Load {
		averages[index] = float64(value) / float64(load.Scale)
	}
	return averages, nil
}

// readDarwinLoad1은 1분 load average다.
func readDarwinLoad1() (float64, error) {
	averages, err := readDarwinLoadAverages()
	return averages[0], err
}

// readDarwinMemoryPressure는 kernel이 memory 압박 알림에 쓰는 단계다. dispatch의 DISPATCH_MEMORYPRESSURE_* 값과 같다.
func readDarwinMemoryPressure() (topMemoryPressure, error) {
	var level topMemoryPressure
	if err := darwinSysctl("kern.memorystatus_vm_pressure_level", unsafe.Pointer(&level), unsafe.Sizeof(level)); err != nil {
		return topMemoryPressureUnknown, err
	}
	if !level.known() {
		return topMemoryPressureUnknown, fmt.Errorf("kern.memorystatus_vm_pressure_level: %d", level)
	}
	return level, nil
}

// darwinSwapUsage는 vm.swapusage가 주는 xsw_usage와 크기와 순서가 같아야 한다.
type darwinSwapUsage struct {
	Total, Available, Used uint64
	PageSize               uint32
	Encrypted              int32
}

// readDarwinSwapUsage는 vm.swapusage를 sysctl 명령 없이 읽는다. top sample마다 부르므로 process를 띄우지 않는다.
func readDarwinSwapUsage() (darwinSwapUsage, error) {
	var usage darwinSwapUsage
	err := darwinSysctl("vm.swapusage", unsafe.Pointer(&usage), unsafe.Sizeof(usage))
	return usage, err
}

// readDarwinMemorySize는 hw.memsize, 곧 물리 memory byte 수를 읽는다.
func readDarwinMemorySize() (uint64, error) {
	var total uint64
	err := darwinSysctl("hw.memsize", unsafe.Pointer(&total), unsafe.Sizeof(total))
	return total, err
}

var procPIDInfoAddr, procPIDRusageAddr uintptr

//go:cgo_import_dynamic libc_proc_pidinfo proc_pidinfo "/usr/lib/libSystem.B.dylib"
//go:cgo_import_dynamic libc_proc_pid_rusage proc_pid_rusage "/usr/lib/libSystem.B.dylib"

const (
	darwinProcPIDTaskInfo = 4
	darwinRusageInfoV4    = 4
)

// libproc에 넘기는 구조체는 Apple의 proc_taskinfo와 rusage_info_v4 ABI와 크기와 순서가 같아야 한다.
// kernel은 flavor의 크기만큼 그대로 쓰므로 Go 구조체가 작으면 오류 없이 memory를 덮는다.
type darwinProcessTaskInfo struct {
	VirtualSize, ResidentSize, TotalUser, TotalSystem, ThreadsUser, ThreadsSystem uint64
	Policy, Faults, Pageins, CowFaults, MessagesSent, MessagesReceived            int32
	SyscallsMach, SyscallsUnix, ContextSwitches, Threads, Running, Priority       int32
}

type darwinProcessRusage struct {
	UUID                                                                                  [16]byte
	UserTime, SystemTime                                                                  darwinMachTicks
	IdleWakeups, InterruptWakeups, Pageins                                                uint64
	WiredSize, ResidentSize, Footprint, Started, Exited                                   uint64
	ChildUserTime, ChildSystemTime, ChildIdleWakeups, ChildInterruptWakeups, ChildPageins uint64
	ChildElapsedTime, DiskRead, DiskWrite                                                 uint64
	CPUTimeQoS                                                                            [7]uint64
	BilledSystemTime, ServicedSystemTime                                                  uint64
	LogicalWrites, LifetimeMaxFootprint, Instructions, Cycles                             uint64
	BilledEnergy, ServicedEnergy, IntervalMaxFootprint                                    uint64
	// RunnableTime은 실행 중이거나 CPU를 기다린 시간의 합이다. 실행 시간을 포함한다.
	RunnableTime darwinMachTicks
}

// darwinMachTicks는 Mach absolute time 단위다. Apple Silicon에서는 ns가 아니므로 darwinTimebase로만 ns로 바꾼다.
type darwinMachTicks uint64

func readDarwinProcessThreads(pid int) (int, error) {
	info, err := readDarwinProcessTaskInfo(pid)
	return int(info.Threads), err
}

func readDarwinProcessTaskInfo(pid int) (darwinProcessTaskInfo, error) {
	var info darwinProcessTaskInfo
	size := unsafe.Sizeof(info)
	result, _, errno := darwinSyscall6(procPIDInfoAddr, uintptr(pid), darwinProcPIDTaskInfo, 0, uintptr(unsafe.Pointer(&info)), size, 0)
	if int32(result) <= 0 {
		return darwinProcessTaskInfo{}, fmt.Errorf("proc_pidinfo: %w", errno)
	}
	if uintptr(result) != size {
		return darwinProcessTaskInfo{}, fmt.Errorf("proc_pidinfo: %d bytes, want %d", result, size)
	}
	return info, nil
}

func readDarwinProcessRusage(pid int) (darwinProcessRusage, error) {
	var info darwinProcessRusage
	result, _, errno := darwinSyscall6(procPIDRusageAddr, uintptr(pid), darwinRusageInfoV4, uintptr(unsafe.Pointer(&info)), 0, 0, 0)
	if int32(result) != 0 {
		return darwinProcessRusage{}, fmt.Errorf("proc_pid_rusage: %w", errno)
	}
	return info, nil
}

var machTimebaseInfoAddr uintptr

//go:cgo_import_dynamic libc_mach_timebase_info mach_timebase_info "/usr/lib/libSystem.B.dylib"

type darwinTimebase struct{ Numer, Denom uint32 }

// darwinMachTimebase는 Mach absolute time을 ns로 바꾸는 비율이다. rusage_info의 시간 값은 이 단위라
// Apple Silicon에서는 그대로 ns로 읽으면 125/3배 작다.
var darwinMachTimebase = sync.OnceValues(func() (darwinTimebase, error) {
	var timebase darwinTimebase
	result, _, _ := darwinSyscall6(machTimebaseInfoAddr, uintptr(unsafe.Pointer(&timebase)), 0, 0, 0, 0, 0)
	if code := int32(result); code != 0 {
		return darwinTimebase{}, fmt.Errorf("mach_timebase_info: kern_return_t %d", code)
	}
	if timebase.Numer == 0 || timebase.Denom == 0 {
		return darwinTimebase{}, fmt.Errorf("mach_timebase_info: %d/%d", timebase.Numer, timebase.Denom)
	}
	return timebase, nil
})

// duration은 window 동안의 차이에 쓴다. 누적값에 곱하면 오래 돈 process에서 넘칠 수 있다.
func (timebase darwinTimebase) duration(ticks darwinMachTicks) time.Duration {
	return time.Duration(uint64(ticks) * uint64(timebase.Numer) / uint64(timebase.Denom))
}

var sysctlAddr uintptr

//go:cgo_import_dynamic libc_sysctl sysctl "/usr/lib/libSystem.B.dylib"

const (
	// darwinIfmibDataSize는 <net/if_mib.h>의 ifmibdata 크기다. 이름 16 byte와 u_int 9개 뒤에 if_data64(128 byte)가 온다.
	darwinIfmibDataSize = 180
	// darwinIfDataOffset은 if_data64의 시작이다. <net/if.h>의 pack(4) 때문에 8의 배수가 아닌 52에서 시작한다.
	// netstat -ibnd와 MTU, packet, byte, drop을 대조해 확인했다.
	darwinIfDataOffset = 52
)

// readDarwinNetworkCounters는 켜진 non-loopback interface마다 kernel 통계를 읽는다.
// NET_RT_IFLIST2의 byte counter는 32비트에서 넘어간 뒤 반올림된 값이라 쓰지 않고 net.link.generic.ifdata를 읽는다.
func readDarwinNetworkCounters() ([]netInterfaceCounters, error) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var result []netInterfaceCounters
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		data, err := readDarwinInterfaceData(iface.Index)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", iface.Name, err)
		}
		// 목록을 읽은 뒤 interface가 사라지고 index가 재사용되면 다른 interface의 값을 읽게 된다.
		if name := strings.TrimRight(string(data[:16]), "\x00"); name != iface.Name {
			return nil, fmt.Errorf("ifdata %d is %q, want %q", iface.Index, name, iface.Name)
		}
		counters := parseDarwinInterfaceData(data)
		result = append(result, netInterfaceCounters{
			Name: iface.Name, BytesIn: counters.bytesIn, BytesOut: counters.bytesOut, PacketsIn: counters.packetsIn, PacketsOut: counters.packetsOut,
			Errors: counters.errors, Drops: counters.drops,
		})
	}
	return result, nil
}

// readDarwinInterfaceData는 interface 하나의 ifmibdata를 읽는다.
func readDarwinInterfaceData(index int) ([]byte, error) {
	// CTL_NET, PF_LINK, NETLINK_GENERIC, IFMIB_IFDATA, interface index, IFDATA_GENERAL
	mib := [6]int32{4, 18, 0, 2, int32(index), 1}
	data := make([]byte, darwinIfmibDataSize)
	length := uintptr(len(data))
	if result, _, errno := darwinSyscall6(sysctlAddr, uintptr(unsafe.Pointer(&mib[0])), uintptr(len(mib)), uintptr(unsafe.Pointer(&data[0])), uintptr(unsafe.Pointer(&length)), 0, 0); int32(result) != 0 {
		return nil, fmt.Errorf("sysctl ifdata %d: %w", index, errno)
	}
	if length != darwinIfmibDataSize {
		return nil, fmt.Errorf("sysctl ifdata %d: %d bytes, want %d", index, length, darwinIfmibDataSize)
	}
	return data, nil
}

// parseDarwinInterfaceData는 ifmibdata에서 send queue drop과 if_data64의 packet, error, byte counter를 읽는다.
func parseDarwinInterfaceData(data []byte) darwinNetwork {
	counter := func(offset int) uint64 { return binary.LittleEndian.Uint64(data[darwinIfDataOffset+offset:]) }
	return darwinNetwork{
		packetsIn: counter(24), packetsOut: counter(40),
		bytesIn: counter(64), bytesOut: counter(72),
		errors: counter(32) + counter(48),
		drops:  uint64(binary.LittleEndian.Uint32(data[32:36])),
	}
}
