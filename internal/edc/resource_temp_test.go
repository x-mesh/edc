package edc

import (
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestDarwinDieTemperatureUsesOnlyDieSensors(t *testing.T) {
	tests := []struct {
		name     string
		readings []darwinTempReading
		want     float64
		ok       bool
	}{
		{"none", nil, 0, false},
		// M4 Max에서 본 값이다. tcal이 가장 높지만 보정 센서라 쓰지 않는다.
		{"die max", []darwinTempReading{{"PMU tcal", 51.9}, {"PMU tdie4", 48.7}, {"PMU tdie9", 47.9}, {"NAND CH0 temp", 39}, {"PMU tdev3", 42.4}}, 48.7, true},
		{"no die sensor", []darwinTempReading{{"PMU tcal", 51.9}, {"NAND CH0 temp", 39}, {"", 40}}, 0, false},
		{"implausible values", []darwinTempReading{{"PMU tdie1", 0}, {"PMU tdie2", -3}, {"PMU tdie3", 1e6}, {"PMU tdie4", 44.5}}, 44.5, true},
		// NaN은 모든 비교가 거짓이라 범위 검사를 빠져나가기 쉽다.
		{"nan first", []darwinTempReading{{"PMU tdie1", math.NaN()}, {"PMU tdie2", 41}}, 41, true},
		{"only nan", []darwinTempReading{{"PMU tdie1", math.NaN()}}, 0, false},
	}
	for _, test := range tests {
		got, ok := darwinDieTemperature(test.readings)
		if got != test.want || ok != test.ok {
			t.Fatalf("%s: %v %v, want %v %v", test.name, got, ok, test.want, test.ok)
		}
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
		}
		return ansi.Strip(model.View().Content)
	}
	for _, system := range []string{"darwin", "linux"} {
		if text := render(system, "cpu,temp"); !strings.Contains(text, " 48°C") {
			t.Fatalf("%s with temp needs a temperature column:\n%s", system, text)
		}
		if text := render(system, "all"); strings.Contains(text, " 48°C") {
			t.Fatalf("%s without temp must not show a temperature column:\n%s", system, text)
		}
	}
}
