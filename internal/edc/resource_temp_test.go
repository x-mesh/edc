package edc

import (
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
)

func TestDarwinCPUGPUTemperatureFromSMC(t *testing.T) {
	at := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	// M4 Max에서 본 값이다. P 코어 키는 온도, 모두 40.0, -4·4·2.5 같은 작은 값을 돌아가며 낸다.
	real := []darwinSMCReading{{"Tp01", 58}, {"Tp05", 60}, {"Te05", 52}, {"Te0S", 50}, {"Tg0K", 48}, {"Tg1U", 50}, {"TaFL", 37}}
	placeholder := []darwinSMCReading{{"Tp01", 40}, {"Tp05", 40}, {"Te05", 52}, {"Te0S", 50}, {"Tg0K", 48}, {"Tg1U", 50}}
	offsets := []darwinSMCReading{{"Tp01", 4}, {"Tp05", 2.5}, {"Te05", 52}, {"Te0S", 50}, {"Tg0K", 48}, {"Tg1U", 50}}
	var temps darwinCoreTemps
	if cpu, cpuOK, gpu, gpuOK := temps.cpuGPU(real, at); !cpuOK || cpu != 55 || !gpuOK || gpu != 49 {
		t.Fatalf("real: cpu %v %v gpu %v %v", cpu, cpuOK, gpu, gpuOK)
	}
	// 온도가 아닌 P 코어 값은 버리고 마지막 P 코어 값을 쓴다.
	for _, readings := range [][]darwinSMCReading{placeholder, offsets} {
		if cpu, ok, _, _ := temps.cpuGPU(readings, at.Add(5*time.Second)); !ok || cpu != 55 {
			t.Fatalf("held: %v %v from %v", cpu, ok, readings)
		}
	}
	// 오래된 P 코어 값은 버린다. E 코어만 평균하면 값이 계단처럼 뛰므로 CPU 값을 내지 않는다. GPU는 그대로다.
	if cpu, ok, gpu, gpuOK := temps.cpuGPU(placeholder, at.Add(darwinPCoreHold+time.Second)); ok || !gpuOK || gpu != 49 {
		t.Fatalf("expired: cpu %v %v gpu %v %v", cpu, ok, gpu, gpuOK)
	}
	// 처음 읽은 P 코어 값이 온도가 아니어도 같다.
	var fresh darwinCoreTemps
	if _, ok, _, _ := fresh.cpuGPU(offsets, at); ok {
		t.Fatal("no P-core temperature yet must give no CPU value")
	}
	// 읽지 못한 키는 NaN으로 온다. P 코어 키 하나라도 못 읽으면 그 묶음을 버리고 마지막 값을 쓴다.
	var partial darwinCoreTemps
	partial.cpuGPU(real, at)
	failed := []darwinSMCReading{{"Tp01", 70}, {"Tp05", math.NaN()}, {"Te05", 52}, {"Te0S", 50}}
	if cpu, ok, _, _ := partial.cpuGPU(failed, at.Add(time.Second)); !ok || cpu != 55 {
		t.Fatalf("a partly failed P-core batch must keep the last batch: %v %v", cpu, ok)
	}
	// P 코어를 모두 못 읽어도 P 코어 키가 있는 Mac이다. 보존값이 지나면 E 코어만으로 내지 않는다.
	allFailed := []darwinSMCReading{{"Tp01", math.NaN()}, {"Tp05", math.NaN()}, {"Te05", 52}, {"Te0S", 50}}
	if _, ok, _, _ := partial.cpuGPU(allFailed, at.Add(darwinPCoreHold+2*time.Second)); ok {
		t.Fatal("failed P-core reads must not fall back to the E-cores")
	}
	// 읽기 함수가 실패한 키도 NaN으로 넘긴다.
	keys := []darwinSMCKey{{"Tp01", 1}, {"Tp05", 2}, {"Te05", 3}}
	readings := darwinSMCReadings(keys, func(code uint32) (float64, bool) { return 60, code != 2 })
	if len(readings) != 3 || !math.IsNaN(readings[1].celsius) || readings[0].celsius != 60 {
		t.Fatalf("failed reads must stay as NaN: %v", readings)
	}
	// P 코어 키가 없는 Mac은 E 코어로 낸다.
	if cpu, ok, _, _ := fresh.cpuGPU([]darwinSMCReading{{"Te05", 52}, {"Te0S", 50}}, at); !ok || cpu != 51 {
		t.Fatalf("e-cores only: %v %v", cpu, ok)
	}
	// 키가 하나도 없으면 값이 없다. NaN과 범위 밖 값도 온도가 아니다.
	var empty darwinCoreTemps
	broken := []darwinSMCReading{{"Tp01", math.NaN()}, {"Tp05", 60}, {"Te05", math.NaN()}, {"Tg0K", 1e6}, {"Tg1U", 0}}
	if _, cpuOK, _, gpuOK := empty.cpuGPU(broken, at); cpuOK || gpuOK {
		t.Fatalf("broken readings gave cpu %v gpu %v", cpuOK, gpuOK)
	}
	if _, cpuOK, _, gpuOK := empty.cpuGPU(nil, at); cpuOK || gpuOK {
		t.Fatal("no readings must give no value")
	}
}

func TestTopTemperatureColumnIsOptIn(t *testing.T) {
	t.Cleanup(func() { topMacOSTemperature.Store(false) })
	if groups, err := parseTopColumns("cpu,temp"); err != nil || !topColumnsReadTemperature(groups) {
		t.Fatalf("cpu,temp: %v %v", groups, err)
	}
	if topColumnsReadTemperature(nil) || slices.ContainsFunc(topAllColumnGroups(), func(group topColumnGroup) bool { return group.name == topTempColumnGroup }) {
		t.Fatal("all must not read the temperature")
	}
	// setup은 temp를 꺼진 채 보이고, 파일에 temp가 있으면 켠 채 열며 표본도 센서를 읽는다.
	model := topSetupFixture(120, 40, topConfig{})
	if topMacOSTemperature.Load() || slices.Contains(topSetupOn(model.settings.columns), "temp") || !slices.ContainsFunc(model.settings.columns, func(item topSetupItem) bool { return item.name == "temp" }) {
		t.Fatalf("default setup columns %v, sampler %v", model.settings.columns, topMacOSTemperature.Load())
	}
	model = topSetupFixture(120, 40, topConfig{Columns: stringPointer("cpu,temp")})
	if !topMacOSTemperature.Load() || model.dirty() || model.settings.columnsValue() != "cpu,temp" {
		t.Fatalf("cpu,temp setup: sampler %v dirty %v value %q", topMacOSTemperature.Load(), model.dirty(), model.settings.columnsValue())
	}
}

func TestTopAllViewShowsTheTemperatureColumnOnlyWhenChosen(t *testing.T) {
	t.Cleanup(func() { topMacOSTemperature.Store(false) })
	render := func(system, columns string) string {
		groups, err := parseTopColumns(columns)
		if err != nil {
			t.Fatal(err)
		}
		model := topSetupFixture(160, 40, topConfig{}).preview.withLayout(topLayout{columns: groups})
		model.details.System, model.view = system, topViewAll
		for index := range model.rows {
			model.rows[index].rate.TempC, model.rows[index].rate.TempValid = 47.6, true
			model.rows[index].rate.CPUTempC, model.rows[index].rate.CPUTempValid = 60.4, true
			model.rows[index].rate.GPUTempC, model.rows[index].rate.GPUTempValid = 52.2, true
		}
		return ansi.Strip(model.View().Content)
	}
	// macOS는 SMC 평균인 cpu와 gpu 두 칸이고, Linux는 thermal zone 최댓값인 max 한 칸이다.
	darwin := render("darwin", "cpu,temp")
	if strings.Contains(darwin, " max") || strings.Contains(darwin, " 48°C") || !strings.Contains(darwin, " 60°C") || !strings.Contains(darwin, " 52°C") {
		t.Fatalf("darwin needs only cpu and gpu temperature columns:\n%s", darwin)
	}
	linux := render("linux", "cpu,temp")
	if !strings.Contains(linux, " max") || !strings.Contains(linux, " 48°C") || strings.Contains(linux, " 60°C") || strings.Contains(linux, " 52°C") {
		t.Fatalf("linux needs one max column and no cpu or gpu column:\n%s", linux)
	}
	for _, system := range []string{"darwin", "linux"} {
		if text := render(system, "cpu,mem"); strings.Contains(text, " 48°C") || strings.Contains(text, " 60°C") || strings.Contains(text, " 52°C") {
			t.Fatalf("%s with a list without temp must not show a temperature column:\n%s", system, text)
		}
	}
	if text := render("linux", "all"); strings.Contains(text, " 48°C") {
		t.Fatalf("linux all must not add the temperature column:\n%s", text)
	}
}

// macOS의 기본 배치는 다른 열을 다 고른 뒤 남은 폭에 cpu와 gpu 칸이 들어갈 때만 붙이고, 그때만 SMC를 읽는다.
func TestTopAllViewAddsTheMacTemperatureWhenWide(t *testing.T) {
	t.Cleanup(func() { topMacOSTemperature.Store(false) })
	render := func(width int) string {
		model := topSetupFixture(width, 40, topConfig{}).preview
		model.details.System, model.view = "darwin", topViewAll
		for index := range model.rows {
			model.rows[index].rate.CPUTempC, model.rows[index].rate.CPUTempValid = 60.4, true
			model.rows[index].rate.GPUTempC, model.rows[index].rate.GPUTempValid = 52.2, true
		}
		return ansi.Strip(model.View().Content)
	}
	if text := render(100); strings.Contains(text, " 60°C") || topMacOSTemperature.Load() {
		t.Fatalf("a narrow dashboard must not show or read the temperature (read %v):\n%s", topMacOSTemperature.Load(), text)
	}
	if text := render(200); !strings.Contains(text, " 60°C") || !strings.Contains(text, " 52°C") || !topMacOSTemperature.Load() {
		t.Fatalf("a wide dashboard needs the cpu and gpu columns (read %v):\n%s", topMacOSTemperature.Load(), text)
	}
	// 붙인 온도 칸은 다른 열을 밀어내지 않는다. 넓은 화면에서도 기본 열은 그대로 있다.
	if text := render(200); !strings.Contains(text, "hot core") {
		t.Fatalf("the temperature columns must not drop other columns:\n%s", text)
	}
}
