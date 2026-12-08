package edc

import (
	"context"
	"crypto/tls"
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
	"sync"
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

func runTopServe(args []string, version string) int {
	set, options := newTopServeFlagSet()
	args, defaultWrite := normalizeTopWriteArgs(args, set)
	if err := set.Parse(args); err != nil {
		return 2
	}
	if set.NArg() != 0 {
		fmt.Fprintln(os.Stderr, T("topserve.usage"))
		return 2
	}
	if options.interval < topMinInterval {
		fmt.Fprintln(os.Stderr, T("observe.top.interval_minimum", topMinInterval))
		return 2
	}
	if (options.tlsCert == "") != (options.tlsKey == "") {
		fmt.Fprintln(os.Stderr, T("topserve.error.tls_pair"))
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
	given := map[string]bool{}
	set.Visit(func(option *flag.Flag) { given[option.Name] = true })
	if (given["write"] || given["w"]) && (writePath == "" || writePath == "-") {
		fmt.Fprintln(os.Stderr, T("history.error.path"))
		return 2
	}
	for _, name := range []string{"record-interval", "record-top", "retain"} {
		if given[name] && writePath == "" {
			fmt.Fprintln(os.Stderr, T("topserve.error.needs_write", "--"+name))
			return 2
		}
	}
	recordInterval, ok := topServeRecordEvery(options.interval, options.recordInterval, given["record-interval"])
	if !ok {
		fmt.Fprintln(os.Stderr, T("topserve.error.record_interval"))
		return 2
	}
	if options.recordTop < 0 || options.recordTop > topServeMaxTop {
		fmt.Fprintln(os.Stderr, T("topserve.error.record_top", topServeMaxTop))
		return 2
	}
	retain, err := parseLogAge(options.retain)
	if err != nil {
		fmt.Fprintln(os.Stderr, T("observe.top.retain_invalid"))
		return 2
	}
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
	server := newTopServeServer(newTopServeHandler(token, hub))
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
			frame := &topServeFrame{sample: topServeSample{SchemaVersion: topServeSchemaVersion, Name: name, topSample: newTopSample(details, current.TakenAt, rate)}}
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
func newTopServeHandler(token string, source topServeSource) http.Handler {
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
