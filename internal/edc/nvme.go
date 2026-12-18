package edc

import (
	"encoding/binary"
	"errors"
	"math"
)

// nvmeHealth는 NVMe SMART/Health 로그(Log Identifier 02h)에서 쓰는 값이다. 배치는 NVMe Base Specification이 정하므로
// 제조사와 관계없이 같다.
type nvmeHealth struct {
	// CriticalWarning은 bit마다 예비 블록 부족, 온도, 신뢰도 저하, 읽기 전용, 휘발성 백업 실패를 뜻한다.
	CriticalWarning uint8
	TemperatureC    int
	AvailableSpare  uint8
	SpareThreshold  uint8
	PercentageUsed  uint8
	// DataUnitsWritten의 한 단위는 512바이트가 1000개다.
	DataUnitsWritten, PowerOnHours, UnsafeShutdowns, MediaErrors, ErrorLogEntries uint64
}

// nvmeHealthLogSize는 SMART/Health 로그의 크기다.
const nvmeHealthLogSize = 512

var errNVMeShortLog = errors.New("NVMe SMART log is shorter than 512 bytes")

// parseNVMeHealthLog는 little endian인 로그를 읽는다. 128비트 카운터는 하위 64비트만 쓰고, 상위 64비트가 0이 아니면
// 가장 큰 값으로 둔다. 실제 장치에서 64비트를 넘는 값은 나오지 않는다.
func parseNVMeHealthLog(log []byte) (nvmeHealth, error) {
	if len(log) < nvmeHealthLogSize {
		return nvmeHealth{}, errNVMeShortLog
	}
	counter := func(offset int) uint64 {
		if binary.LittleEndian.Uint64(log[offset+8:]) != 0 {
			return math.MaxUint64
		}
		return binary.LittleEndian.Uint64(log[offset:])
	}
	return nvmeHealth{
		CriticalWarning:  log[0],
		TemperatureC:     int(binary.LittleEndian.Uint16(log[1:])) - 273,
		AvailableSpare:   log[3],
		SpareThreshold:   log[4],
		PercentageUsed:   log[5],
		DataUnitsWritten: counter(48),
		PowerOnHours:     counter(128),
		UnsafeShutdowns:  counter(144),
		MediaErrors:      counter(160),
		ErrorLogEntries:  counter(176),
	}, nil
}

// spareLow는 남은 예비 블록이 제조사의 기준보다 적다는 것이다. 기준이 0이면 판정하지 않는다.
func (health nvmeHealth) spareLow() bool {
	return health.SpareThreshold > 0 && health.AvailableSpare < health.SpareThreshold
}

// storageDevice는 check.storage가 판정하는 장치다. critical warning bit가 하나라도 있으면 smartctl과 같이 실패로 본다.
func (health nvmeHealth) storageDevice(name, model string) checkStorageDevice {
	return checkStorageDevice{
		Name: name, Model: model, Next: "edc info disk",
		Failing: health.CriticalWarning != 0, Wear: int(health.PercentageUsed),
		SpareLow: health.spareLow(), MediaErrors: health.MediaErrors,
	}
}
