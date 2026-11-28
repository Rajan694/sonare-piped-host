// Package stack runs the Piped parts under proot and keeps them up: it starts them in order,
// waits until each answers, restarts any that die (with backoff) and stops whole process groups.
package stack

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/Rajan694/sonare-piped-host/hostd/internal/logring"
)

// Spec is one part's command and how to tell it's ready.
type Spec struct {
	Name  string
	Cmd   func() (*exec.Cmd, error) // built fresh for each start
	Ready func(ctx context.Context) error
	// ReadyTimeout bounds the first readiness wait (Piped's JVM needs ~20 s on a phone).
	ReadyTimeout time.Duration
}

type PartStatus struct {
	Name      string    `json:"name"`
	State     string    `json:"state"` // stopped, starting, running, restarting, failed
	PID       int       `json:"pid,omitempty"`
	Since     time.Time `json:"since"`
	Restarts  int       `json:"restarts"`
	LastError string    `json:"lastError,omitempty"`
}

type part struct {
	spec   Spec
	log    *logring.Ring
	mu     sync.Mutex
	status PartStatus
	cmd    *exec.Cmd
	exited chan struct{}
}

// Stack owns the parts. Start and Stop may be called repeatedly; they are serialised.
type Stack struct {
	parts []*part
	logf  func(string, ...any)

	opMu    sync.Mutex
	cancel  context.CancelFunc
	running bool
	wg      sync.WaitGroup
}

func New(specs []Spec, logs map[string]*logring.Ring, logf func(string, ...any)) *Stack {
	s := &Stack{logf: logf}
	for _, sp := range specs {
		s.parts = append(s.parts, &part{spec: sp, log: logs[sp.Name], status: PartStatus{Name: sp.Name, State: "stopped", Since: time.Now()}})
	}
	return s
}

func (s *Stack) Status() []PartStatus {
	out := make([]PartStatus, 0, len(s.parts))
	for _, p := range s.parts {
		p.mu.Lock()
		out = append(out, p.status)
		p.mu.Unlock()
	}
	return out
}

func (s *Stack) Running() bool {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	return s.running
}

// Healthy says every part is running.
func (s *Stack) Healthy() bool {
	for _, st := range s.Status() {
		if st.State != "running" {
			return false
		}
	}
	return len(s.parts) > 0
}

func (p *part) set(state, errText string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.status.State != state {
		p.status.Since = time.Now()
	}
	p.status.State = state
	if errText != "" || state == "running" {
		p.status.LastError = errText
	}
	if state != "running" && state != "starting" {
		p.status.PID = 0
	}
}

// Start launches the parts in order and returns once all are ready (or one failed to become
// ready). After that, a watcher per part restarts it whenever it exits.
func (s *Stack) Start(ctx context.Context) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	if s.running {
		return nil
	}
	runCtx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	s.running = true
	for _, p := range s.parts {
		if err := s.startPart(runCtx, p); err != nil {
			s.stopLocked()
			return fmt.Errorf("%s: %w", p.spec.Name, err)
		}
		readyCtx, done := context.WithTimeout(ctx, p.spec.ReadyTimeout)
		err := waitReady(readyCtx, p)
		done()
		if err != nil {
			p.set("failed", err.Error())
			s.stopLocked()
			return fmt.Errorf("%s didn't become ready: %w", p.spec.Name, err)
		}
		p.set("running", "")
		s.logf("%s is running", p.spec.Name)
	}
	for _, p := range s.parts {
		s.wg.Add(1)
		go s.watch(runCtx, p)
	}
	return nil
}

func waitReady(ctx context.Context, p *part) error {
	t := time.NewTicker(500 * time.Millisecond)
	defer t.Stop()
	var last error
	for {
		select {
		case <-p.exited:
			return errors.New("exited while starting (see its log)")
		case <-ctx.Done():
			if last != nil {
				return last
			}
			return ctx.Err()
		case <-t.C:
			if last = p.spec.Ready(ctx); last == nil {
				return nil
			}
		}
	}
}

func (s *Stack) startPart(ctx context.Context, p *part) error {
	cmd, err := p.spec.Cmd()
	if err != nil {
		return err
	}
	cmd.Stdout = p.log
	cmd.Stderr = p.log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	p.set("starting", "")
	if err := cmd.Start(); err != nil {
		p.set("failed", err.Error())
		return err
	}
	exited := make(chan struct{})
	p.mu.Lock()
	p.cmd = cmd
	p.exited = exited
	p.status.PID = cmd.Process.Pid
	p.mu.Unlock()
	go func() {
		err := cmd.Wait()
		msg := "exited"
		if err != nil {
			msg = err.Error()
		}
		p.log.Log("[hostd] process " + msg)
		close(exited)
	}()
	return nil
}

// watch restarts a part whenever it exits, with backoff, until the stack is stopped.
func (s *Stack) watch(ctx context.Context, p *part) {
	defer s.wg.Done()
	backoff := 2 * time.Second
	for {
		p.mu.Lock()
		exited := p.exited
		p.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-exited:
		}
		if ctx.Err() != nil {
			return
		}
		p.mu.Lock()
		p.status.Restarts++
		p.mu.Unlock()
		p.set("restarting", "it exited; restarting in "+backoff.String())
		s.logf("%s exited; restarting in %s", p.spec.Name, backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if err := s.startPart(ctx, p); err == nil {
			readyCtx, done := context.WithTimeout(ctx, p.spec.ReadyTimeout)
			err = waitReady(readyCtx, p)
			done()
			if err == nil {
				p.set("running", "")
				s.logf("%s is running again", p.spec.Name)
				backoff = 2 * time.Second
				continue
			}
			p.set("restarting", err.Error())
			killGroup(p)
		}
		if backoff < 2*time.Minute {
			backoff *= 2
		}
	}
}

// Stop ends every part: SIGTERM to each process group, SIGKILL after 10 s.
func (s *Stack) Stop() {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	s.stopLocked()
}

func (s *Stack) stopLocked() {
	if !s.running {
		return
	}
	s.cancel()
	for i := len(s.parts) - 1; i >= 0; i-- {
		killGroup(s.parts[i])
	}
	s.wg.Wait()
	for _, p := range s.parts {
		p.set("stopped", "")
	}
	s.running = false
}

func killGroup(p *part) {
	p.mu.Lock()
	cmd, exited := p.cmd, p.exited
	p.mu.Unlock()
	if cmd == nil || cmd.Process == nil || exited == nil {
		return
	}
	select {
	case <-exited:
		return
	default:
	}
	pgid := cmd.Process.Pid
	syscall.Kill(-pgid, syscall.SIGTERM)
	select {
	case <-exited:
	case <-time.After(10 * time.Second):
		syscall.Kill(-pgid, syscall.SIGKILL)
		<-exited
	}
}

// TCPReady is a Ready func that succeeds once addr accepts connections.
func TCPReady(addr string) func(context.Context) error {
	return func(ctx context.Context) error {
		d := net.Dialer{Timeout: time.Second}
		c, err := d.DialContext(ctx, "tcp", addr)
		if err != nil {
			return err
		}
		return c.Close()
	}
}

// HTTPReady succeeds once url answers 200.
func HTTPReady(url string) func(context.Context) error {
	client := &http.Client{Timeout: 3 * time.Second}
	return func(ctx context.Context) error {
		req, _ := http.NewRequestWithContext(ctx, "GET", url, nil)
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		resp.Body.Close()
		if resp.StatusCode != 200 {
			return fmt.Errorf("%s answered %d", url, resp.StatusCode)
		}
		return nil
	}
}

// Exists reports whether a path exists (used to check parts before building commands).
func Exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
