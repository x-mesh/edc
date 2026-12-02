package edc

import (
	"strings"
	"sync/atomic"
)

// topMacOSTemperature는 macOS에서 SoC 온도 센서를 읽는지다. --columns나 defaults.top.columns에 temp가 있을 때만 켠다.
// 센서를 읽으면 표본마다 20ms 남짓 더 걸린다. edc top setup의 미리보기가 값을 바꾸면 다음 표본부터 따른다. 표본은 tea.Cmd goroutine에서 읽으므로 atomic이다.
// Linux는 이 값과 관계없이 thermal zone 온도를 읽는다.
var topMacOSTemperature atomic.Bool

// darwinTempReading은 IOKit HID 온도 센서 하나의 이름과 값(섭씨)이다.
type darwinTempReading struct {
	name    string
	celsius float64
}

// darwinTempMax는 센서가 줄 수 없는 값이다. 읽기 실패로 생긴 큰 값이 최댓값이 되지 않게 버린다.
const darwinTempMax = 150

func darwinDieSensor(name string) bool { return strings.HasPrefix(name, "PMU tdie") }

// darwinDieTemperature는 SoC 다이 센서(PMU tdie*) 중 가장 높은 온도다. PMU tcal은 보정 센서라 다이 값보다 높게 나오고,
// NAND와 tdev는 다이가 아니므로 쓰지 않는다. 다이 센서가 없으면(Intel Mac, VM) 값이 없다.
func darwinDieTemperature(readings []darwinTempReading) (float64, bool) {
	best, found := 0.0, false
	for _, reading := range readings {
		// 범위 안을 묻는 꼴로 쓴다. NaN은 모든 비교가 거짓이라 범위 밖을 묻는 조건은 통과한다.
		if !darwinDieSensor(reading.name) || !(reading.celsius > 0 && reading.celsius <= darwinTempMax) {
			continue
		}
		if !found || reading.celsius > best {
			best, found = reading.celsius, true
		}
	}
	return best, found
}
