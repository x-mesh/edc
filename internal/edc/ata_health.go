package edc

import (
	"encoding/binary"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// ATA SMART 명령(0xB0)의 feature다. 모두 디스크 상태를 읽기만 한다. SMART에는 SMART를 끄거나, 자가 진단을 시작하거나, log를
// 쓰는 feature도 있어 이 셋만 보낸다.
const (
	ataSMARTReadData       = 0xd0
	ataSMARTReadThresholds = 0xd1
	ataSMARTReadLog        = 0xd5
)

// ATA log 주소다. 0x00은 log마다 몇 sector인지 적힌 목록이고, 0x04는 ACS가 정한 Device Statistics다.
const (
	ataLogDirectory  = 0x00
	ataLogDeviceStat = 0x04
)

const (
	ataSectorSize = 512
	// ataDeviceStatPages는 Device Statistics에서 읽는 page 수다. 수명 사용률이 page 7에 있어 page 0부터 7까지 읽는다.
	ataDeviceStatPages = 8
)

var ataLE = binary.LittleEndian

// checkATAHealth는 RAID 컨트롤러 뒤의 SATA 디스크가 SMART로 알려 준 건강이다. 디스크가 주지 않았거나 읽지 못한 값은 nil이다.
// Failing은 pre-fail 속성 가운데 현재 값이 제조사 임계값 이하로 내려간 속성 번호다. Judged가 false면 임계값을 읽지 못해 판정하지 않았다.
type checkATAHealth struct {
	Reallocated, Pending, Uncorrectable *uint64
	PowerOnHours                        *uint64
	Temperature                         *int
	// Wear는 Device Statistics의 Percentage Used Endurance Indicator다. 속성 표의 수명 값은 제조사마다 번호와 뜻이 달라 쓰지 않는다.
	Wear    *int
	Failing []int
	Judged  bool
}

// ataSMARTCDB는 SMART 명령 하나를 담은 ATA PASS-THROUGH(16) CDB다. PIO data-in으로 sectors개의 512바이트 sector를 받는다.
func ataSMARTCDB(feature, log byte, sectors int) []byte {
	return []byte{
		scsiATAPassThrough16,
		4 << 1, // PROTOCOL: PIO data-in
		0x0e,   // T_DIR=1(디스크에서 읽음), BYT_BLOK=1(sector 단위), T_LENGTH=2(sector count 필드에 길이)
		0, feature,
		0, byte(sectors),
		0, log, // LBA low: SMART READ LOG의 log 주소
		0, 0x4f, // LBA mid, LBA high: SMART 명령의 고정 서명
		0, 0xc2,
		0,
		0xb0, // SMART
		0,
	}
}

// ataSMARTReadOnly는 feature와 log가 읽기 전용 SMART 명령인지다. READ LOG는 log 목록과 Device Statistics만 읽는다.
func ataSMARTReadOnly(feature, log byte, sectors int) error {
	ok := sectors >= 1 && sectors <= ataDeviceStatPages
	switch feature {
	case ataSMARTReadData, ataSMARTReadThresholds:
		ok = ok && log == 0 && sectors == 1
	case ataSMARTReadLog:
		ok = ok && (log == ataLogDirectory || log == ataLogDeviceStat)
	default:
		ok = false
	}
	if !ok {
		return fmt.Errorf("ATA SMART feature 0x%x log 0x%x (%d sectors) is not a read-only command", feature, log, sectors)
	}
	return nil
}

// readATAHealth는 SATA 디스크의 SMART 속성, 임계값, Device Statistics를 읽는다. command는 data에 len(data)/512 sector를 받는다.
// 속성 표를 읽지 못하면 nil이다. 임계값이나 Device Statistics만 읽지 못하면 그 값만 모른다.
func readATAHealth(command func(feature, log byte, data []byte) error) *checkATAHealth {
	data := make([]byte, ataSectorSize)
	if command(ataSMARTReadData, 0, data) != nil {
		return nil
	}
	attributes, ok := parseATAAttributes(data)
	if !ok {
		return nil
	}
	health := &checkATAHealth{}
	thresholds := make([]byte, ataSectorSize)
	if command(ataSMARTReadThresholds, 0, thresholds) == nil {
		if limits, ok := parseATAThresholds(thresholds); ok {
			health.Failing, health.Judged = ataFailingAttributes(attributes, limits), true
		}
	}
	for id, target := range map[int]**uint64{5: &health.Reallocated, 197: &health.Pending, 198: &health.Uncorrectable} {
		if attribute, ok := attributes[id]; ok {
			*target = &attribute.raw
		}
	}
	if attribute, ok := attributes[9]; ok {
		// 일부 제조사는 raw의 위쪽 바이트에 분 단위 값을 함께 둔다. 시간은 아래 4바이트다.
		hours := attribute.raw & 0xffffffff
		health.PowerOnHours = &hours
	}
	if attribute, ok := attributes[194]; ok {
		temperature := int(int8(attribute.raw))
		health.Temperature = &temperature
	}
	directory := make([]byte, ataSectorSize)
	if command(ataSMARTReadLog, ataLogDirectory, directory) != nil || ataLE.Uint16(directory[2*ataLogDeviceStat:]) < ataDeviceStatPages {
		return health
	}
	// Device Statistics page에는 SMART READ DATA와 달리 checksum이 없다. 실제 디스크도 마지막 바이트가 0이고 합이 0이 아니다.
	// page 머리의 page 번호와 통계마다 붙은 supported·valid bit로 응답을 확인한다.
	statistics := make([]byte, ataSectorSize*ataDeviceStatPages)
	if command(ataSMARTReadLog, ataLogDeviceStat, statistics) == nil {
		if value, ok := ataDeviceStat(statistics, 5, 8); ok {
			temperature := int(int8(value))
			health.Temperature = &temperature
		}
		if value, ok := ataDeviceStat(statistics, 7, 8); ok {
			wear := int(value & 0xff)
			health.Wear = &wear
		}
	}
	return health
}

type ataAttribute struct {
	flags   uint16
	current byte
	raw     uint64
}

// parseATAAttributes는 SMART READ DATA의 속성 30개다. checksum이 맞지 않으면 읽지 못한 것으로 본다.
func parseATAAttributes(data []byte) (map[int]ataAttribute, bool) {
	if len(data) < ataSectorSize || !ataChecksum(data) {
		return nil, false
	}
	attributes := map[int]ataAttribute{}
	for index := range 30 {
		entry := data[2+12*index : 14+12*index]
		if entry[0] == 0 {
			continue
		}
		raw := make([]byte, 8)
		copy(raw, entry[5:11])
		attributes[int(entry[0])] = ataAttribute{flags: ataLE.Uint16(entry[1:]), current: entry[3], raw: ataLE.Uint64(raw)}
	}
	return attributes, true
}

// parseATAThresholds는 SMART READ THRESHOLDS의 속성별 임계값이다.
func parseATAThresholds(data []byte) (map[int]byte, bool) {
	if len(data) < ataSectorSize || !ataChecksum(data) {
		return nil, false
	}
	thresholds := map[int]byte{}
	for index := range 30 {
		if id := data[2+12*index]; id != 0 {
			thresholds[int(id)] = data[3+12*index]
		}
	}
	return thresholds, true
}

// ataFailingAttributes는 pre-fail 속성(flag bit 0) 가운데 현재 값이 임계값 이하인 속성이다. ATA는 pre-fail 속성이 임계값 이하로
// 내려가면 고장이 가깝다고 정한다. old-age 속성은 임계값 아래로 내려가도 수명이 다했다는 뜻이라 고장으로 판정하지 않는다.
// 임계값 0은 판정하지 않는다는 뜻이고, 현재 값 0과 0xFE·0xFF, 임계값 0xFE·0xFF는 ATA가 유효한 값으로 정하지 않았다.
func ataFailingAttributes(attributes map[int]ataAttribute, thresholds map[int]byte) []int {
	var failing []int
	for id, attribute := range attributes {
		threshold := thresholds[id]
		if attribute.flags&1 == 0 || threshold == 0 || threshold > 0xfd || attribute.current == 0 || attribute.current > 0xfd {
			continue
		}
		if attribute.current <= threshold {
			failing = append(failing, id)
		}
	}
	slices.Sort(failing)
	return failing
}

func ataChecksum(sector []byte) bool {
	var sum byte
	for _, value := range sector[:ataSectorSize] {
		sum += value
	}
	return sum == 0
}

// ataDeviceStat는 Device Statistics page의 offset에 있는 통계 하나다. 위 바이트의 bit 63은 디스크가 이 통계를 지원한다는 것이고,
// bit 62는 값이 유효하다는 것이다. page 머리의 page 번호가 다르면 읽지 않는다.
func ataDeviceStat(statistics []byte, page, offset int) (uint64, bool) {
	start := page * ataSectorSize
	if len(statistics) < start+ataSectorSize || int(statistics[start+2]) != page {
		return 0, false
	}
	value := ataLE.Uint64(statistics[start+offset:])
	if value>>63 == 0 || value>>62&1 == 0 {
		return 0, false
	}
	return value & (1<<56 - 1), true
}

// failingNames는 임계값 아래로 내려간 속성 번호를 쉼표로 이은 것이다.
func (health *checkATAHealth) failingNames() string {
	names := make([]string, len(health.Failing))
	for index, id := range health.Failing {
		names[index] = strconv.Itoa(id)
	}
	return strings.Join(names, ", ")
}
