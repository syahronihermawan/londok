package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"time"

	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/domain"
)

// Server answers clients on behalf of a WorkspaceService.
type Server struct {
	WS      *app.WorkspaceService
	Version string
	Config  string
	// Reload reads the configuration again and hands it to WS.
	Reload func() error
	// Stop asks the daemon to stop its processes and exit.
	Stop func()
	// Registry holds what a previous daemon left running; it may be nil.
	Registry *Registry

	mu       sync.Mutex
	clients  int
	lastSeen time.Time
}

// Serve accepts connections until ctx is done or the listener fails.
func (s *Server) Serve(ctx context.Context, l net.Listener) error {
	s.mu.Lock()
	s.lastSeen = time.Now()
	s.mu.Unlock()
	go func() {
		<-ctx.Done()
		l.Close()
	}()
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		conn, err := l.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.serveConn(ctx, conn)
		}()
	}
}

// Idle reports how long no client has been connected and no process run;
// zero while either is the case.
func (s *Server) Idle() time.Duration {
	for _, st := range s.WS.Processes() {
		if !st.State.Terminal() {
			s.touch()
			return 0
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.clients > 0 {
		return 0
	}
	return time.Since(s.lastSeen)
}

func (s *Server) touch() {
	s.mu.Lock()
	s.lastSeen = time.Now()
	s.mu.Unlock()
}

func (s *Server) serveConn(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	if err := checkPeer(conn); err != nil {
		return
	}
	s.mu.Lock()
	s.clients++
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.clients--
		s.lastSeen = time.Now()
		s.mu.Unlock()
	}()

	r := bufio.NewReaderSize(conn, 64<<10)
	var h hello
	if err := readLine(r, &h); err != nil {
		return
	}
	enc := json.NewEncoder(conn)
	if h.Protocol != ProtocolVersion {
		enc.Encode(welcome{Protocol: ProtocolVersion, Version: s.Version, Error: &wireError{Message: fmt.Sprintf(
			"the Londok daemon (%s, protocol %d) does not match this client (%s, protocol %d); run 'londok daemon restart'",
			s.Version, ProtocolVersion, h.Version, h.Protocol)}})
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		<-ctx.Done() // the daemon stops, or this connection ended
		conn.Close()
	}()
	switch h.Kind {
	case kindControl:
		if enc.Encode(welcome{Protocol: ProtocolVersion, Version: s.Version}) == nil {
			s.serveControl(ctx, r, conn)
		}
	case kindEvents:
		if enc.Encode(welcome{Protocol: ProtocolVersion, Version: s.Version}) == nil {
			s.serveEvents(ctx, r, enc, h.Buffer)
		}
	case kindAttach:
		s.serveAttach(ctx, r, enc, h)
	default:
		enc.Encode(welcome{Protocol: ProtocolVersion, Version: s.Version, Error: &wireError{Message: "unknown connection kind " + h.Kind}})
	}
}

// readLine decodes one JSON line, bounded by maxLine.
func readLine(r *bufio.Reader, v any) error {
	var line []byte
	for {
		chunk, isPrefix, err := r.ReadLine()
		if err != nil {
			return err
		}
		line = append(line, chunk...)
		if len(line) > maxLine {
			return errors.New("line too long")
		}
		if !isPrefix {
			return json.Unmarshal(line, v)
		}
	}
}

// serveControl answers requests, each in its own goroutine so a slow call
// (a workspace start) does not hold up others; a cancel request or the
// client going away cancels its calls.
func (s *Server) serveControl(ctx context.Context, r *bufio.Reader, conn net.Conn) {
	var wmu sync.Mutex
	enc := json.NewEncoder(conn)
	var mu sync.Mutex
	inflight := map[uint64]context.CancelFunc{}
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		var req request
		if err := readLine(r, &req); err != nil {
			return
		}
		s.touch()
		if req.Cancel != 0 {
			mu.Lock()
			if c := inflight[req.Cancel]; c != nil {
				c()
			}
			mu.Unlock()
			continue
		}
		cctx, cancel := context.WithCancel(ctx)
		mu.Lock()
		inflight[req.ID] = cancel
		mu.Unlock()
		wg.Add(1)
		go func() {
			defer wg.Done()
			result, err := s.call(cctx, req.Method, req.Params)
			mu.Lock()
			delete(inflight, req.ID)
			mu.Unlock()
			cancel()
			// A result is sent with an error too: a workspace start that
			// failed still says what it skipped.
			resp := response{ID: req.ID, Error: toWire(err)}
			if result != nil {
				if raw, merr := json.Marshal(result); merr != nil && err == nil {
					resp.Error = toWire(merr)
				} else {
					resp.Result = raw
				}
			}
			wmu.Lock()
			enc.Encode(resp)
			wmu.Unlock()
		}()
	}
}

// serveEvents streams process events until the client goes away. A slow
// client makes its subscription lag, as in the process.
func (s *Server) serveEvents(ctx context.Context, r *bufio.Reader, enc *json.Encoder, buffer int) {
	if buffer <= 0 {
		buffer = 256
	}
	sub := s.WS.Subscribe(buffer)
	defer sub.Close()
	gone := make(chan struct{})
	go func() {
		r.ReadByte() // the client sends nothing; this returns when it closes
		close(gone)
	}()
	for {
		select {
		case ev, ok := <-sub.Events():
			if !ok {
				return
			}
			if enc.Encode(ev) != nil {
				return
			}
		case <-gone:
			return
		case <-ctx.Done():
			return
		}
	}
}

// serveAttach connects the client to a terminal session until either side
// ends it.
func (s *Server) serveAttach(ctx context.Context, r *bufio.Reader, enc *json.Encoder, h hello) {
	sess, err := s.WS.Attach(ctx, h.ID, h.Size)
	if err != nil {
		enc.Encode(welcome{Protocol: ProtocolVersion, Version: s.Version, Error: toWire(err)})
		return
	}
	defer sess.Close()
	if enc.Encode(welcome{Protocol: ProtocolVersion, Version: s.Version, Initial: sess.Initial()}) != nil {
		return
	}
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		for {
			var f frame
			if readLine(r, &f) != nil {
				return
			}
			switch {
			case f.Resize != nil:
				sess.Resize(*f.Resize)
			case len(f.Data) > 0:
				if _, err := sess.Write(f.Data); err != nil {
					return
				}
			}
		}
	}()
	for {
		select {
		case chunk, ok := <-sess.Output():
			if !ok {
				enc.Encode(frame{End: true})
				return
			}
			if enc.Encode(frame{Data: chunk}) != nil {
				return
			}
		case <-gone:
			return
		case <-ctx.Done():
			return
		}
	}
}

// Parameters of control calls.
type (
	idParams struct {
		ID domain.ProcessID `json:"id"`
	}
	nameParams struct {
		Project   string           `json:"project"`
		Workspace string           `json:"workspace"`
		Name      string           `json:"name,omitempty"`
		Start     app.StartOptions `json:"start"`
		Stop      app.StopOptions  `json:"stop"`
	}
	stopParams struct {
		ID   domain.ProcessID `json:"id"`
		Stop app.StopOptions  `json:"stop"`
	}
	logsParams struct {
		ID  domain.ProcessID `json:"id"`
		Max int              `json:"max"`
	}
	screenParams struct {
		ID     domain.ProcessID `json:"id"`
		Scroll int              `json:"scroll"`
	}
	writeParams struct {
		ID   domain.ProcessID `json:"id"`
		Data []byte           `json:"data"`
	}
	resizeParams struct {
		ID   domain.ProcessID    `json:"id"`
		Size domain.TerminalSize `json:"size"`
	}
	latestRun struct {
		Status domain.ProcessStatus `json:"status"`
		OK     bool                 `json:"ok"`
	}
)

func (s *Server) call(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	decode := func(v any) error {
		if err := json.Unmarshal(raw, v); err != nil {
			return fmt.Errorf("%s: bad parameters: %w", method, err)
		}
		return nil
	}
	ws := s.WS
	switch method {
	case "Processes":
		return ws.Processes(), nil
	case "Agents":
		return ws.Agents(), nil
	case "Runtime":
		return ws.Runtime(), nil
	case "Info":
		return s.info(), nil
	case "Reload":
		return nil, s.Reload()
	case "StopDaemon":
		go s.Stop()
		return nil, nil
	case "StopOrphans":
		if s.Registry == nil {
			return []Orphan(nil), nil
		}
		return s.Registry.StopOrphans(ctx)
	}
	var id idParams
	var names nameParams
	switch method {
	case "Status", "Logs", "Screen", "WriteTerminal", "ResizeTerminal", "StopProcess":
	case "StartWorkspace", "StopWorkspace", "StartProcess", "StartAgent", "LatestRun", "CancelRestart", "StopAll":
		if err := decode(&names); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("unknown method %q", method)
	}
	switch method {
	case "Status":
		if err := decode(&id); err != nil {
			return nil, err
		}
		return ws.Status(id.ID)
	case "Logs":
		var p logsParams
		if err := decode(&p); err != nil {
			return nil, err
		}
		return ws.Logs(p.ID, p.Max)
	case "Screen":
		var p screenParams
		if err := decode(&p); err != nil {
			return nil, err
		}
		return ws.Screen(p.ID, p.Scroll)
	case "WriteTerminal":
		var p writeParams
		if err := decode(&p); err != nil {
			return nil, err
		}
		return nil, ws.WriteTerminal(p.ID, p.Data)
	case "ResizeTerminal":
		var p resizeParams
		if err := decode(&p); err != nil {
			return nil, err
		}
		return nil, ws.ResizeTerminal(p.ID, p.Size)
	case "StopProcess":
		var p stopParams
		if err := decode(&p); err != nil {
			return nil, err
		}
		return nil, ws.StopProcess(ctx, p.ID, p.Stop)
	case "StartWorkspace":
		res, err := ws.StartWorkspace(ctx, names.Project, names.Workspace, names.Start)
		return wireStartResult(res), err
	case "StopWorkspace":
		res, err := ws.StopWorkspace(ctx, names.Project, names.Workspace, names.Stop)
		return wireStopResults(res), err
	case "StartProcess":
		return ws.StartProcess(ctx, names.Project, names.Workspace, names.Name, names.Start)
	case "StartAgent":
		return ws.StartAgent(ctx, names.Project, names.Workspace, names.Name, names.Start)
	case "LatestRun":
		st, ok := ws.LatestRun(names.Project, names.Workspace, names.Name)
		return latestRun{st, ok}, nil
	case "CancelRestart":
		return ws.CancelRestart(names.Project, names.Workspace, names.Name), nil
	case "StopAll":
		return nil, ws.StopAll(ctx, names.Stop)
	}
	return nil, fmt.Errorf("unknown method %q", method)
}

func (s *Server) info() Info {
	in := Info{Protocol: ProtocolVersion, Version: s.Version, PID: os.Getpid(), Config: s.Config}
	for _, st := range s.WS.Processes() {
		if !st.State.Terminal() {
			in.Running++
		}
	}
	s.mu.Lock()
	in.Clients = s.clients
	s.mu.Unlock()
	if s.Registry != nil {
		in.Orphans = s.Registry.Orphans()
	}
	return in
}
