package edc

import (
	"context"
	"errors"
	"io"
	"os"
	"syscall"
)

// fileWholeLimit는 파일 전체를 읽는 값(줄 수, hash, 목록)의 기본 상한이다. --full이면 넘어서 읽는다.
const fileWholeLimit = 256 << 20

// fileChunkBytes는 전체 읽기의 한 번 읽기 크기다. 사이마다 ctx를 확인한다.
const fileChunkBytes = 64 << 10

var (
	errFileNotRegular = &messageError{"file.error.not_regular"}
	errFileChanged    = &messageError{"file.warning.changed"}
	errFileNoData     = &messageError{"file.warning.no_data"}
)

// fileOpenRegular는 일반 파일만 연다. FIFO와 장치는 open만으로 막히거나 장치에 영향을 주므로 O_NONBLOCK으로 열고,
// 연 뒤의 Fstat이 Lstat 때와 같은 일반 파일이 아니면 닫는다. 확인과 open 사이에 경로가 바뀐 경우다. 호출한 쪽이 닫는다.
func fileOpenRegular(f *fileFacts) (*os.File, error) {
	reference := f.Info
	if f.Kind != "regular" {
		reference = f.Target
	}
	if f.RealPath == "" || reference == nil || !reference.Mode().IsRegular() {
		return nil, errFileNotRegular
	}
	// 식별한 뒤 경로가 FIFO나 장치로 바뀌었으면 open 자체가 장치에 영향을 줄 수 있으므로 열기 전에 다시 확인한다.
	// 이 확인과 open 사이의 짧은 틈은 아래 Fstat 확인이 막는다.
	if now, err := f.Src.Lstat(f.RealPath); err != nil || !now.Mode().IsRegular() || !os.SameFile(now, reference) {
		return nil, errFileChanged
	}
	file, err := f.Src.Open(f.RealPath, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() || !os.SameFile(info, reference) {
		file.Close()
		return nil, errFileChanged
	}
	return file, nil
}

// fileReadWhole은 파일을 처음부터 fileChunkBytes 이하의 조각으로 fn에 넘긴다. 조각은 fn이 돌아온 뒤 다시 쓰므로 fn이 붙잡지
// 않는다. 끝까지 읽었을 때만 measured가 true다. limit보다 크면 --full이 아닌 한 읽지 않는다. limit <= 0이면 fileWholeLimit다.
func fileReadWhole(ctx context.Context, f *fileFacts, limit int64, fn func(chunk []byte) error) (measured bool, err error) {
	if limit <= 0 {
		limit = fileWholeLimit
	}
	file, err := fileOpenRegular(f)
	if err != nil {
		return false, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return false, err
	}
	if info.Size() > limit && !f.Full {
		return false, nil
	}
	buffer := make([]byte, fileChunkBytes)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		n, err := file.Read(buffer)
		if n > 0 {
			total += int64(n)
			// 읽는 동안 자란 파일도 상한을 넘으면 멈춘다.
			if total > limit && !f.Full {
				return false, nil
			}
			if err := fn(buffer[:n]); err != nil {
				return false, err
			}
		}
		if errors.Is(err, io.EOF) {
			return true, nil
		}
		if errors.Is(err, syscall.EAGAIN) {
			return false, errFileNoData
		}
		if err != nil {
			return false, err
		}
	}
}

// fileNotMeasured는 읽기 상한 때문에 재지 않은 값을 알리는 줄과, 상한 없이 다시 재는 명령이다. metrics에는 "<what>: size_limit"으로 남는다.
func fileNotMeasured(f *fileFacts, what string) fileOutput {
	return fileOutput{
		Metrics:  map[string]any{fileNotMeasuredKey: []string{what + ": size_limit"}},
		Sections: []fileSection{{Lines: []fileLine{{Label: T("file.label.not_measured"), Value: T("file.not_measured", what)}}}},
		Next:     []string{"edc file --full " + cleanShellQuote(f.Path)},
	}
}
