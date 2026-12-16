package edc

import (
	"crypto/sha256"
	"crypto/subtle"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const (
	topServeSchemaVersion = 1
	topServeDefaultPort   = 9797
	topServeSamplePath    = "/v1/sample"
	topServeStreamPath    = "/v1/stream"
	topServeEvent         = "sample"
	topServeMaxTop        = 100
	topServeBodyLimit     = 1 << 20
	topServeTokenMaxRead  = 4096
	topServeTokenMinLen   = 16
)

// topServeSample은 /v1/sample 응답과 SSE 이벤트 본문이다. topSample 필드는 같은 JSON 객체의 최상위에 놓인다.
type topServeSample struct {
	SchemaVersion int    `json:"schema_version"`
	Name          string `json:"name"`
	// DiskSpace는 serve가 topDiskSpaceInterval마다 읽은 값이다. 아직 읽지 못했거나 오래된 값이면 빠진다.
	DiskSpace *topDiskSpace `json:"disk_space,omitempty"`
	topSample
}

func topServeTokenPath() string {
	return filepath.Join(filepath.Dir(configPath()), "top-serve.token")
}

func readTopServeToken(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", fmt.Errorf("token file %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("token file %s is not a regular file", path)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("token file %s must not be accessible by group or other, run chmod 600", path)
	}
	file, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("token file %s: %w", path, err)
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, topServeTokenMaxRead+1))
	if err != nil {
		return "", fmt.Errorf("token file %s: %w", path, err)
	}
	if len(data) > topServeTokenMaxRead {
		return "", fmt.Errorf("token file %s is larger than %d bytes", path, topServeTokenMaxRead)
	}
	token := strings.TrimSpace(string(data))
	if len(token) < topServeTokenMinLen {
		return "", fmt.Errorf("token file %s: the token needs at least %d bytes", path, topServeTokenMinLen)
	}
	for index := 0; index < len(token); index++ {
		if token[index] <= ' ' || token[index] == 0x7f {
			return "", fmt.Errorf("token file %s: the token must not hold whitespace or control bytes", path)
		}
	}
	return token, nil
}

// topServeAuthorized는 해시를 비교해 내용과 길이가 응답 시간으로 드러나지 않게 한다.
func topServeAuthorized(header, token string) bool {
	got := sha256.Sum256([]byte(header))
	want := sha256.Sum256([]byte("Bearer " + token))
	return subtle.ConstantTimeCompare(got[:], want[:]) == 1
}
