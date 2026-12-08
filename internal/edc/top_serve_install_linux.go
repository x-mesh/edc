//go:build linux

package edc

func topServeSystemd() bool { return linuxSystemdRunning() }
