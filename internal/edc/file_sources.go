package edc

import (
	"context"
	"io/fs"
	"os"
	"os/exec"
	"time"
)

// fileSources는 edc file이 호스트에서 읽는 원천이다. 테스트는 필드를 가짜로 바꿔 멈춘 경로, 바뀐 파일, 가짜 /proc을 만든다.
type fileSources struct {
	Lstat    func(string) (fs.FileInfo, error)
	Stat     func(string) (fs.FileInfo, error)
	Readlink func(string) (string, error)
	Open     func(string, int, fs.FileMode) (*os.File, error)
	// Run은 외부 도구를 ctx의 제한 시간 안에서 실행하고 stdout을 돌려준다.
	Run func(ctx context.Context, name string, args ...string) ([]byte, error)
	// ProcRoot는 Linux의 /proc이다. 테스트는 임시 디렉터리를 가리킨다.
	ProcRoot string
	Now      func() time.Time
}

func defaultFileSources() *fileSources {
	return &fileSources{
		Lstat:    os.Lstat,
		Stat:     os.Stat,
		Readlink: os.Readlink,
		Open:     os.OpenFile,
		Run:      fileRunTool,
		ProcRoot: "/proc",
		Now:      time.Now,
	}
}

// fileRunTool은 도구의 출력을 언어 설정과 상관없이 같은 모양으로 읽으려고 LC_ALL=C로 실행한다.
func fileRunTool(ctx context.Context, name string, args ...string) ([]byte, error) {
	command := exec.CommandContext(ctx, name, args...)
	command.Env = append(os.Environ(), "LC_ALL=C")
	return command.Output()
}
