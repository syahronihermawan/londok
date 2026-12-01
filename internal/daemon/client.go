package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync"
	"syscall"
	"time"

	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/domain"
)

// ErrNoDaemon is returned by Dial when no daemon answers on the socket.
var ErrNoDaemon = errors.New("no Londok daemon is running")

// ErrLost is returned by calls after the connection to the daemon ended.
var ErrLost = errors.New("lost the connection to the Londok daemon")

// MismatchError is returned when the daemon speaks another protocol version:
// it cannot be asked anything, but it can be stopped by its PID (see
// PeerPID). Daemons of every version report their protocol when refusing.
type MismatchError struct {
	DaemonVersion  string
	DaemonProtocol int
}

func (e *MismatchError) Error() string {
	return fmt.Sprintf("the Londok daemon (%s, protocol %d) does not match this londok (protocol %d); run 'londok daemon restart'",
		e.DaemonVersion, e.DaemonProtocol, ProtocolVersion)
}

// callTimeout bounds calls that take no context, such as listing processes,
// so a stuck daemon cannot freeze a client.
const callTimeout = 10 * time.Second

// Client calls a daemon. It implements the TUI's service and app.Runtime.
type Client struct {
	path, version string

	conn net.Conn
	wmu  sync.Mutex // serializes writes
	enc  *json.Encoder

	mu      sync.Mutex
	next    uint64
	pending map[uint64]chan response
	err     error // set once the connection ended
}

var _ app.Runtime = (*Client)(nil)

// Dial connects to the daemon listening at path.
func Dial(path, version string) (*Client, error) {
	conn, r, _, err := open(path, version, hello{Kind: kindControl})
	if err != nil {
		return nil, err
	}
	c := &Client{path: path, version: version, conn: conn, enc: json.NewEncoder(conn), pending: map[uint64]chan response{}}
	go c.read(r)
	return c, nil
}

// open connects and exchanges hello and welcome.
func open(path, version string, h hello) (net.Conn, *bufio.Reader, welcome, error) {
	conn, err := net.DialTimeout("unix", path, 2*time.Second)
	if err != nil {
		if errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED) {
			return nil, nil, welcome{}, ErrNoDaemon
		}
		return nil, nil, welcome{}, fmt.Errorf("connect to the Londok daemon: %w", err)
	}
	h.Protocol, h.Version = ProtocolVersion, version
	conn.SetDeadline(time.Now().Add(callTimeout))
	if err := json.NewEncoder(conn).Encode(h); err != nil {
		conn.Close()
		return nil, nil, welcome{}, fmt.Errorf("connect to the Londok daemon: %w", err)
	}
	r := bufio.NewReaderSize(conn, 64<<10)
	var w welcome
	if err := readLine(r, &w); err != nil {
		conn.Close()
		return nil, nil, welcome{}, fmt.Errorf("connect to the Londok daemon: %w", err)
	}
	conn.SetDeadline(time.Time{})
	if w.Protocol != ProtocolVersion {
		conn.Close()
		return nil, nil, welcome{}, &MismatchError{DaemonVersion: w.Version, DaemonProtocol: w.Protocol}
	}
	if w.Error != nil {
		conn.Close()
		return nil, nil, welcome{}, fromWire(w.Error)
	}
	return conn, r, w, nil
}

func (c *Client) read(r *bufio.Reader) {
	for {
		var resp response
		if err := readLine(r, &resp); err != nil {
			c.mu.Lock()
			c.err = ErrLost
			for id, ch := range c.pending {
				close(ch)
				delete(c.pending, id)
			}
			c.mu.Unlock()
			return
		}
		c.mu.Lock()
		ch := c.pending[resp.ID]
		delete(c.pending, resp.ID)
		c.mu.Unlock()
		if ch != nil {
			ch <- resp
		}
	}
}

// Close ends the connection. It does not stop the daemon or its processes.
func (c *Client) Close() error { return c.conn.Close() }

// cancelWait bounds waiting for the daemon's answer to a cancelled call,
// which says what the call did before it stopped (a workspace start that
// rolled back).
const cancelWait = time.Minute

// call sends a request and decodes its result into out (if not nil), also
// when the daemon reports an error with it. Cancelling ctx cancels the call
// in the daemon, and the daemon's answer is still waited for.
func (c *Client) call(ctx context.Context, method string, params, out any) error {
	return c.do(ctx, method, params, out, true)
}

func (c *Client) do(ctx context.Context, method string, params, out any, waitCancelled bool) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	c.mu.Lock()
	if c.err != nil {
		c.mu.Unlock()
		return c.err
	}
	c.next++
	id := c.next
	ch := make(chan response, 1)
	c.pending[id] = ch
	c.mu.Unlock()

	c.wmu.Lock()
	err = c.enc.Encode(request{ID: id, Method: method, Params: raw})
	c.wmu.Unlock()
	if err != nil {
		return ErrLost
	}
	answer := func(resp response, ok bool) error {
		if !ok {
			return ErrLost
		}
		if out != nil && len(resp.Result) > 0 {
			if err := json.Unmarshal(resp.Result, out); err != nil && resp.Error == nil {
				return err
			}
		}
		return fromWire(resp.Error)
	}
	select {
	case resp, ok := <-ch:
		return answer(resp, ok)
	case <-ctx.Done():
	}
	c.wmu.Lock()
	c.enc.Encode(request{Cancel: id})
	c.wmu.Unlock()
	if waitCancelled {
		select {
		case resp, ok := <-ch:
			err := answer(resp, ok)
			if errors.Is(err, context.Canceled) && !errors.Is(err, ctx.Err()) {
				// The daemon saw a cancellation; the caller knows why.
				err = &remoteError{msg: err.Error(), sentinel: ctx.Err()}
			}
			return err
		case <-time.After(cancelWait):
		}
	}
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
	return ctx.Err()
}

// quick calls without a caller's context, bounded by callTimeout; it does
// not wait longer for a daemon that did not answer in time.
func (c *Client) quick(method string, params, out any) error {
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	return c.do(ctx, method, params, out, false)
}

func (c *Client) Processes() []domain.ProcessStatus {
	var out []domain.ProcessStatus
	c.quick("Processes", nil, &out)
	return out
}

func (c *Client) Agents() []domain.AgentStatus {
	var out []domain.AgentStatus
	c.quick("Agents", nil, &out)
	return out
}

func (c *Client) Runtime() map[string]domain.ProcessRuntime {
	out := map[string]domain.ProcessRuntime{}
	c.quick("Runtime", nil, &out)
	return out
}

func (c *Client) Status(id domain.ProcessID) (domain.ProcessStatus, error) {
	var out domain.ProcessStatus
	err := c.quick("Status", idParams{id}, &out)
	return out, err
}

func (c *Client) Logs(id domain.ProcessID, maxLines int) ([]domain.LogLine, error) {
	var out []domain.LogLine
	err := c.quick("Logs", logsParams{id, maxLines}, &out)
	return out, err
}

func (c *Client) LatestRun(project, workspace, process string) (domain.ProcessStatus, bool) {
	var out latestRun
	if c.quick("LatestRun", nameParams{Project: project, Workspace: workspace, Name: process}, &out) != nil {
		return domain.ProcessStatus{}, false
	}
	return out.Status, out.OK
}

func (c *Client) StartWorkspace(ctx context.Context, project, workspace string, opts app.StartOptions) (app.StartResult, error) {
	var out startResult
	err := c.call(ctx, "StartWorkspace", nameParams{Project: project, Workspace: workspace, Start: opts}, &out)
	return out.app(), err
}

func (c *Client) StopWorkspace(ctx context.Context, project, workspace string, opts app.StopOptions) ([]app.StopResult, error) {
	var out []stopResult
	err := c.call(ctx, "StopWorkspace", nameParams{Project: project, Workspace: workspace, Stop: opts}, &out)
	return appStopResults(out), err
}

func (c *Client) StartProcess(ctx context.Context, project, workspace, process string, opts app.StartOptions) (domain.ProcessID, error) {
	var out domain.ProcessID
	err := c.call(ctx, "StartProcess", nameParams{Project: project, Workspace: workspace, Name: process, Start: opts}, &out)
	return out, err
}

func (c *Client) StopProcess(ctx context.Context, id domain.ProcessID, opts app.StopOptions) error {
	return c.call(ctx, "StopProcess", stopParams{id, opts}, nil)
}

// StopAll stops every process and agent session the daemon runs.
func (c *Client) StopAll(ctx context.Context, opts app.StopOptions) error {
	return c.call(ctx, "StopAll", nameParams{Stop: opts}, nil)
}

func (c *Client) StartAgent(ctx context.Context, project, workspace, agent string, opts app.StartOptions) (domain.AgentID, error) {
	var out domain.AgentID
	err := c.call(ctx, "StartAgent", nameParams{Project: project, Workspace: workspace, Name: agent, Start: opts}, &out)
	return out, err
}

func (c *Client) CancelRestart(project, workspace, process string) bool {
	var out bool
	c.quick("CancelRestart", nameParams{Project: project, Workspace: workspace, Name: process}, &out)
	return out
}

func (c *Client) Screen(id domain.ProcessID, scroll int) (app.TerminalScreen, error) {
	var out app.TerminalScreen
	err := c.quick("Screen", screenParams{id, scroll}, &out)
	return out, err
}

func (c *Client) WriteTerminal(id domain.ProcessID, p []byte) error {
	return c.quick("WriteTerminal", writeParams{id, p}, nil)
}

func (c *Client) ResizeTerminal(id domain.ProcessID, size domain.TerminalSize) error {
	return c.quick("ResizeTerminal", resizeParams{id, size}, nil)
}

// Reload asks the daemon to read the configuration again.
func (c *Client) Reload() error { return c.quick("Reload", nil, nil) }

// SetProjects asks the daemon to read the configuration again; the projects
// given are what the caller read back from the same file.
func (c *Client) SetProjects([]domain.Project) { c.Reload() }

// Info describes the daemon.
func (c *Client) Info() (Info, error) {
	var out Info
	err := c.quick("Info", nil, &out)
	return out, err
}

// StopOrphans stops what a previous daemon left running, and returns what
// it stopped.
func (c *Client) StopOrphans(ctx context.Context) ([]Orphan, error) {
	var out []Orphan
	err := c.call(ctx, "StopOrphans", nil, &out)
	return out, err
}

// StopDaemon asks the daemon to stop its processes and exit. The daemon may
// close the connection before its answer is sent; that is the answer too.
func (c *Client) StopDaemon() error {
	if err := c.quick("StopDaemon", nil, nil); err != nil && !errors.Is(err, ErrLost) {
		return err
	}
	return nil
}

// Shutdown stops every process the daemon runs, for "stop all and quit".
// The daemon keeps running until it is idle.
func (c *Client) Shutdown(ctx context.Context) error {
	return c.StopAll(ctx, app.StopOptions{})
}

// Subscribe follows process events on a connection of its own. If it cannot
// connect, the channel is closed at once.
func (c *Client) Subscribe(buffer int) app.Subscription {
	s := &subscription{ch: make(chan domain.ProcessEvent, max(buffer, 1))}
	conn, r, _, err := open(c.path, c.version, hello{Kind: kindEvents, Buffer: buffer})
	if err != nil {
		close(s.ch)
		return s
	}
	s.conn = conn
	go func() {
		defer close(s.ch)
		for {
			var ev domain.ProcessEvent
			if readLine(r, &ev) != nil {
				return
			}
			s.ch <- ev
		}
	}()
	return s
}

type subscription struct {
	ch   chan domain.ProcessEvent
	conn net.Conn
	once sync.Once
}

func (s *subscription) Events() <-chan domain.ProcessEvent { return s.ch }

func (s *subscription) Close() {
	s.once.Do(func() {
		if s.conn != nil {
			s.conn.Close()
		}
	})
}

// Attach connects to an interactive process's terminal on a connection of
// its own.
func (c *Client) Attach(ctx context.Context, id domain.ProcessID, size domain.TerminalSize) (app.TerminalSession, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	conn, r, w, err := open(c.path, c.version, hello{Kind: kindAttach, ID: id, Size: size})
	if err != nil {
		return nil, err
	}
	s := &session{conn: conn, enc: json.NewEncoder(conn), initial: w.Initial, out: make(chan []byte, 64), closed: make(chan struct{})}
	go func() {
		defer close(s.out)
		for {
			var f frame
			if readLine(r, &f) != nil || f.End {
				return
			}
			if len(f.Data) > 0 {
				select {
				case s.out <- f.Data:
				case <-s.closed:
					return
				}
			}
		}
	}()
	return s, nil
}

// session implements app.TerminalSession over an attach connection.
type session struct {
	conn    net.Conn
	wmu     sync.Mutex
	enc     *json.Encoder
	initial []byte
	out     chan []byte
	closed  chan struct{}
	once    sync.Once
}

func (s *session) Initial() []byte       { return s.initial }
func (s *session) Output() <-chan []byte { return s.out }

func (s *session) send(f frame) error {
	select {
	case <-s.closed:
		return app.ErrDetached
	default:
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	if err := s.enc.Encode(f); err != nil {
		return app.ErrDetached
	}
	return nil
}

func (s *session) Write(p []byte) (int, error) {
	if err := s.send(frame{Data: p}); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (s *session) Resize(size domain.TerminalSize) error {
	if !size.Valid() {
		return fmt.Errorf("invalid terminal size %dx%d", size.Cols, size.Rows)
	}
	return s.send(frame{Resize: &size})
}

// Close detaches; the process keeps running.
func (s *session) Close() error {
	s.once.Do(func() {
		close(s.closed)
		s.conn.Close()
	})
	return nil
}
