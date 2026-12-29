package edc

import (
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	topServeMaxSubscribers = 64
	topServeWriteDeadline  = 10 * time.Second
	topServeShutdownLimit  = 3 * time.Second
)

// topServeFrame은 sampler가 한 번 만든 결과다. process 순위는 요청의 top과 sort에 맞춰 자르므로 둘 다 들고 있다.
type topServeFrame struct {
	sample topServeSample
	cpu    []topProcessSample
	mem    []topProcessSample
}

// render는 요청이 고른 순위로 process 목록을 붙인 사본을 돌려준다. top이 0이면 목록은 빠진다.
func (frame *topServeFrame) render(top int, sortKey string) topServeSample {
	sample := frame.sample
	if top > 0 {
		ranked := frame.cpu
		if sortKey == "mem" {
			ranked = frame.mem
		}
		processes := append([]topProcessSample(nil), ranked[:min(top, len(ranked))]...)
		sample.Processes = &processes
	}
	return sample
}

// topServeSource는 handler가 보는 sampler의 쪽이다. 시험은 이것을 가짜로 바꾼다.
type topServeSource interface {
	Latest() *topServeFrame
	Subscribe() (frames <-chan *topServeFrame, unsubscribe func(), ok bool)
	Done() <-chan struct{}
}

type topServeHub struct {
	mutex  sync.RWMutex
	latest *topServeFrame
	subs   map[chan *topServeFrame]struct{}
	done   chan struct{}
	once   sync.Once
}

func newTopServeHub() *topServeHub {
	return &topServeHub{subs: map[chan *topServeFrame]struct{}{}, done: make(chan struct{})}
}

func (hub *topServeHub) Latest() *topServeFrame {
	hub.mutex.RLock()
	defer hub.mutex.RUnlock()
	return hub.latest
}

func (hub *topServeHub) Done() <-chan struct{} { return hub.done }

// Close는 열린 stream이 모두 끝나게 한다.
func (hub *topServeHub) Close() { hub.once.Do(func() { close(hub.done) }) }

func (hub *topServeHub) Subscribe() (<-chan *topServeFrame, func(), bool) {
	hub.mutex.Lock()
	defer hub.mutex.Unlock()
	if len(hub.subs) >= topServeMaxSubscribers {
		return nil, nil, false
	}
	frames := make(chan *topServeFrame, 1)
	hub.subs[frames] = struct{}{}
	return frames, func() {
		hub.mutex.Lock()
		delete(hub.subs, frames)
		hub.mutex.Unlock()
	}, true
}

// Publish는 읽지 않는 구독자를 기다리지 않는다. 대기 중인 값이 있으면 새 값으로 바꾼다.
// 보내는 쪽은 sampler 하나이므로 비운 뒤의 send는 자리가 있다.
func (hub *topServeHub) Publish(frame *topServeFrame) {
	hub.mutex.Lock()
	defer hub.mutex.Unlock()
	hub.latest = frame
	for frames := range hub.subs {
		select {
		case frames <- frame:
		default:
			select {
			case <-frames:
			default:
			}
			select {
			case frames <- frame:
			default:
			}
		}
	}
}

type topServeFlags struct {
	listen, tokenFile, name, tlsCert, tlsKey, write, retain string
	interval, recordInterval                                time.Duration
	recordTop                                               int
}

const (
	topServeRecordInterval = 10 * time.Second
	topServeRecordTop      = 20
	topServeRetain         = "7d"
	// topServeRotate마다 run을 새로 연다. 보존 정리는 실행을 통째로 지우므로 끝나지 않는 run 하나로는 지울 것이 없다.
	topServeRotate = 24 * time.Hour
)

// topServeRecordEvery는 기록 간격을 정한다. 기본값은 sampling 간격보다 짧아지지 않고, 직접 준 값이 더 짧으면 받지 않는다.
func topServeRecordEvery(sampling, record time.Duration, explicit bool) (time.Duration, bool) {
	if record >= sampling {
		return record, true
	}
	return sampling, !explicit
}

// topServeRecordSlack은 기록 간격이 찼는지 볼 때 봐주는 ticker의 흔들림이다. 이보다 크게 봐주면 sampling 간격의 배수가 아닌
// 기록 간격에서 한 tick 일찍 기록한다.
func topServeRecordSlack(sampling time.Duration) time.Duration {
	return min(sampling/10, 100*time.Millisecond)
}

// topServeRecording은 serve가 쓰는 기록이다. sample은 interval마다 하나만 남기고 process는 순위 위쪽만 남긴다.
type topServeRecording struct {
	path, version   string
	details         hostDetails
	interval, slack time.Duration
	retain, rotate  time.Duration
	top             int
	recorder        *topRecorder
	opened          time.Time
	last            resourceSnapshot
	hasLast         bool
}

func (recording *topServeRecording) openRun(now time.Time) error {
	recorder, err := newTriggeredTopRecorder(recording.path, recording.version, recording.details, recording.interval, "", "", false, "", nil,
		historyRunOrigin{source: historySourceServe, processLimit: &recording.top})
	if err != nil {
		return err
	}
	recording.recorder, recording.opened = recorder, now
	return nil
}

// prune은 serve가 연 run 중 보존 기간이 지난 것만 지운다. 같은 DB에 있는 edc top의 run은 건드리지 않는다.
// 기록하는 연결로 지운다. 다른 연결로 지우면 그동안 기록이 busy_timeout을 넘겨 실패할 수 있고, 같은 연결이면 queue에서 기다린다.
func (recording *topServeRecording) prune(now time.Time) error {
	db := recording.recorder.db
	options := historyPruneOptions{olderThan: historyRetentionAge(recording.retain, recording.interval), command: "top", source: historySourceServe}
	plan, err := planHistoryPrune(db, options, now)
	if err != nil {
		return err
	}
	// 시계가 뒤로 가서 방금 연 run이 오래돼 보여도 기록 중인 run은 지우지 않는다.
	runs := slices.DeleteFunc(plan.runs, func(id string) bool { return id == recording.recorder.runID })
	if len(runs) == 0 {
		return nil
	}
	_, err = deleteEligibleHistoryRuns(db, options, runs, now)
	return err
}

// observe는 표본 하나를 받아 기록 간격이 찼을 때만 남긴다. rate는 마지막으로 남긴 표본부터 구하므로 host 값은 그 구간의 평균이다.
// process 값은 processSampler가 잰 짧은 구간 그대로다.
func (recording *topServeRecording) observe(current resourceSnapshot) error {
	if !recording.hasLast {
		recording.last, recording.hasLast = current, true
		return nil
	}
	if current.TakenAt.Sub(recording.last.TakenAt) < recording.interval-recording.slack {
		return nil
	}
	if current.TakenAt.Sub(recording.opened) >= recording.rotate {
		if err := recording.recorder.Close("finished"); err != nil {
			return err
		}
		if err := recording.openRun(current.TakenAt); err != nil {
			return err
		}
		// 지우지 못해도 기록은 계속한다. 다음 run을 열 때 다시 지운다.
		if err := recording.prune(current.TakenAt); err != nil {
			fmt.Fprintln(os.Stderr, T("history.error.retain", err))
		}
		recording.recorder.addStepIndex()
	}
	kept := current
	if recording.top == 0 {
		kept.Processes, kept.ProcessesValid = nil, false
	} else {
		kept.Processes = topProcessCandidatesUpTo(current.Processes, recording.top)
	}
	err := recording.recorder.Record(newHistoryTopSample(recording.details, recording.last, kept, calculateRate(recording.last, current), ""))
	recording.last = current
	return err
}

func newTopServeFlagSet() (*flag.FlagSet, *topServeFlags) {
	set := newFlagSet("top serve")
	set.SetOutput(os.Stderr)
	options := &topServeFlags{}
	set.StringVar(&options.listen, "listen", fmt.Sprintf(":%d", topServeDefaultPort), T("topserve.option.listen"))
	set.StringVar(&options.tokenFile, "token-file", topServeTokenPath(), T("topserve.option.token_file"))
	set.StringVar(&options.name, "name", "", T("topserve.option.name"))
	durationFlagVar(set, &options.interval, "interval", time.Second, T("command.top.option.interval"))
	set.StringVar(&options.tlsCert, "tls-cert", "", T("topserve.option.tls_cert"))
	set.StringVar(&options.tlsKey, "tls-key", "", T("topserve.option.tls_key"))
	set.StringVar(&options.write, "write", "", T("command.top.option.write"))
	set.StringVar(&options.write, "w", "", T("command.top.option.write"))
	durationFlagVar(set, &options.recordInterval, "record-interval", topServeRecordInterval, T("topserve.option.record_interval"))
	set.IntVar(&options.recordTop, "record-top", topServeRecordTop, T("topserve.option.record_top"))
	set.StringVar(&options.retain, "retain", topServeRetain, T("topserve.option.retain"))
	return set, options
}

func topServeTLSConfig(certFile, keyFile string) (*tls.Config, error) {
	certificate, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, err
	}
	return &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12}, nil
}

func newTopServeServer(handler http.Handler) *http.Server {
	return &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
}

// topServeSettings는 serve 옵션을 검사한 결과다. install도 같은 검사를 거쳐, 등록한 service가 옵션 오류로 시작하자마자 끝나지 않게 한다.
type topServeSettings struct {
	given          map[string]bool
	recordInterval time.Duration
	retain         time.Duration
}

func checkTopServeOptions(set *flag.FlagSet, options *topServeFlags, writePath string) (topServeSettings, bool) {
	settings := topServeSettings{given: map[string]bool{}}
	set.Visit(func(option *flag.Flag) { settings.given[option.Name] = true })
	given := settings.given
	if options.interval < topMinInterval {
		fmt.Fprintln(os.Stderr, T("observe.top.interval_minimum", topMinInterval))
		return settings, false
	}
	if (options.tlsCert == "") != (options.tlsKey == "") {
		fmt.Fprintln(os.Stderr, T("topserve.error.tls_pair"))
		return settings, false
	}
	if (given["write"] || given["w"]) && (writePath == "" || writePath == "-") {
		fmt.Fprintln(os.Stderr, T("history.error.path"))
		return settings, false
	}
	for _, name := range []string{"record-interval", "record-top", "retain"} {
		if given[name] && writePath == "" {
			fmt.Fprintln(os.Stderr, T("topserve.error.needs_write", "--"+name))
			return settings, false
		}
	}
	recordInterval, ok := topServeRecordEvery(options.interval, options.recordInterval, given["record-interval"])
	if !ok {
		fmt.Fprintln(os.Stderr, T("topserve.error.record_interval"))
		return settings, false
	}
	if options.recordTop < 0 || options.recordTop > topServeMaxTop {
		fmt.Fprintln(os.Stderr, T("topserve.error.record_top", topServeMaxTop))
		return settings, false
	}
	retain, err := parseLogAge(options.retain)
	if err != nil {
		fmt.Fprintln(os.Stderr, T("observe.top.retain_invalid"))
		return settings, false
	}
	settings.recordInterval, settings.retain = recordInterval, retain
	return settings, true
}

func runTopServe(args []string, version string) int {
	if len(args) > 0 && (args[0] == "install" || args[0] == "uninstall") {
		host, err := newTopServeInstallHost()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if args[0] == "install" {
			return runTopServeInstall(args[1:], host)
		}
		return runTopServeUninstall(args[1:], host)
	}
	set, options := newTopServeFlagSet()
	args, defaultWrite := normalizeTopWriteArgs(args, set)
	if err := set.Parse(args); err != nil {
		return 2
	}
	if set.NArg() != 0 {
		fmt.Fprintln(os.Stderr, T("topserve.usage"))
		return 2
	}
	writePath := options.write
	if defaultWrite {
		path, err := defaultHistoryPath()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		writePath = path
	}
	settings, ok := checkTopServeOptions(set, options, writePath)
	if !ok {
		return 2
	}
	recordInterval, retain := settings.recordInterval, settings.retain
	token, err := readTopServeToken(options.tokenFile)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		fmt.Fprintln(os.Stderr, T("topserve.error.token_hint", options.tokenFile))
		return 2
	}
	var tlsConfig *tls.Config
	if options.tlsCert != "" {
		if tlsConfig, err = topServeTLSConfig(options.tlsCert, options.tlsKey); err != nil {
			fmt.Fprintln(os.Stderr, T("topserve.error.cert", err))
			return 2
		}
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	listener, err := net.Listen("tcp", options.listen)
	if err != nil {
		fmt.Fprintln(os.Stderr, T("topserve.error.listen", err))
		return 1
	}
	defer listener.Close()
	details, err := collectHostDetails()
	if err != nil {
		fmt.Fprintln(os.Stderr, T("observe.top.error.host", err))
		return 1
	}
	name := options.name
	if name == "" {
		name = details.Hostname
	}
	var recording *topServeRecording
	if writePath != "" {
		if defaultWrite {
			if err := os.MkdirAll(filepath.Dir(writePath), 0o700); err != nil {
				fmt.Fprintln(os.Stderr, T("history.error.write", err))
				return 1
			}
		}
		recording = &topServeRecording{path: writePath, version: version, details: details, interval: recordInterval, slack: topServeRecordSlack(options.interval),
			retain: retain, rotate: min(topServeRotate, retain), top: options.recordTop}
		now := time.Now()
		if err := recording.openRun(now); err != nil {
			fmt.Fprintln(os.Stderr, T("history.error.write", err))
			return 1
		}
		if err := recording.prune(now); err != nil {
			fmt.Fprintln(os.Stderr, T("history.error.retain", err))
			recording.recorder.Close("error")
			return 1
		}
		recording.recorder.addStepIndex()
	}
	served := net.Listener(listener)
	if tlsConfig != nil {
		served = tls.NewListener(listener, tlsConfig)
	}
	fmt.Fprintln(os.Stderr, T("topserve.listening", listener.Addr()))
	if tlsConfig == nil {
		fmt.Fprintln(os.Stderr, T("topserve.plaintext"))
	}

	hub := newTopServeHub()
	var history *topServeHistory
	if recording != nil {
		db, err := openHistoryDB(writePath, false)
		if err != nil {
			fmt.Fprintln(os.Stderr, T("history.error.write", err))
			recording.recorder.Close("error")
			return 1
		}
		defer db.Close()
		history = &topServeHistory{db: db, name: name}
	}
	server := newTopServeServer(newTopServeHandler(token, hub, history))
	processSampler.setCandidateLimit(topServeMaxTop)
	defer processSampler.setCandidateLimit(0)

	samplerCtx, stopSampler := context.WithCancel(ctx)
	samplerDone := make(chan error, 1)
	go func() { samplerDone <- runTopServeSampler(samplerCtx, hub, name, details, options.interval, recording) }()
	serveDone := make(chan error, 1)
	go func() { serveDone <- server.Serve(served) }()

	code := 0
	select {
	case <-ctx.Done():
	case err := <-samplerDone:
		samplerDone <- err
		if err != nil {
			code = 1
		}
	case err := <-serveDone:
		if !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintln(os.Stderr, T("topserve.error.serve", err))
			code = 1
		}
	}
	stopSampler()
	hub.Close()
	shutdown, release := context.WithTimeout(context.Background(), topServeShutdownLimit)
	defer release()
	if err := server.Shutdown(shutdown); err != nil {
		server.Close()
	}
	if err := <-samplerDone; err != nil {
		code = 1
	}
	if recording != nil {
		status := "finished"
		if code != 0 {
			status = "error"
		}
		if err := recording.recorder.Close(status); err != nil {
			fmt.Fprintln(os.Stderr, T("history.error.write", err))
			code = 1
		}
	}
	return code
}

// runTopServeSampler는 streamTop과 같은 순서로 표본을 만든다. 수집 오류는 같은 문구를 한 번만 알리고 계속한다.
func runTopServeSampler(ctx context.Context, hub *topServeHub, name string, details hostDetails, interval time.Duration, recording *topServeRecording) error {
	lastError := ""
	report := func(err error) {
		if message := err.Error(); message != lastError {
			lastError = message
			fmt.Fprintln(os.Stderr, T("observe.top.error.resource", err))
		}
	}
	var previous resourceSnapshot
	havePrevious := false
	collect := func() (resourceSnapshot, bool) {
		current, err := collectResourceSnapshot()
		if err != nil {
			report(err)
			return current, false
		}
		lastError = ""
		return current, true
	}
	previous, havePrevious = collect()
	var diskSpace atomic.Pointer[topDiskSpace]
	go watchTopDiskSpace(ctx, &diskSpace, newTopDiskSpaceReader(duHostMounts, duStatfs, topDiskSpaceReadLimit).read, topDiskSpaceInterval)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		// run을 새로 열면 recorder가 바뀌므로 매번 다시 읽는다.
		var failed <-chan struct{}
		if recording != nil {
			failed = recording.recorder.failed
		}
		select {
		case <-failed:
			return recording.recorder.Err()
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			current, ok := collect()
			if !ok {
				continue
			}
			if !havePrevious {
				previous, havePrevious = current, true
				continue
			}
			rate := calculateRate(previous, current)
			current.Processes, current.ProcessTotal, current.ProcessesValid, current.ProcessesAt = processSampler.refreshNowAt()
			frame := &topServeFrame{sample: topServeSample{SchemaVersion: topServeSchemaVersion, Name: name,
				DiskSpace: topServeDiskSpace(diskSpace.Load(), current.TakenAt), topSample: newTopSample(details, current.TakenAt, rate)}}
			if current.ProcessesValid {
				frame.cpu = topServeRanked(current.Processes, topViewCPU)
				frame.mem = topServeRanked(current.Processes, topViewMemory)
			}
			hub.Publish(frame)
			if recording != nil {
				if err := recording.observe(current); err != nil {
					return err
				}
			}
			previous = current
		}
	}
}

func topServeRanked(processes []topProcess, rank topView) []topProcessSample {
	ranked := topRankedProcesses(processes, rank)
	return *newTopProcessSamples(ranked[:min(topServeMaxTop, len(ranked))])
}

type topServeQuery struct {
	top     int
	sortKey string
}

func parseTopServeQuery(raw string) (topServeQuery, bool) {
	query := topServeQuery{sortKey: "cpu"}
	values, err := url.ParseQuery(raw)
	if err != nil {
		return query, false
	}
	for key, list := range values {
		if len(list) != 1 {
			return query, false
		}
		switch key {
		case "top":
			top, err := strconv.Atoi(list[0])
			if err != nil || top < 0 || top > topServeMaxTop {
				return query, false
			}
			query.top = top
		case "sort":
			if list[0] != "cpu" && list[0] != "mem" {
				return query, false
			}
			query.sortKey = list[0]
		default:
			return query, false
		}
	}
	return query, true
}

// newTopServeHandler는 검사를 인증, 메서드, 경로 순으로 한다. 인증 전에는 어떤 경로가 있는지도 알리지 않는다.
// newTopServeHandler는 history가 nil이면 /v1/history를 404로 둔다. serve가 -w 없이 돌면 읽을 기록이 없다.
func newTopServeHandler(token string, source topServeSource, history *topServeHistory) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !topServeAuthorized(r.Header.Get("Authorization"), token) {
			w.Header().Set("WWW-Authenticate", "Bearer")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if r.URL.Path == topServeHistoryPath && history != nil {
			serveTopHistory(w, r, history)
			return
		}
		if r.URL.Path != topServeSamplePath && r.URL.Path != topServeStreamPath {
			http.NotFound(w, r)
			return
		}
		query, ok := parseTopServeQuery(r.URL.RawQuery)
		if !ok {
			http.Error(w, "bad query", http.StatusBadRequest)
			return
		}
		if r.URL.Path == topServeSamplePath {
			serveTopSample(w, source, query)
			return
		}
		serveTopStream(w, r, source, query)
	})
}

func serveTopSample(w http.ResponseWriter, source topServeSource, query topServeQuery) {
	frame := source.Latest()
	if frame == nil {
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	data, err := json.Marshal(frame.render(query.top, query.sortKey))
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(append(data, '\n'))
}

func serveTopStream(w http.ResponseWriter, r *http.Request, source topServeSource, query topServeQuery) {
	frames, unsubscribe, ok := source.Subscribe()
	if !ok {
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	defer unsubscribe()
	controller := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	// 헤더를 먼저 내보내야 client가 연결이 열린 것을 안다.
	if err := controller.SetWriteDeadline(time.Now().Add(topServeWriteDeadline)); err != nil {
		return
	}
	if err := controller.Flush(); err != nil {
		return
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case <-source.Done():
			return
		case frame := <-frames:
			data, err := json.Marshal(frame.render(query.top, query.sortKey))
			if err != nil {
				return
			}
			if err := controller.SetWriteDeadline(time.Now().Add(topServeWriteDeadline)); err != nil {
				return
			}
			if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", topServeEvent, data); err != nil {
				return
			}
			if err := controller.Flush(); err != nil {
				return
			}
		}
	}
}

const (
	topServeHistoryPath    = "/v1/history"
	topServeHistoryDefault = 360
	topServeHistoryMax     = 2000
	topServeHistorySpan    = time.Hour
	topServeHistoryTimeout = 10 * time.Second
	// topServeHistoryStepMin은 step의 하한이다. --group도 같은 값으로 미리 막으므로, step 요청의 400은 step을 모르는 이전 판이라는 뜻이다.
	topServeHistoryStepMin = time.Second
)

// topServeHistoryStepRows는 step page 하나가 읽는 행의 상한이다. 넘으면 다음 구간 경계에서 page를 끝내고 next를 준다.
// 1초 기록 7일(60만 행)을 한 page로 읽으면 topServeHistoryTimeout에 가까워진다. 시험이 줄인다.
var topServeHistoryStepRows = 100000

// topServeHistory는 serve가 -w로 쓴 DB를 읽기 전용 연결로 연다. WAL이라 읽는 동안에도 기록은 기다리지 않는다.
type topServeHistory struct {
	db   *sql.DB
	name string
}

type topServeHistorySample struct {
	topSample
	WindowS float64 `json:"window_s"`
}

type topServeHistoryReply struct {
	SchemaVersion int                     `json:"schema_version"`
	Name          string                  `json:"name"`
	From          time.Time               `json:"from"`
	To            time.Time               `json:"to"`
	Samples       []topServeHistorySample `json:"samples"`
	// StepS와 Buckets는 step을 줬을 때만 있다. 그때 limit은 구간 수를 센다.
	StepS   float64                 `json:"step_s,omitempty"`
	Buckets []topServeHistoryBucket `json:"buckets,omitempty"`
	// Next는 limit에서 끊겼을 때 다음 요청에 from으로 줄 시각이다.
	Next *time.Time `json:"next,omitempty"`
}

// topServeHistoryBucket은 UTC 기준 step 배수에서 시작하는 구간 하나다. 첫 구간과 마지막 구간은 from과 to에서 잘려 표본이 적을 수 있다.
type topServeHistoryBucket struct {
	Start  time.Time            `json:"start"`
	Count  int                  `json:"count"`
	CPU    topServeHistoryRange `json:"cpu_pct"`
	Memory topServeHistoryRange `json:"memory_pct"`
	Load   topServeHistoryRange `json:"load1"`
	Disk   topServeHistoryRange `json:"disk_bytes_per_s"`
	Net    topServeHistoryRange `json:"net_bytes_per_s"`
}

type topServeHistoryRange struct {
	Avg float64 `json:"avg"`
	Max float64 `json:"max"`
}

type topServeHistoryQuery struct {
	from, to time.Time
	limit    int
	step     time.Duration
}

func parseTopServeHistoryQuery(raw string, now time.Time) (topServeHistoryQuery, bool) {
	query := topServeHistoryQuery{to: now, limit: topServeHistoryDefault}
	values, err := url.ParseQuery(raw)
	if err != nil {
		return query, false
	}
	fromGiven := false
	for key, list := range values {
		if len(list) != 1 {
			return query, false
		}
		switch key {
		case "from", "to":
			at, err := time.Parse(time.RFC3339Nano, list[0])
			if err != nil {
				return query, false
			}
			if key == "from" {
				query.from, fromGiven = at, true
			} else {
				query.to = at
			}
		case "limit":
			limit, err := strconv.Atoi(list[0])
			if err != nil || limit < 1 || limit > topServeHistoryMax {
				return query, false
			}
			query.limit = limit
		case "step":
			step, err := time.ParseDuration(list[0])
			if err != nil || step < topServeHistoryStepMin {
				return query, false
			}
			query.step = step
		default:
			return query, false
		}
	}
	if !fromGiven {
		query.from = query.to.Add(-topServeHistorySpan)
	}
	return query, query.from.Before(query.to)
}

// read는 serve가 연 run의 sample만 시간순으로 읽는다. 같은 DB에 있는 edc top -w의 run은 간격과 process 범위가 달라 섞지 않는다.
// 페이지는 시각 단위로 끊는다. 다음 페이지는 next 시각부터 포함해 읽으므로, 같은 시각의 sample이 두 페이지에 나뉘면 앞 페이지의
// 것이 다시 나오고, 그 묶음이 limit보다 크면 next가 나아가지 않는다.
func (history *topServeHistory) read(ctx context.Context, query topServeHistoryQuery) (topServeHistoryReply, error) {
	reply := topServeHistoryReply{SchemaVersion: topServeSchemaVersion, Name: history.name, From: query.from.UTC(), To: query.to.UTC(), Samples: []topServeHistorySample{}}
	if query.step > 0 {
		return history.buckets(ctx, query, reply)
	}
	rows, err := history.rows(ctx, "s.time_ns >= ? AND s.time_ns < ?", []any{query.from.UnixNano(), query.to.UnixNano()}, query.limit+1)
	if err != nil {
		return reply, err
	}
	if len(rows) > query.limit {
		boundary := rows[query.limit].at
		kept := rows[:query.limit]
		for len(kept) > 0 && kept[len(kept)-1].at == boundary {
			kept = kept[:len(kept)-1]
		}
		if len(kept) == 0 {
			// 한 시각의 sample만으로 limit을 넘었다. 그 시각을 통째로 돌려주고 다음 시각부터 이어 간다.
			if kept, err = history.rows(ctx, "s.time_ns = ?", []any{boundary}, -1); err != nil {
				return reply, err
			}
			after, err := history.rows(ctx, "s.time_ns > ? AND s.time_ns < ?", []any{boundary, query.to.UnixNano()}, 1)
			if err != nil {
				return reply, err
			}
			boundary = 0
			if len(after) > 0 {
				boundary = after[0].at
			}
		}
		rows = kept
		if boundary != 0 {
			next := time.Unix(0, boundary).UTC()
			reply.Next = &next
		}
	}
	for _, row := range rows {
		reply.Samples = append(reply.Samples, row.sample)
	}
	return reply, nil
}

type topServeHistoryRow struct {
	at     int64
	sample topServeHistorySample
}

// topServeStepMetrics는 step 조회가 읽는 지표다. buckets가 이 순서로 scan하고, top_time_metrics index가 이 column을 담는다.
var topServeStepMetrics = []string{"cpu_user_pct", "cpu_system_pct", "memory_pct", "load1",
	"disk_read_bytes_per_s", "disk_write_bytes_per_s", "net_in_bytes_per_s", "net_out_bytes_per_s"}

// topServeStepQuery는 지표를 column에서 읽는다. 재지 못한 지표는 column이 NULL이지만 /v1/history의 sample에는 payload의 값이
// 나가므로, 그때만 payload를 읽어 두 응답을 맞춘다. s.payload를 직접 쓰면 SQLite가 top_time_metrics를 고르지 않아 하위 조회로 읽는다.
func topServeStepQuery() string {
	values := make([]string, 0, len(topServeStepMetrics))
	for _, name := range topServeStepMetrics {
		values = append(values, "COALESCE(s."+name+", (SELECT json_extract(p.payload, '$."+name+"') FROM top_samples p WHERE p.id = s.id))")
	}
	return "SELECT s.time_ns, " + strings.Join(values, ", ") + ` FROM top_samples s JOIN runs r ON r.id = s.run_id
		WHERE s.time_ns >= ? AND s.time_ns < ? AND json_extract(r.payload, '$.source') = ? ORDER BY s.time_ns`
}

// buckets는 구간을 시각순으로 읽어 step마다 묶는다. limit+1번째 구간의 첫 표본에서, 또는 행 상한을 넘은 뒤의 첫 구간 경계에서 멈춘다.
func (history *topServeHistory) buckets(ctx context.Context, query topServeHistoryQuery, reply topServeHistoryReply) (topServeHistoryReply, error) {
	reply.StepS = query.step.Seconds()
	reply.Buckets = []topServeHistoryBucket{}
	step := query.step.Nanoseconds()
	var summary topGroupHistorySummary
	current := int64(-1)
	flush := func() {
		if summary.samples == 0 {
			return
		}
		reply.Buckets = append(reply.Buckets, topServeHistoryBucket{Start: time.Unix(0, current).UTC(), Count: summary.samples,
			CPU: summary.cpu.span(), Memory: summary.memory.span(), Load: summary.load.span(), Disk: summary.disk.span(), Net: summary.net.span()})
		summary = topGroupHistorySummary{}
	}
	result, err := history.db.QueryContext(ctx, topServeStepQuery(), query.from.UnixNano(), query.to.UnixNano(), historySourceServe)
	if err != nil {
		return reply, err
	}
	defer result.Close()
	rows := 0
	for result.Next() {
		rows++
		var at int64
		var metrics [8]*float64
		if err := result.Scan(&at, &metrics[0], &metrics[1], &metrics[2], &metrics[3], &metrics[4], &metrics[5], &metrics[6], &metrics[7]); err != nil {
			return reply, err
		}
		// time_ns는 1970년 이후라 양수이므로 정수 나눗셈이 내림이다.
		start := at / step * step
		if start != current {
			flush()
			// 구간 하나는 나누지 않으므로, 상한은 구간이 하나 이상 찬 뒤의 경계에서만 본다.
			if len(reply.Buckets) == query.limit || (rows >= topServeHistoryStepRows && len(reply.Buckets) > 0) {
				next := time.Unix(0, start).UTC()
				reply.Next = &next
				return reply, nil
			}
			current = start
		}
		summary.add(topGroupMetrics{CPUUser: metrics[0], CPUSystem: metrics[1], Memory: metrics[2], Load: metrics[3],
			DiskRead: metrics[4], DiskWrite: metrics[5], NetIn: metrics[6], NetOut: metrics[7]})
	}
	if err := result.Err(); err != nil {
		return reply, err
	}
	flush()
	return reply, nil
}

// rows는 조건에 맞는 serve sample을 시간순으로 limit개까지 읽는다. limit이 음수면 모두 읽는다.
func (history *topServeHistory) rows(ctx context.Context, condition string, values []any, limit int) ([]topServeHistoryRow, error) {
	var rows []topServeHistoryRow
	err := history.each(ctx, condition, values, limit, func(row topServeHistoryRow) error {
		rows = append(rows, row)
		return nil
	})
	return rows, err
}

// each는 rows와 같은 행을 차례로 visit에 넘긴다. visit이 오류를 돌려주면 거기서 멈추고 그 오류를 돌려준다.
func (history *topServeHistory) each(ctx context.Context, condition string, values []any, limit int, visit func(topServeHistoryRow) error) error {
	result, err := history.db.QueryContext(ctx, `SELECT s.time_ns, s.payload FROM top_samples s JOIN runs r ON r.id = s.run_id
		WHERE `+condition+` AND json_extract(r.payload, '$.source') = ? ORDER BY s.time_ns, s.id LIMIT ?`,
		append(values, historySourceServe, limit)...)
	if err != nil {
		return err
	}
	defer result.Close()
	for result.Next() {
		var row topServeHistoryRow
		var payload string
		if err := result.Scan(&row.at, &payload); err != nil {
			return err
		}
		var sample historyTopSample
		if err := json.Unmarshal([]byte(payload), &sample); err != nil {
			return err
		}
		sample.Processes, sample.ProcessTotal = nil, nil
		row.sample = topServeHistorySample{topSample: sample.topSample, WindowS: sample.WindowS}
		if err := visit(row); err != nil {
			return err
		}
	}
	return result.Err()
}

func serveTopHistory(w http.ResponseWriter, r *http.Request, history *topServeHistory) {
	query, ok := parseTopServeHistoryQuery(r.URL.RawQuery, time.Now())
	if !ok {
		http.Error(w, "bad query", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), topServeHistoryTimeout)
	defer cancel()
	reply, err := history.read(ctx, query)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	data, err := json.Marshal(reply)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	// 서버에는 stream 때문에 WriteTimeout이 없어서, 응답을 읽지 않는 client가 연결을 붙잡지 않게 여기서 끊는다.
	http.NewResponseController(w).SetWriteDeadline(time.Now().Add(topServeWriteDeadline))
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(append(data, '\n'))
}
