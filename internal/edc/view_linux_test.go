package edc

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"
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

// 읽는 도중 오류가 나도 그 앞까지 읽은 바이트는 내보낸 뒤 오류를 알린다. 파일보다 길게 mmap한 메모리를 /proc/self/mem으로 읽으면
// 파일이 있는 page까지는 읽히고 그다음 page에서 EIO가 난다.
func TestFollowViewFileKeepsWhatItReadBeforeAnError(t *testing.T) {
	page := os.Getpagesize()
	backing, err := os.Create(filepath.Join(t.TempDir(), "page"))
	if err != nil {
		t.Fatal(err)
	}
	defer backing.Close()
	want := strings.Repeat("x", page-5) + "last\n"
	if _, err := backing.WriteString(want); err != nil {
		t.Fatal(err)
	}
	memory, err := syscall.Mmap(int(backing.Fd()), 0, 2*page, syscall.PROT_READ, syscall.MAP_PRIVATE)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Munmap(memory)
	file, err := os.Open("/proc/self/mem")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var got string
	var failure error
	start := int64(uintptr(unsafe.Pointer(&memory[0])))
	followViewFile(ctx, "/proc/self/mem", file, start+8, func(event viewFollowEvent) bool {
		got += event.reset + string(event.data)
		failure = event.err
		return event.err == nil
	})
	if got != want[8:] || !errors.Is(failure, syscall.EIO) {
		t.Fatalf("followed %d bytes, want %d, error %v", len(got), len(want)-8, failure)
	}
}
