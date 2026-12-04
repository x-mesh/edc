package edc

import (
	"math"
	"strings"
	"sync/atomic"
	"time"
)

// topMacOSTemperature는 macOS에서 SMC 온도 키를 읽는지다. --columns나 defaults.top.columns에 temp가 있거나, 대시보드의
// 기본 배치에 온도 칸이 보일 때만 켠다. 키를 읽으면 표본마다 10ms 남짓 더 걸린다(M4 Max, 키 73개). edc top setup의 미리보기가 값을 바꾸면 다음 표본부터 따른다.
// 표본은 tea.Cmd goroutine에서 읽으므로 atomic이다. Linux는 이 값과 관계없이 thermal zone 온도를 읽는다.
var topMacOSTemperature atomic.Bool

type darwinSMCKey struct {
	name string
	code uint32
}

// darwinSMCReadings는 키마다 값을 읽는다. 읽지 못한 키는 빼지 않고 NaN으로 둔다. 빼면 P 코어 묶음이 남은 키만으로
// 받아들여지고, P 코어를 모두 못 읽으면 P 코어 키가 없는 Mac처럼 E 코어만으로 값을 낸다.
func darwinSMCReadings(keys []darwinSMCKey, read func(uint32) (float64, bool)) []darwinSMCReading {
	readings := make([]darwinSMCReading, 0, len(keys))
	for _, key := range keys {
		celsius, ok := read(key.code)
		if !ok {
			celsius = math.NaN()
		}
		readings = append(readings, darwinSMCReading{name: key.name, celsius: celsius})
	}
	return readings
}

// darwinSMCReading은 SMC 온도 키 하나의 이름과 값(섭씨)이다.
type darwinSMCReading struct {
	name    string
	celsius float64
}

const (
	// darwinTempMax는 센서가 줄 수 없는 값이다. 읽기 실패로 생긴 큰 값이 최댓값이 되지 않게 버린다.
	darwinTempMax = 150
	// darwinTempMin 이하는 SMC 키의 온도가 아니다. P 코어 키는 온도 대신 -4, 2.5 같은 작은 값을 낼 때가 있다.
	darwinTempMin = 10
	// darwinPCoreHold는 P 코어 값을 마지막으로 읽은 뒤 이 시간 동안만 쓴다.
	darwinPCoreHold = 15 * time.Second
)

// darwinSMCKind는 SMC 온도 키가 가리키는 부품이다.
type darwinSMCKind int

const (
	darwinSMCPCore darwinSMCKind = iota + 1
	darwinSMCECore
	darwinSMCGPU
)

// darwinSMCKeys는 Stats(exelban/stats)의 키 표에서 M4 행에 있는 키다. Apple은 키 뜻을 공개하지 않는다. Tp0으로 시작하는
// 키는 코어마다 셋씩 묶여 있어 모두 쓰면 같은 코어를 여러 번 센다. M4 Max에서 Tp01은 늘 Tp00보다 8.00, Tp05는 Tp04보다
// 6.50 높아서 이 목록의 cpu 값은 묶음의 낮은 키보다 6~8°C 높다. 다른 칩은 키가 달라서 이 목록에 없는 Mac은 값을 내지
// 않는다. 키 목록은 M4 Max에서만 확인했다.
var darwinSMCKeys = map[string]darwinSMCKind{
	"Tp01": darwinSMCPCore, "Tp05": darwinSMCPCore, "Tp09": darwinSMCPCore, "Tp0D": darwinSMCPCore,
	"Tp0V": darwinSMCPCore, "Tp0Y": darwinSMCPCore, "Tp0b": darwinSMCPCore, "Tp0e": darwinSMCPCore,
	"Te05": darwinSMCECore, "Te0S": darwinSMCECore, "Te09": darwinSMCECore, "Te0H": darwinSMCECore,
	"Tg0G": darwinSMCGPU, "Tg0H": darwinSMCGPU, "Tg1U": darwinSMCGPU, "Tg1k": darwinSMCGPU,
	"Tg0K": darwinSMCGPU, "Tg0L": darwinSMCGPU, "Tg0d": darwinSMCGPU, "Tg0e": darwinSMCGPU, "Tg0j": darwinSMCGPU, "Tg0k": darwinSMCGPU,
}

func darwinTempPlausible(celsius float64) bool {
	return celsius > darwinTempMin && celsius <= darwinTempMax
}

// darwinSMCHotKeyPrefixes는 최댓값만 내는 키의 앞부분이다. 끝 글자를 0-9A-Za-z로 바꿔 가며 이 Mac에 있는 키를 찾는다.
// M4 Max에는 Tp0*, Tp1*, Te0* 키가 65개 있고, Mac Performance Monitor도 이 키들의 최댓값을 CPU 온도로 보인다.
var darwinSMCHotKeyPrefixes = []string{"Tp0", "Tp1", "Te0", "Te1"}

// darwinSMCHotKeys는 평균 목록에 없는 최댓값용 키 가운데 found가 이 Mac에 있다고 답한 키다. listed는 이 Mac에 있는
// 평균용 키다. E 코어 키는 평균용 CPU 키가 있으면 찾는다. P 코어 키가 없는 Mac도 E 코어로 CPU 값을 내기 때문이다. P 코어
// 키는 평균용 P 코어 키가 있을 때만 찾는다. cpuGPU는 그 키들이 온도일 때만 P 코어 최댓값을 받으므로 다른 Mac에서는 쓸 곳이 없다.
func darwinSMCHotKeys(listed []string, found func(name string) bool) []string {
	var pCore, cpu bool
	for _, name := range listed {
		kind := darwinSMCKeys[name]
		pCore = pCore || kind == darwinSMCPCore
		cpu = cpu || kind == darwinSMCPCore || kind == darwinSMCECore
	}
	if !cpu {
		return nil
	}
	const suffixes = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	var names []string
	for _, prefix := range darwinSMCHotKeyPrefixes {
		if strings.HasPrefix(prefix, "Tp") && !pCore {
			continue
		}
		for _, suffix := range suffixes {
			name := prefix + string(suffix)
			if _, average := darwinSMCKeys[name]; !average && found(name) {
				names = append(names, name)
			}
		}
	}
	return names
}

// darwinTemperature는 SMC에서 낸 CPU와 GPU 온도다. cpu와 gpu는 darwinSMCKeys의 평균이고, cpuMax는 CPU 코어 키
// 전체(Tp*, Te*)에서 가장 높은 값이다. cpuMax는 cpuOK일 때만 뜻이 있다.
type darwinTemperature struct {
	cpu, cpuMax, gpu float64
	cpuOK, gpuOK     bool
}

// darwinCoreTemps는 마지막으로 온도를 담고 있던 P 코어 값과 그때의 P 코어 키 최댓값이다.
type darwinCoreTemps struct {
	pCores []float64
	pMax   float64
	at     time.Time
}

// cpuGPU는 SMC 값에서 CPU와 GPU 온도를 낸다. cpu와 gpu는 키 값의 평균이다. 최댓값은 키 하나가 튀면 같이 튀어서
// cpuMax로 따로 낸다.
//
// M4 Max의 P 코어 키는 1초 남짓마다 내용이 바뀐다. 온도를 담는 때가 있고, 모든 키가 40.0인 때와 -4, 4, 2.5 같은
// 작은 값인 때가 있다. 그래서 P 코어 값은 모든 키가 온도 범위 안이고 모두 같지는 않을 때만 받고, 그 밖에는
// 마지막으로 받은 값을 darwinPCoreHold 동안 쓴다. 쓸 P 코어 값이 없으면 CPU 값을 내지 않는다. E 코어만 평균하면
// P 코어보다 5°C 남짓 낮아서 값이 계단처럼 뛴다. E 코어와 GPU 키는 이렇게 바뀌지 않아서 범위 밖 값만 버린다.
//
// 최댓값도 같은 규칙을 따른다. P 코어 키의 최댓값은 평균 키 묶음을 받을 때만 받고 그 묶음과 함께 보존한다.
func (temps *darwinCoreTemps) cpuGPU(readings []darwinSMCReading, now time.Time) darwinTemperature {
	var pCores, cores, gpus []float64
	pMax, eMax := math.Inf(-1), math.Inf(-1)
	for _, reading := range readings {
		switch kind := darwinSMCKeys[reading.name]; {
		case kind == darwinSMCPCore:
			pCores = append(pCores, reading.celsius)
		case kind == darwinSMCECore && darwinTempPlausible(reading.celsius):
			cores = append(cores, reading.celsius)
		case kind == darwinSMCGPU && darwinTempPlausible(reading.celsius):
			gpus = append(gpus, reading.celsius)
		}
		if !darwinTempPlausible(reading.celsius) {
			continue
		}
		switch {
		case strings.HasPrefix(reading.name, "Tp"):
			pMax = math.Max(pMax, reading.celsius)
		case strings.HasPrefix(reading.name, "Te"):
			eMax = math.Max(eMax, reading.celsius)
		}
	}
	if darwinPCoresHoldTemperatures(pCores) {
		temps.pCores, temps.pMax, temps.at = pCores, pMax, now
	}
	hottest := eMax
	switch {
	case len(temps.pCores) > 0 && now.Sub(temps.at) <= darwinPCoreHold:
		cores = append(cores, temps.pCores...)
		hottest = math.Max(hottest, temps.pMax)
	case len(pCores) > 0:
		cores = nil
	}
	var result darwinTemperature
	result.cpu, result.cpuOK = darwinMean(cores)
	result.gpu, result.gpuOK = darwinMean(gpus)
	if result.cpuOK {
		result.cpuMax = hottest
	}
	return result
}

func darwinPCoresHoldTemperatures(values []float64) bool {
	if len(values) < 2 {
		return false
	}
	same := true
	for _, value := range values {
		// 범위 안을 묻는 꼴로 쓴다. NaN은 모든 비교가 거짓이라 범위 밖을 묻는 조건은 통과한다.
		if !darwinTempPlausible(value) {
			return false
		}
		same = same && value == values[0]
	}
	return !same
}

func darwinMean(values []float64) (float64, bool) {
	if len(values) == 0 {
		return 0, false
	}
	sum := 0.0
	for _, value := range values {
		sum += value
	}
	return sum / float64(len(values)), true
}
