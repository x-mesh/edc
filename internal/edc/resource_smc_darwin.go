//go:build darwin

package edc

import (
	"encoding/binary"
	"math"
	"slices"
	"sync"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
)

// darwinSMC는 AppleSMC user client다. 권한 없이 열리고, 배포 빌드가 CGO_ENABLED=0이라 purego로 IOKit을 부른다.
// 처음 한 번만 열고 이 Mac에 있는 온도 키를 붙잡아 둔다. 표본마다 하는 일은 키마다 값을 한 번 읽는 것뿐이다.
type darwinSMC struct {
	once  sync.Once
	mutex sync.Mutex
	ready bool
	conn  uint32
	keys  []darwinSMCKey
	temps darwinCoreTemps
	call  func(uint32, uint32, unsafe.Pointer, uintptr, unsafe.Pointer, *uintptr) int32
}

// darwinSMCData는 AppleSMC의 SMCKeyData_t(80바이트)다. 아래 상수가 필드 위치다.
type darwinSMCData [80]byte

const (
	darwinSMCKeyOffset     = 0
	darwinSMCSizeOffset    = 28
	darwinSMCTypeOffset    = 32
	darwinSMCResultOffset  = 40
	darwinSMCCommandOffset = 42
	darwinSMCBytesOffset   = 48
	// 명령 번호다. IOConnectCallStructMethod의 selector는 늘 2다.
	darwinSMCReadBytes   = 5
	darwinSMCReadKeyInfo = 9
	darwinSMCSelector    = 2
	// darwinSMCFloat는 4바이트 little-endian float 키의 타입("flt ")이다.
	darwinSMCFloat = 0x666c7420
)

var darwinSMCTemps darwinSMC

// readDarwinCPUGPUTemperature는 CPU와 GPU 온도의 평균과 CPU 코어 키의 최댓값이다.
func readDarwinCPUGPUTemperature() darwinTemperature {
	smc := &darwinSMCTemps
	smc.once.Do(smc.open)
	smc.mutex.Lock()
	defer smc.mutex.Unlock()
	if !smc.ready {
		return darwinTemperature{}
	}
	return smc.temps.cpuGPU(darwinSMCReadings(smc.keys, smc.readFloat), time.Now())
}

func (smc *darwinSMC) request(in *darwinSMCData) (darwinSMCData, bool) {
	var out darwinSMCData
	size := uintptr(len(out))
	if smc.call(smc.conn, darwinSMCSelector, unsafe.Pointer(&in[0]), uintptr(len(in)), unsafe.Pointer(&out[0]), &size) != 0 {
		return out, false
	}
	// 0이 아니면 SMC가 키를 거부한 것이다. 없는 키는 0x84다.
	return out, out[darwinSMCResultOffset] == 0
}

func (smc *darwinSMC) readFloat(code uint32) (float64, bool) {
	var in darwinSMCData
	binary.LittleEndian.PutUint32(in[darwinSMCKeyOffset:], code)
	binary.LittleEndian.PutUint32(in[darwinSMCSizeOffset:], 4)
	in[darwinSMCCommandOffset] = darwinSMCReadBytes
	out, ok := smc.request(&in)
	if !ok {
		return 0, false
	}
	return float64(math.Float32frombits(binary.LittleEndian.Uint32(out[darwinSMCBytesOffset:]))), true
}

func darwinSMCKeyCode(name string) uint32 { return binary.BigEndian.Uint32([]byte(name)) }

// open은 AppleSMC를 열고 온도 키 목록을 한 번 만든다. 하나라도 실패하면 ready는 false로 남는다.
func (smc *darwinSMC) open() {
	defer func() {
		// purego는 없는 심볼을 등록할 때 panic한다. 온도는 보조 값이라 대시보드를 멈추지 않고 값 없이 둔다.
		_ = recover()
	}()
	iokit, err := purego.Dlopen("/System/Library/Frameworks/IOKit.framework/IOKit", purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return
	}
	system, err := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return
	}
	var (
		serviceMatching func(string) uintptr
		matchingService func(uint32, uintptr) uint32
		serviceOpen     func(uint32, uint32, uint32, *uint32) int32
		objectRelease   func(uint32) int32
	)
	purego.RegisterLibFunc(&serviceMatching, iokit, "IOServiceMatching")
	purego.RegisterLibFunc(&matchingService, iokit, "IOServiceGetMatchingService")
	purego.RegisterLibFunc(&serviceOpen, iokit, "IOServiceOpen")
	purego.RegisterLibFunc(&objectRelease, iokit, "IOObjectRelease")
	purego.RegisterLibFunc(&smc.call, iokit, "IOConnectCallStructMethod")
	task, err := purego.Dlsym(system, "mach_task_self_")
	if err != nil {
		return
	}
	// IOServiceGetMatchingService가 matching 사전을 가져가므로 따로 놓지 않는다.
	service := matchingService(0, serviceMatching("AppleSMC"))
	if service == 0 {
		return
	}
	defer objectRelease(service)
	// task는 mach_task_self_ 변수의 주소다. uintptr를 바로 포인터로 바꾸지 않고 변수 주소를 거쳐 읽는다.
	if serviceOpen(service, **(**uint32)(unsafe.Pointer(&task)), 0, &smc.conn) != 0 {
		return
	}
	// 이 Mac에 있는 키만 남긴다. 없는 키는 SMC가 0x84로 거부한다.
	for name := range darwinSMCKeys {
		if code := darwinSMCKeyCode(name); smc.floatKey(code) {
			smc.keys = append(smc.keys, darwinSMCKey{name: name, code: code})
		}
	}
	smc.ready = len(smc.keys) > 0
	// 최댓값용 키는 평균용 P 코어 키가 있는 Mac에서만 찾는다. 다른 칩은 평균을 내지 않으므로 읽어도 쓸 곳이 없다.
	if !slices.ContainsFunc(smc.keys, func(key darwinSMCKey) bool { return darwinSMCKeys[key.name] == darwinSMCPCore }) {
		return
	}
	const suffixes = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	for _, prefix := range darwinSMCHotKeyPrefixes {
		for _, suffix := range suffixes {
			name := prefix + string(suffix)
			if _, listed := darwinSMCKeys[name]; listed {
				continue
			}
			if code := darwinSMCKeyCode(name); smc.floatKey(code) {
				smc.keys = append(smc.keys, darwinSMCKey{name: name, code: code})
			}
		}
	}
}

func (smc *darwinSMC) floatKey(code uint32) bool {
	var in darwinSMCData
	binary.LittleEndian.PutUint32(in[darwinSMCKeyOffset:], code)
	in[darwinSMCCommandOffset] = darwinSMCReadKeyInfo
	out, ok := smc.request(&in)
	return ok && binary.LittleEndian.Uint32(out[darwinSMCSizeOffset:]) == 4 && binary.LittleEndian.Uint32(out[darwinSMCTypeOffset:]) == darwinSMCFloat
}
