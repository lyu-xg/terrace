package remote

import (
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/lyu-xg/terrace/internal/db"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/runner"
)

type Master struct {
	db      *db.Database
	address string
	cert    []byte
	server  *http.Server
	mu      sync.Mutex
	jobs    map[string]*job
	build   string
	seen    map[string]peer
	ttl     time.Duration
}

type offer struct {
	ID, Driver, Base, Branch, Subdir, Ref string
	Request                               model.TurnRequest
}

// Only a worker capability may leave the master, even on a misrouted offer.
func workerRequest(req model.TurnRequest) bool {
	return req.Role == "worker" && !req.SVP && !req.ScheduledBrief && !req.CanForwardAsk && len(req.Attachments) == 0
}

type job struct {
	offer
	owner, shadow string
	files         runner.Turn
	lease, spool  *os.File
	dispatch      func(context.Context, []byte) any
	// Master.mu protects claim and deadline. job.mu serializes spool and
	// finalization, never held during bulk network I/O or hub calls.
	claimed      bool
	until        time.Time
	mu           sync.Mutex
	done, synced bool
	seq          int64
}

// peer is what a runner last reported. Nothing here is persisted.
type peer struct {
	at      time.Time
	build   string
	drivers []string
}

// RunnerInfo is one paired runner as shown to an authorized operator.
type RunnerInfo struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Online  bool     `json:"online"`
	Seen    int64    `json:"seen,omitempty"`
	Build   string   `json:"build,omitempty"`
	Drivers []string `json:"drivers,omitempty"`
	Workers int      `json:"workers"`
}

type Status struct {
	Address    string              `json:"address"`
	Build      string              `json:"build"`
	Runner     string              `json:"runner"`
	RunnerName string              `json:"runner_name,omitempty"`
	Unsynced   bool                `json:"unsynced"`
	Runners    []RunnerInfo        `json:"runners"`
	Pending    []db.PendingPairing `json:"pending"`
}

// New prepares the listener. build identifies this binary so operators can
// match the runner build; it is shown to authorized operators only.
func New(store *db.Database, dir, address, build string) (*Master, error) {
	if !validAddress(address) {
		return nil, errors.New("runner listener requires a tailnet or loopback IP:port")
	}
	host, _, _ := net.SplitHostPort(address)
	dir = filepath.Join(dir, "runner-server")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	key, cert, err := identity(dir, net.ParseIP(host))
	if err != nil {
		return nil, err
	}
	m := &Master{db: store, address: address, cert: cert, ttl: leaseTime, build: build, jobs: map[string]*job{}, seen: map[string]peer{}}
	// RequireAnyClientCert checks proof of possession. ServeHTTP checks the
	// enrolled leaf fingerprint on every request, including reused connections.
	m.server = &http.Server{Addr: address, Handler: m, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 2 * time.Minute, WriteTimeout: 3 * time.Minute, IdleTimeout: time.Minute,
		TLSConfig: &tls.Config{Certificates: []tls.Certificate{key}, ClientAuth: tls.RequireAnyClientCert, MinVersion: tls.VersionTLS13}}
	return m, nil
}

func (m *Master) Serve() error                 { return m.server.ListenAndServeTLS("", "") }
func (m *Master) ServeOn(l net.Listener) error { return m.server.ServeTLS(l, "", "") }
func (m *Master) Close() error                 { return m.server.Close() }

func (m *Master) Status(thread string) (*Status, error) {
	names, err := m.db.Runners()
	if err != nil {
		return nil, err
	}
	workers, err := m.db.RunnerWorkerCounts()
	if err != nil {
		return nil, err
	}
	pending, err := m.db.PendingPairings()
	if err != nil {
		return nil, err
	}
	id, dirty, err := m.db.RunnerPlacement(thread)
	if err != nil {
		return nil, err
	}
	st := &Status{Address: m.address, Build: m.build, Runner: id, Unsynced: dirty, Runners: []RunnerInfo{}, Pending: pending}
	if dirty && names[id] == "" {
		// Revoked machines are absent from the list of eligible destinations.
		st.RunnerName, err = m.db.RunnerName(id)
		if err != nil {
			return nil, err
		}
	}
	m.mu.Lock()
	for k, name := range names {
		info := RunnerInfo{ID: k, Name: name, Workers: workers[k]}
		if p, ok := m.seen[k]; ok {
			info.Build, info.Drivers = p.build, p.drivers
			if !p.at.IsZero() {
				info.Online, info.Seen = time.Since(p.at) < m.ttl, p.at.Unix()
			}
		}
		st.Runners = append(st.Runners, info)
	}
	m.mu.Unlock()
	slices.SortFunc(st.Runners, func(a, b RunnerInfo) int { return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID)) })
	return st, nil
}

func (m *Master) Revoke(id string) error {
	if err := m.db.RevokeRunner(id); err != nil {
		return err
	}
	m.mu.Lock()
	delete(m.seen, id)
	var pending []*job
	for _, j := range m.jobs {
		if j.owner == id {
			pending = append(pending, j)
		}
	}
	m.mu.Unlock()
	for _, j := range pending {
		m.end(j, runner.Exit{Interrupted: true, Error: "runner revoked"})
	}
	return nil
}

const RootMarker = "__TERRACE_REMOTE_CHECKOUT__"
const WorkMarker = "__TERRACE_REMOTE_WORKDIR__"

func (m *Master) Start(ctx context.Context, shutdown <-chan struct{}, owner, id string, t model.Thread, files runner.Turn, req model.TurnRequest, dispatch func(context.Context, []byte) any) error {
	if t.WorkspaceMode != "worktree" || t.Role != "worker" || t.BranchName == t.BaseBranch || !component.MatchString(t.ID) || !component.MatchString(owner) || req.ThreadID != t.ID || !workerRequest(req) {
		return errors.New("remote runner requires a worktree worker without attachments")
	}
	if t.Driver != "claude" && t.Driver != "codex" {
		return errors.New("remote runner requires claude or codex")
	}
	sub, err := filepath.Rel(t.GitDir(), t.Workdir)
	if err != nil || !filepath.IsLocal(sub) {
		return errors.New("invalid worker subdirectory")
	}
	base, err := cleanHead(ctx, t.GitDir(), t.BranchName)
	if err != nil {
		return err
	}
	req.Workdir, req.CtxDir, req.HubSock = "", "", ""
	req.ExtraDirs, req.MCPBridgeCmd = nil, nil
	req.UnrestrictedMode = false
	j := &job{offer: offer{id, t.Driver, base, t.BranchName, sub, "refs/terrace/runners/" + owner + "/" + t.ID + "/" + id, req}, owner: owner, shadow: t.GitDir(), files: files, dispatch: dispatch}
	j.lease, err = files.OpenLease()
	if err != nil {
		return err
	}
	j.spool, err = os.OpenFile(files.SpoolPath(), os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		j.lease.Close()
		return err
	}
	if err = m.db.SetRunnerUnsynced(t.ID, owner, true); err != nil {
		j.spool.Close()
		j.lease.Close()
		return err
	}
	m.mu.Lock()
	j.until = time.Now().Add(m.ttl)
	m.jobs[id] = j
	m.mu.Unlock()
	go m.watch(j, shutdown)
	return nil
}

func (m *Master) watch(j *job, shutdown <-chan struct{}) {
	tick := time.NewTicker(min(time.Second, m.ttl/2))
	defer tick.Stop()
	for {
		select {
		case <-shutdown:
			m.end(j, runner.Exit{Interrupted: true, Error: "server shutdown"})
			return
		case <-tick.C:
			m.mu.Lock()
			live := m.jobs[j.ID] == j
			claimed := j.claimed
			expired := !time.Now().Before(j.until)
			m.mu.Unlock()
			if !live {
				return
			}
			if !claimed && j.files.StopReason() != "" {
				m.end(j, runner.Exit{Error: "turn stopped before launch"})
				return
			}
			if expired {
				m.end(j, runner.Exit{Interrupted: true, Error: "runner lease expired, branch not synced"})
				return
			}
		}
	}
}

func (j *job) append(r runner.Record) error {
	r.Seq = j.seq + 1
	if err := json.NewEncoder(j.spool).Encode(r); err != nil {
		return err
	}
	j.seq++
	return nil
}

func (m *Master) end(j *job, exit runner.Exit) {
	j.mu.Lock()
	defer j.mu.Unlock()
	m.finishLocked(j, exit)
}

func (m *Master) finishLocked(j *job, exit runner.Exit) {
	if j.done {
		return
	}
	j.done = true
	m.mu.Lock()
	delete(m.jobs, j.ID)
	m.mu.Unlock()
	if j.files.StopReason() != "" {
		exit.Interrupted = false
	}
	if j.seq == 0 {
		_ = j.append(runner.Record{Start: &runner.Start{PID: os.Getpid(), Version: "remote"}})
	}
	_ = j.append(runner.Record{Exit: &exit})
	_ = j.spool.Sync()
	_ = j.spool.Close()
	_ = j.lease.Close()
}

// A request body may have taken longer than the lease to arrive.
func (m *Master) live(j *job) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.jobs[j.ID] == j && time.Now().Before(j.until)
}

// Caller holds j.mu. Recheck placement immediately before a runner commit
// or a fast-forward, including when a lease outlives a placement change.
func (m *Master) assigned(j *job) bool {
	owner, pending, err := m.db.RunnerPlacement(j.Request.ThreadID)
	return err == nil && owner == j.owner && pending && !j.done && !j.synced && m.live(j) && j.files.StopReason() == ""
}

func (m *Master) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !validAddress(r.RemoteAddr) || r.TLS == nil || len(r.TLS.PeerCertificates) == 0 || time.Now().After(r.TLS.PeerCertificates[0].NotAfter) || time.Now().Before(r.TLS.PeerCertificates[0].NotBefore) {
		w.WriteHeader(403)
		return
	}
	cert := hash(r.TLS.PeerCertificates[0].Raw)
	if r.URL.Path == prefix+"pair" && r.Method == "POST" {
		var code string
		if json.NewDecoder(io.LimitReader(r.Body, 1024)).Decode(&code) != nil {
			w.WriteHeader(400)
			return
		}
		_, name, err := m.db.PairRunner(hash([]byte(code)), cert)
		if err != nil {
			w.WriteHeader(403)
			return
		}
		_ = json.NewEncoder(w).Encode(hello{Name: name, Build: m.build})
		return
	}
	owner, err := m.db.AuthenticateRunner(cert)
	if err != nil {
		w.WriteHeader(403)
		return
	}
	m.mu.Lock()
	now := time.Now()
	p := m.seen[owner]
	p.build, p.drivers = clip(r.Header.Get(buildHeader), 160), parseDrivers(r.Header.Get(driversHeader))
	if r.URL.Query().Get("probe") == "" {
		p.at = now
	}
	m.seen[owner] = p
	if r.URL.Path == prefix+"hello" && r.Method == "POST" {
		m.mu.Unlock()
		names, err := m.db.Runners()
		if err != nil {
			w.WriteHeader(500)
			return
		}
		_ = json.NewEncoder(w).Encode(hello{Name: names[owner], Build: m.build})
		return
	}
	if r.URL.Path == prefix+"claim" && r.Method == "POST" {
		var next *offer
		for _, j := range m.jobs {
			if j.owner == owner && !j.claimed && now.Before(j.until) && j.files.StopReason() == "" {
				j.claimed = true
				j.until = now.Add(m.ttl)
				next = &j.offer
				break
			}
		}
		m.mu.Unlock()
		_ = json.NewEncoder(w).Encode(next)
		return
	}
	path := strings.TrimPrefix(r.URL.Path, prefix)
	id, action, ok := strings.Cut(path, "/")
	j := m.jobs[id]
	if !ok || j == nil || j.owner != owner || !j.claimed || !now.Before(j.until) {
		m.mu.Unlock()
		w.WriteHeader(409)
		return
	}
	if action == "heartbeat" && r.Method == "POST" {
		reason := j.files.StopReason()
		if reason == "" {
			j.until = now.Add(m.ttl)
		}
		m.mu.Unlock()
		_ = json.NewEncoder(w).Encode(reason)
		return
	}
	m.mu.Unlock()
	if action == "seed" && r.Method == "GET" || action == "git/info/refs" && r.Method == "GET" || action == "git/git-receive-pack" && r.Method == "POST" {
		m.serveGit(w, r, j, action)
		return
	}
	if r.Method != "POST" {
		w.WriteHeader(405)
		return
	}
	switch action {
	case "lost":
		m.end(j, runner.Exit{Interrupted: true, Error: "runner lost contact with the supervisor"})
	case "mcp", "submit-check":
		line, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<20))
		var call struct{ Token string }
		if err != nil || json.Unmarshal(line, &call) != nil || call.Token != j.Request.MCPToken || call.Token == "" {
			w.WriteHeader(403)
			return
		}
		if !m.live(j) || j.files.StopReason() != "" {
			w.WriteHeader(409)
			return
		}
		if action == "submit-check" {
			// Only validate the assignment. Paths and Git operations stay local.
			j.mu.Lock()
			defer j.mu.Unlock()
			if !m.assigned(j) {
				w.WriteHeader(409)
			}
			return
		}
		_ = json.NewEncoder(w).Encode(j.dispatch(r.Context(), line))
	case "record":
		var rec runner.Record
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 20<<20)).Decode(&rec) != nil {
			w.WriteHeader(400)
			return
		}
		j.mu.Lock()
		defer j.mu.Unlock()
		if !m.live(j) || j.done || rec.Seq != j.seq+1 {
			w.WriteHeader(409)
			return
		}
		switch {
		case rec.Exit != nil:
			// Exit is withheld until the shadow checkout has caught up.
			if rec.Exit.Error == "" && !j.synced {
				rec.Exit.Error = "Remote branch not synced"
			}
			m.finishLocked(j, *rec.Exit)
			return
		case rec.Start != nil && j.seq == 0:
			rec = runner.Record{Start: &runner.Start{PID: os.Getpid(), Version: "remote"}}
		case rec.Event != nil && j.seq > 0:
			// Never interpret remote group identifiers as local process groups.
			if rec.Event.Type == "agent_group" {
				rec.Event = &model.DriverEvent{Type: "remote_agent_group"}
			}
			rec = runner.Record{Event: rec.Event}
		default:
			w.WriteHeader(400)
			return
		}
		if err := j.append(rec); err != nil {
			w.WriteHeader(500)
			m.finishLocked(j, runner.Exit{Error: "Remote spool write failed"})
		}
	default:
		w.WriteHeader(404)
	}
}

func (m *Master) Placed(thread string) (bool, error) {
	id, _, err := m.db.RunnerPlacement(thread)
	return id != "", err
}
