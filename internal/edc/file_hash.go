package edc

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"path/filepath"
)

// fileHashLimit은 --full 없이 sha256을 계산하는 파일 크기 상한이다. 테스트가 낮춘다.
var fileHashLimit int64 = fileWholeLimit

const (
	fileChecksumsName  = "checksums.txt"
	fileChecksumsLimit = 1 << 20
)

var fileHashInspector = fileInspector{
	Name:    "hash",
	Order:   210,
	Applies: func(f *fileFacts) bool { return f.Hash },
	Inspect: fileInspectHash,
}

func init() { registerFileInspector(fileHashInspector) }

func fileHashLine(label, value string) fileSection {
	return fileSection{Title: T("file.hash.title"), Lines: []fileLine{{Label: T("file.hash.label." + label), Value: value}}}
}

func fileInspectHash(ctx context.Context, f *fileFacts) fileOutput {
	if filepath.Base(f.Path) == fileChecksumsName {
		return fileOutput{Sections: []fileSection{fileHashLine("sha256", T("file.hash.skip_list", fileChecksumsName))}}
	}
	digest := sha256.New()
	measured, err := fileReadWhole(ctx, f, fileHashLimit, func(chunk []byte) error {
		digest.Write(chunk)
		return nil
	})
	switch {
	case errors.Is(err, errFileNotRegular):
		return fileOutput{Sections: []fileSection{fileHashLine("sha256", T("file.hash.not_regular", T("file.kind."+f.Kind)))}}
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled):
		return fileOutput{
			Metrics:  map[string]any{fileNotMeasuredKey: []string{"sha256: timeout"}},
			Sections: []fileSection{fileHashLine("sha256", T("file.text.timeout"))},
			Next:     []string{"edc file --full " + cleanShellQuote(f.Path)},
		}
	case err != nil:
		return fileOutput{Warnings: []string{T("file.hash.unreadable", viewSanitize(err.Error()))}}
	case !measured:
		return fileNotMeasured(f, "sha256: size_limit")
	}
	sum := hex.EncodeToString(digest.Sum(nil))
	output := fileOutput{
		Metrics:  map[string]any{"hash_sha256": sum},
		Sections: []fileSection{fileHashLine("sha256", sum)},
	}
	list, ok := fileReadChecksums(f)
	if !ok {
		return output
	}
	name := filepath.Base(f.Path)
	want := checksumFor(list, name)
	switch {
	case want == "":
		output.Metrics["hash_checksums"] = "no_entry"
		output.Sections[0].Lines = append(output.Sections[0].Lines, fileLine{Label: T("file.hash.label.checksums"), Value: T("file.hash.no_entry", fileChecksumsName)})
	case want == sum:
		output.Metrics["hash_checksums"] = "match"
		output.Sections[0].Lines = append(output.Sections[0].Lines, fileLine{Label: T("file.hash.label.checksums"), Value: T("file.hash.match", fileChecksumsName)})
	default:
		output.Metrics["hash_checksums"] = "mismatch"
		message := T("file.hash.mismatch", fileChecksumsName, viewSanitize(want), sum)
		output.Warnings = append(output.Warnings, message)
		output.Sections[0].Lines = append(output.Sections[0].Lines, fileLine{Label: T("file.hash.label.checksums"), Value: message})
	}
	return output
}

// fileReadChecksums는 파일과 같은 디렉터리의 checksums.txt를 읽는다. 일반 파일이고 1 MiB 이하일 때만 읽는다.
// FIFO처럼 열면 막히는 이름은 없는 것으로 본다.
func fileReadChecksums(f *fileFacts) ([]byte, bool) {
	path := filepath.Join(filepath.Dir(f.Path), fileChecksumsName)
	info, err := f.Src.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > fileChecksumsLimit {
		return nil, false
	}
	list := &fileFacts{Path: path, RealPath: path, Kind: "regular", Info: info, Src: f.Src}
	file, err := fileOpenRegular(list)
	if err != nil {
		return nil, false
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, fileChecksumsLimit+1))
	if err != nil || len(data) > fileChecksumsLimit {
		return nil, false
	}
	return data, true
}
