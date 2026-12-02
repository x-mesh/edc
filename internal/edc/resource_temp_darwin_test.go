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
	cpu, cpuOK, gpu, gpuOK := readDarwinCPUGPUTemperature()
	if !cpuOK {
		// darwinSMCKeys의 키가 없는 Mac(이전 칩, Intel Mac, VM)은 값이 없다.
		t.Skip("no SMC CPU temperature key on this host")
	}
	if !darwinTempPlausible(cpu) || (gpuOK && !darwinTempPlausible(gpu)) {
		t.Fatalf("cpu %v gpu %v %v", cpu, gpu, gpuOK)
	}
	snapshot, err = collectResourceSnapshot()
	if err != nil || !snapshot.CPUTempValid || !darwinTempPlausible(snapshot.CPUTempC) {
		t.Fatalf("snapshot cpu temp %v valid %v (%v)", snapshot.CPUTempC, snapshot.CPUTempValid, err)
	}
}
