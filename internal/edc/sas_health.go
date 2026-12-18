package edc

import (
	"encoding/binary"
	"fmt"
	"time"
)

// SAS 디스크는 ATA SMART 대신 SCSI log page로 건강을 알린다. 위치는 SPC-4(LOG SENSE)와 SBC-3(READ DEFECT DATA)를 따르고,
// smartmontools의 scsicmds.c·scsiprint.cpp와 같은 page·parameter를 읽는다. SCSI 값은 big endian이다.

const (
	sasLogSupported   = 0x00
	sasLogWriteErrors = 0x02
	sasLogReadErrors  = 0x03
	sasLogVerify      = 0x05
	sasLogNonMedium   = 0x06
	sasLogTemperature = 0x0d
	sasLogBackground  = 0x15
	sasLogIE          = 0x2f

	// sasLogTotalUncorrected는 error counter page의 "total uncorrected errors" parameter다.
	sasLogTotalUncorrected = 0x0006
	// sasLogAllocation은 LOG SENSE로 받는 최대 크기다. background scan page는 수십 KB까지 커지지만 첫 parameter만 쓴다.
	sasLogAllocation = 1024
	// sasIEFailurePrediction은 ASC 0x5D(FAILURE PREDICTION THRESHOLD EXCEEDED)다. smartctl이 SMART Health Status를 FAILED로 적는 값이다.
	sasIEFailurePrediction = 0x5d
)

// sasLogPages는 edc가 읽는 page다. page 0x00이 알려 준 지원 목록에 있는 것만 요청한다. 지원하지 않는 page를 요청하면 펌웨어가
// 오류 event를 남길 수 있다.
var sasLogPages = []byte{sasLogWriteErrors, sasLogReadErrors, sasLogVerify, sasLogNonMedium, sasLogTemperature, sasLogBackground, sasLogIE}

var sasBE = binary.BigEndian

// checkSASHealth는 SAS 디스크가 log page로 알려 준 건강이다. 읽지 못한 값은 nil이고, 0과 다르다.
type checkSASHealth struct {
	// ReadUncorrected, WriteUncorrected, VerifyUncorrected는 error counter page의 정정하지 못한 오류 수다. verify는 컨트롤러의
	// patrol read처럼 디스크를 훑어 읽은 경우다.
	ReadUncorrected, WriteUncorrected, VerifyUncorrected *uint64
	NonMedium                                            *uint64
	// GrownDefects는 디스크가 쓰는 동안 결함으로 등록해 다른 곳으로 옮긴 sector 수다.
	GrownDefects   *uint64
	PowerOnMinutes *uint64
	// Temperature와 Trip은 °C다. Trip은 디스크가 고장 위험으로 보는 온도다.
	Temperature, Trip *int
	// IE는 informational exceptions page의 ASC와 ASCQ다. ASC가 0이 아니면 디스크가 고장을 예측했거나 경고를 냈다.
	IE *[2]byte
}

// readSASHealth는 command로 LOG SENSE와 READ DEFECT DATA를 보내 건강을 읽는다. 지원 page 목록을 읽지 못하면 nil이다. 나머지
// 명령이 실패하면 그 값만 nil로 둔다.
func readSASHealth(command func(cdb, data []byte) error) *checkSASHealth {
	supported := make([]byte, 256)
	if command(sasLogSenseCDB(sasLogSupported, len(supported)), supported) != nil {
		return nil
	}
	pages, ok := parseSASLogSupported(supported)
	if !ok {
		return nil
	}
	health := &checkSASHealth{}
	for _, page := range sasLogPages {
		if !pages[page] {
			continue
		}
		data := make([]byte, sasLogAllocation)
		if command(sasLogSenseCDB(page, len(data)), data) == nil {
			health.apply(page, data)
		}
	}
	header := make([]byte, 4)
	// grown defect list만, block format(4)으로 헤더 4바이트만 받는다. 목록 길이로 개수를 센다.
	if command([]byte{scsiReadDefect10, 0, 0x08 | 0x04, 0, 0, 0, 0, 0, byte(len(header)), 0}, header) == nil {
		health.GrownDefects = parseSASDefectHeader(header)
	}
	return health
}

// sasLogSenseCDB는 LOG SENSE(10)이다. PC=01(누적 값), SP=0이라 디스크의 값을 저장하거나 바꾸지 않는다.
func sasLogSenseCDB(page byte, allocation int) []byte {
	return []byte{scsiLogSense, 0, 0x40 | page, 0, 0, 0, 0, byte(allocation >> 8), byte(allocation), 0}
}

// parseSASLogSupported는 page 0x00의 지원 page 목록이다.
func parseSASLogSupported(data []byte) (map[byte]bool, bool) {
	if len(data) < 4 || data[0]&0x3f != sasLogSupported {
		return nil, false
	}
	end := min(4+int(sasBE.Uint16(data[2:])), len(data))
	pages := map[byte]bool{}
	for _, page := range data[4:end] {
		pages[page&0x3f] = true
	}
	return pages, true
}

// parseSASLogParameters는 log page의 parameter다. page 길이가 버퍼보다 길면 버퍼 안에 다 들어온 parameter만 돌려준다.
// 같은 code가 다시 나오면 처음 값을 쓴다. 버퍼가 page보다 짧으면 끝의 빈 바이트가 code 0인 parameter처럼 읽히기 때문이다.
func parseSASLogParameters(data []byte, page byte) (map[uint16][]byte, bool) {
	if len(data) < 4 || data[0]&0x3f != page {
		return nil, false
	}
	end := min(4+int(sasBE.Uint16(data[2:])), len(data))
	parameters := map[uint16][]byte{}
	for offset := 4; offset+4 <= end; {
		length := int(data[offset+3])
		if offset+4+length > end {
			break
		}
		if code := sasBE.Uint16(data[offset:]); parameters[code] == nil {
			parameters[code] = data[offset+4 : offset+4+length]
		}
		offset += 4 + length
	}
	return parameters, true
}

// sasCounter는 길이가 바뀌는 big endian counter다. 8바이트보다 길면 앞자리가 0일 때만 읽는다.
func sasCounter(value []byte) *uint64 {
	if len(value) == 0 {
		return nil
	}
	for len(value) > 8 {
		if value[0] != 0 {
			return nil
		}
		value = value[1:]
	}
	var counter uint64
	for _, b := range value {
		counter = counter<<8 | uint64(b)
	}
	return &counter
}

// sasTemperature는 temperature page의 값이다. 0xFF는 디스크가 온도를 모른다는 뜻이다.
func sasTemperature(value []byte) *int {
	if len(value) < 2 || value[1] == 0xff {
		return nil
	}
	temperature := int(value[1])
	return &temperature
}

func (health *checkSASHealth) apply(page byte, data []byte) {
	parameters, ok := parseSASLogParameters(data, page)
	if !ok {
		return
	}
	switch page {
	case sasLogReadErrors:
		health.ReadUncorrected = sasCounter(parameters[sasLogTotalUncorrected])
	case sasLogWriteErrors:
		health.WriteUncorrected = sasCounter(parameters[sasLogTotalUncorrected])
	case sasLogVerify:
		health.VerifyUncorrected = sasCounter(parameters[sasLogTotalUncorrected])
	case sasLogNonMedium:
		health.NonMedium = sasCounter(parameters[0x0000])
	case sasLogTemperature:
		health.Temperature, health.Trip = sasTemperature(parameters[0x0000]), sasTemperature(parameters[0x0001])
	case sasLogBackground:
		// background scan status parameter의 첫 4바이트가 누적 가동 시간(분)이다.
		if value := parameters[0x0000]; len(value) >= 4 {
			minutes := uint64(sasBE.Uint32(value))
			health.PowerOnMinutes = &minutes
		}
	case sasLogIE:
		if value := parameters[0x0000]; len(value) >= 2 {
			health.IE = &[2]byte{value[0], value[1]}
		}
	}
}

// parseSASDefectHeader는 READ DEFECT DATA(10) 응답 헤더로 grown defect 수를 센다. 디스크가 grown list를 주지 않았거나(GLISTV가
// 0) 항목 크기를 모르는 형식이면 nil이다.
func parseSASDefectHeader(header []byte) *uint64 {
	if len(header) < 4 || header[1]&0x08 == 0 {
		return nil
	}
	size := map[byte]uint64{0: 4, 3: 8, 4: 8, 5: 8}[header[1]&0x07]
	if size == 0 {
		return nil
	}
	count := uint64(sasBE.Uint16(header[2:])) / size
	return &count
}

func (health checkSASHealth) failing() bool {
	return health.IE != nil && health.IE[0] == sasIEFailurePrediction
}

func (health checkSASHealth) hot() bool {
	return health.Temperature != nil && health.Trip != nil && *health.Trip > 0 && *health.Temperature >= *health.Trip
}

func (health checkSASHealth) powerOn() (time.Duration, bool) {
	if health.PowerOnMinutes == nil {
		return 0, false
	}
	return time.Duration(*health.PowerOnMinutes) * time.Minute, true
}

func sasIECode(ie [2]byte) string { return fmt.Sprintf("ASC 0x%02x, ASCQ 0x%02x", ie[0], ie[1]) }
