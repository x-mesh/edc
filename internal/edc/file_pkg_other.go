//go:build !linux

package edc

// filePkgHostDB는 이 OS가 dpkg나 rpm 기록을 두는 호스트인지다. Linux가 아니면 filePkgRoot를 지정한 테스트만 기록을 읽는다.
const filePkgHostDB = false
