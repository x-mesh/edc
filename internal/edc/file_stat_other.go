//go:build !linux && !darwin

package edc

// fileStatPlatform은 이 운영체제에서 os.FileInfo가 이미 준 값 밖에 채우지 않는다.
func fileStatPlatform(*fileFacts, *fileStatData) {}
