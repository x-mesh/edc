//go:build darwin

package edc

import "testing"

func TestDarwinTemperatureReadsOnlyWhenOn(t *testing.T) {
	t.Cleanup(func() { topMacOSTemperature.Store(false) })
	topMacOSTemperature.Store(false)
	snapshot, err := collectResourceSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.TempValid {
		t.Fatalf("temperature read while off: %v", snapshot.TempC)
	}
	topMacOSTemperature.Store(true)
	celsius, ok := readDarwinDieTemperature()
	if !ok {
		// Intel Mac과 macOS VM에는 다이 센서가 없다.
		t.Skip("no SoC die sensor on this host")
	}
	if celsius <= 0 || celsius > darwinTempMax {
		t.Fatalf("die temperature %v", celsius)
	}
	snapshot, err = collectResourceSnapshot()
	if err != nil || !snapshot.TempValid || !(snapshot.TempC > 0 && snapshot.TempC <= darwinTempMax) {
		t.Fatalf("snapshot temp %v valid %v (%v)", snapshot.TempC, snapshot.TempValid, err)
	}
}
