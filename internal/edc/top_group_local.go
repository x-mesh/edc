package edc

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

// topGroupLocalName은 --local 행의 호스트 이름이다.
const topGroupLocalName = "local"

// topGroupLocal은 --local 행을 위해 이 프로세스 안에 띄운 serve다. 표본기, hub, 핸들러는 top serve와 같은 코드라서
// client는 이 행을 다른 호스트와 똑같이 읽는다.
type topGroupLocal struct {
	target topGroupTarget
	hub    *topServeHub
	stop   func()
}

// startTopGroupLocal은 127.0.0.1의 빈 포트에만 열고 client와 같은 token을 쓴다. history면 표본기를 돌리지 않고 기록만 읽는다.
func startTopGroupLocal(ctx context.Context, token string, interval time.Duration, history bool, historyPaths []string, stderr io.Writer) (*topGroupLocal, error) {
	details, err := collectHostDetails()
	if err != nil {
		return nil, errors.New(T("observe.top.error.host", err))
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	hub := newTopServeHub()
	var db *sql.DB
	var store *topServeHistory
	if history {
		if db = openTopGroupLocalHistory(historyPaths, stderr); db != nil {
			store = &topServeHistory{db: db, name: details.Hostname}
		}
	}
	server := newTopServeServer(newTopServeHandler(token, hub, store))
	samplerCtx, stopSampler := context.WithCancel(ctx)
	samplerDone := make(chan struct{})
	if history {
		close(samplerDone)
	} else {
		processSampler.setCandidateLimit(topServeMaxTop)
		go func() {
			defer close(samplerDone)
			runTopServeSampler(samplerCtx, hub, details.Hostname, details, interval, nil)
		}()
	}
	go server.Serve(listener)
	local := &topGroupLocal{target: topGroupTarget{name: topGroupLocalName, endpoint: "http://" + listener.Addr().String()}, hub: hub}
	local.stop = func() {
		stopSampler()
		// stream 응답은 hub가 닫혀야 끝나므로 Shutdown보다 먼저 닫는다.
		hub.Close()
		shutdown, release := context.WithTimeout(context.Background(), topServeShutdownLimit)
		defer release()
		if err := server.Shutdown(shutdown); err != nil {
			server.Close()
		}
		<-samplerDone
		if !history {
			processSampler.setCandidateLimit(0)
		}
		if db != nil {
			db.Close()
		}
	}
	return local, nil
}

// waitReady는 첫 표본을 기다린다. --count 1이 첫 주기에 로컬 행을 not_ready로 쓰지 않게 한다.
func (local *topGroupLocal) waitReady(ctx context.Context, limit time.Duration) {
	deadline := time.NewTimer(limit)
	defer deadline.Stop()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for local.hub.Latest() == nil {
		select {
		case <-ctx.Done():
			return
		case <-deadline.C:
			return
		case <-tick.C:
		}
	}
}

// topGroupLocalHistoryPaths는 로컬 serve 기록을 찾는 순서다. serve install의 top.db가 먼저고, top serve -w의 기본 DB가 다음이다.
func topGroupLocalHistoryPaths() []string {
	var paths []string
	home, _ := os.UserHomeDir()
	install := topServeInstallHost{goos: runtime.GOOS}
	if install.setPaths(home) == nil && install.stateDir != "" {
		paths = append(paths, filepath.Join(install.stateDir, topServeInstallDB))
	}
	if path, err := defaultHistoryPath(); err == nil {
		paths = append(paths, path)
	}
	return paths
}

// openTopGroupLocalHistory는 있는 첫 DB를 연다. 열 수 없는 DB는 경고하고 다음 후보를 본다. 모두 없으면 로컬 행은 no_history다.
func openTopGroupLocalHistory(paths []string, stderr io.Writer) *sql.DB {
	for _, path := range paths {
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			continue
		}
		db, err := openHistoryDB(path, false)
		if err != nil {
			fmt.Fprintln(stderr, T("topgroup.error.local_history", path, err))
			continue
		}
		return db
	}
	return nil
}

// newTopGroupLocalToken은 --group 없이 --local만 쓸 때의 token이다. 다른 호스트가 없으므로 token 파일을 읽지 않는다.
func newTopGroupLocalToken() (string, error) {
	secret := make([]byte, topServeTokenBytes)
	if _, err := rand.Read(secret); err != nil {
		return "", err
	}
	return hex.EncodeToString(secret), nil
}
