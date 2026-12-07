//go:build !linux && !darwin

package edc

import "context"

// fileAttrCollect는 이 운영체제에서 읽을 수 있는 것이 없다. Supported가 false라 검사기는 아무것도 더하지 않는다.
func fileAttrCollect(context.Context, *fileFacts) fileAttrData { return fileAttrData{} }
