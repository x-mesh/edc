package edc

import (
	"runtime/debug"
	"testing"
)

// GC 설정은 process 전역이라 다른 test에 새지 않도록 원래 값으로 되돌린다.
func restoreTraceScreenGC(t *testing.T) {
	t.Helper()
	percent := debug.SetGCPercent(100)
	debug.SetGCPercent(percent)
	limit := debug.SetMemoryLimit(-1)
	t.Cleanup(func() {
		debug.SetGCPercent(percent)
		debug.SetMemoryLimit(limit)
	})
}

func currentGCPercent() int {
	percent := debug.SetGCPercent(100)
	debug.SetGCPercent(percent)
	return percent
}

func TestApplyTraceScreenGCSetsPercentAndMemoryLimit(t *testing.T) {
	restoreTraceScreenGC(t)
	debug.SetGCPercent(100)
	debug.SetMemoryLimit(1 << 40)

	applyTraceScreenGC(func(string) string { return "" }, false)

	if got := currentGCPercent(); got != traceScreenGCPercent {
		t.Fatalf("GC percent = %d, want %d", got, traceScreenGCPercent)
	}
	if got := debug.SetMemoryLimit(-1); got != traceScreenMemoryLimit {
		t.Fatalf("memory limit = %d, want %d", got, traceScreenMemoryLimit)
	}
}

func TestApplyTraceScreenGCKeepsUserSettings(t *testing.T) {
	restoreTraceScreenGC(t)
	debug.SetGCPercent(100)
	debug.SetMemoryLimit(1 << 40)
	env := map[string]string{"GOGC": "200", "GOMEMLIMIT": "1GiB"}

	applyTraceScreenGC(func(name string) string { return env[name] }, false)

	if got := currentGCPercent(); got != 100 {
		t.Fatalf("GC percent = %d, want the value the runtime already has", got)
	}
	if got := debug.SetMemoryLimit(-1); got != 1<<40 {
		t.Fatalf("memory limit = %d, want the value the runtime already has", got)
	}
}

func TestApplyTraceScreenGCKeepsThePercentOfTheStatsScreen(t *testing.T) {
	restoreTraceScreenGC(t)
	debug.SetGCPercent(100)
	debug.SetMemoryLimit(1 << 40)

	applyTraceScreenGC(func(string) string { return "" }, true)

	if got := currentGCPercent(); got != 100 {
		t.Fatalf("GC percent = %d, want the value the runtime already has", got)
	}
	if got := debug.SetMemoryLimit(-1); got != traceScreenMemoryLimit {
		t.Fatalf("memory limit = %d, want %d", got, traceScreenMemoryLimit)
	}
}
