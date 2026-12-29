package edc

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// 교체된 옛 파일의 끝을 읽지 못하면 조용히 넘어가지 않고 알린 뒤 새 파일을 따라간다.
func TestFollowViewFileReportsAnOldFileItCannotFinish(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.log")
	if err := os.WriteFile(path, []byte("one\ntwo\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	unreadable, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unreadable.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var got string
	followViewFile(ctx, path, file, 4, func(event viewFollowEvent) bool {
		if event.reset != "" {
			got += "<" + event.reset + ">"
		}
		got += string(event.data)
		if got == "two\n" {
			// 같은 inode를 쓰기 전용으로 바꿔 끼우면 Stat은 되고 읽기만 실패한다.
			if err := syscall.Dup3(int(unreadable.Fd()), int(file.Fd()), syscall.O_CLOEXEC); err != nil {
				t.Error(err)
			}
			if err := os.Rename(path, path+".1"); err != nil {
				t.Error(err)
			}
			if err := os.WriteFile(path, []byte("new\n"), 0o600); err != nil {
				t.Error(err)
			}
		}
		return event.err == nil && got != "two\n<replaced_partial>new\n"
	})
	if got != "two\n<replaced_partial>new\n" {
		t.Fatalf("followed %q", got)
	}
}
