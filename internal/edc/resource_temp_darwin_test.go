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
	if snapshot.TempValid || snapshot.CPUTempValid || snapshot.GPUTempValid {
		t.Fatalf("temperature read while off: %v %v %v", snapshot.TempC, snapshot.CPUTempC, snapshot.GPUTempC)
	}
	topMacOSTemperature.Store(true)
	temps := readDarwinCPUGPUTemperature()
	if !temps.cpuOK {
		// darwinSMCKeys의 키가 없는 Mac(이전 칩, Intel Mac, VM)은 값이 없다.
		t.Skip("no SMC CPU temperature key on this host")
	}
	if !darwinTempPlausible(temps.cpu) || temps.cpuMax < temps.cpu || !darwinTempPlausible(temps.cpuMax) || (temps.gpuOK && !darwinTempPlausible(temps.gpu)) {
		t.Fatalf("cpu %v max %v gpu %v %v", temps.cpu, temps.cpuMax, temps.gpu, temps.gpuOK)
	}
	snapshot, err = collectResourceSnapshot()
	if err != nil || !snapshot.CPUTempValid || !darwinTempPlausible(snapshot.CPUTempC) || !snapshot.CPUTempMaxValid || snapshot.CPUTempMaxC < snapshot.CPUTempC {
		t.Fatalf("snapshot cpu temp %v max %v valid %v (%v)", snapshot.CPUTempC, snapshot.CPUTempMaxC, snapshot.CPUTempValid, err)
	}
}
