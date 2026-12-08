//go:build !linux

package edc

// topServeSystemd는 Linux에서만 참이다. install은 다른 OS에서 systemd를 찾지 않는다.
func topServeSystemd() bool { return false }
