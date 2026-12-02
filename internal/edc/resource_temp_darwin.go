//go:build darwin

package edc

import (
	"slices"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
)

// darwinTempSensors는 IOKit HID 이벤트 시스템의 온도 센서 목록이다. 권한 없이 읽히고, 배포 빌드가 CGO_ENABLED=0이라
// purego로 framework를 연다. 비공개 API라 심볼이나 센서가 없으면 값을 내지 않는다.
// 처음 한 번만 연결하고 목록을 붙잡아 둔다. 표본마다 하는 일은 센서마다 이벤트를 복사해 값을 읽고 놓는 것뿐이다.
type darwinTempSensors struct {
	once     sync.Once
	mutex    sync.Mutex
	ready    bool
	services uintptr
	// indexes와 names는 다이 센서만이다. 이벤트 복사가 센서마다 1ms 남짓 걸려서 쓰지 않는 센서는 읽지 않는다.
	indexes []int
	names   []string

	arrayCount func(uintptr) int
	arrayGet   func(uintptr, int) uintptr
	release    func(uintptr)
	copyEvent  func(uintptr, int64, uintptr, int64) uintptr
	floatValue func(uintptr, int32) float64
}

const (
	darwinHIDTemperatureEvent = 15
	darwinHIDTemperatureField = darwinHIDTemperatureEvent << 16
	darwinCFStringUTF8        = 0x08000100
	darwinCFNumberSInt32      = 3
	// 0xff00/5는 Apple 공급자 페이지의 온도 센서다.
	darwinHIDVendorPage   = 0xff00
	darwinHIDTemperatures = 5
)

var darwinTemps darwinTempSensors

// readDarwinDieTemperature는 SoC 다이 센서 중 가장 높은 온도다.
func readDarwinDieTemperature() (float64, bool) {
	return darwinDieTemperature(darwinTemps.read())
}

func (sensors *darwinTempSensors) read() []darwinTempReading {
	sensors.once.Do(sensors.open)
	sensors.mutex.Lock()
	defer sensors.mutex.Unlock()
	if !sensors.ready {
		return nil
	}
	readings := make([]darwinTempReading, 0, len(sensors.names))
	for position, name := range sensors.names {
		service := sensors.arrayGet(sensors.services, sensors.indexes[position])
		event := sensors.copyEvent(service, darwinHIDTemperatureEvent, 0, 0)
		if event == 0 {
			continue
		}
		readings = append(readings, darwinTempReading{name: name, celsius: sensors.floatValue(event, darwinHIDTemperatureField)})
		sensors.release(event)
	}
	return readings
}

// open은 framework를 열고 온도 센서 목록과 이름을 한 번 읽는다. 하나라도 실패하면 ready는 false로 남는다.
func (sensors *darwinTempSensors) open() {
	defer func() {
		// purego는 없는 심볼을 등록할 때 panic한다. 온도는 보조 값이라 대시보드를 멈추지 않고 값 없이 둔다.
		_ = recover()
	}()
	cf, err := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return
	}
	iokit, err := purego.Dlopen("/System/Library/Frameworks/IOKit.framework/IOKit", purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return
	}
	var (
		numberCreate func(uintptr, int, unsafe.Pointer) uintptr
		stringCreate func(uintptr, string, uint32) uintptr
		dictCreate   func(uintptr, unsafe.Pointer, unsafe.Pointer, int, uintptr, uintptr) uintptr
		getCString   func(uintptr, []byte, int, uint32) bool
		clientCreate func(uintptr) uintptr
		setMatching  func(uintptr, uintptr)
		copyServices func(uintptr) uintptr
		copyProperty func(uintptr, uintptr) uintptr
	)
	purego.RegisterLibFunc(&numberCreate, cf, "CFNumberCreate")
	purego.RegisterLibFunc(&stringCreate, cf, "CFStringCreateWithCString")
	purego.RegisterLibFunc(&dictCreate, cf, "CFDictionaryCreate")
	purego.RegisterLibFunc(&getCString, cf, "CFStringGetCString")
	purego.RegisterLibFunc(&sensors.arrayCount, cf, "CFArrayGetCount")
	purego.RegisterLibFunc(&sensors.arrayGet, cf, "CFArrayGetValueAtIndex")
	purego.RegisterLibFunc(&sensors.release, cf, "CFRelease")
	purego.RegisterLibFunc(&clientCreate, iokit, "IOHIDEventSystemClientCreate")
	purego.RegisterLibFunc(&setMatching, iokit, "IOHIDEventSystemClientSetMatching")
	purego.RegisterLibFunc(&copyServices, iokit, "IOHIDEventSystemClientCopyServices")
	purego.RegisterLibFunc(&copyProperty, iokit, "IOHIDServiceClientCopyProperty")
	purego.RegisterLibFunc(&sensors.copyEvent, iokit, "IOHIDServiceClientCopyEvent")
	purego.RegisterLibFunc(&sensors.floatValue, iokit, "IOHIDEventGetFloatValue")
	keyCallbacks, err := purego.Dlsym(cf, "kCFTypeDictionaryKeyCallBacks")
	if err != nil {
		return
	}
	valueCallbacks, err := purego.Dlsym(cf, "kCFTypeDictionaryValueCallBacks")
	if err != nil {
		return
	}

	page, usage := int32(darwinHIDVendorPage), int32(darwinHIDTemperatures)
	keys := []uintptr{stringCreate(0, "PrimaryUsagePage", darwinCFStringUTF8), stringCreate(0, "PrimaryUsage", darwinCFStringUTF8)}
	values := []uintptr{numberCreate(0, darwinCFNumberSInt32, unsafe.Pointer(&page)), numberCreate(0, darwinCFNumberSInt32, unsafe.Pointer(&usage))}
	product := stringCreate(0, "Product", darwinCFStringUTF8)
	// 사전은 키와 값을 retain하므로 만든 뒤 바로 놓는다. client와 목록은 프로세스가 끝날 때까지 쓴다.
	defer func() {
		for _, object := range append(append(keys, values...), product) {
			if object != 0 {
				sensors.release(object)
			}
		}
	}()
	for _, object := range append(append([]uintptr{}, keys...), values...) {
		if object == 0 {
			return
		}
	}
	matching := dictCreate(0, unsafe.Pointer(&keys[0]), unsafe.Pointer(&values[0]), len(keys), keyCallbacks, valueCallbacks)
	if matching == 0 {
		return
	}
	defer sensors.release(matching)
	client := clientCreate(0)
	if client == 0 {
		return
	}
	setMatching(client, matching)
	services := copyServices(client)
	if services == 0 {
		sensors.release(client)
		return
	}
	count := sensors.arrayCount(services)
	var indexes []int
	var names []string
	buffer := make([]byte, 128)
	for index := range count {
		name := copyProperty(sensors.arrayGet(services, index), product)
		if name == 0 {
			continue
		}
		if getCString(name, buffer, len(buffer), darwinCFStringUTF8) {
			if end := slices.Index(buffer, 0); end >= 0 && darwinDieSensor(string(buffer[:end])) {
				indexes, names = append(indexes, index), append(names, string(buffer[:end]))
			}
		}
		sensors.release(name)
	}
	sensors.services, sensors.indexes, sensors.names, sensors.ready = services, indexes, names, true
}
