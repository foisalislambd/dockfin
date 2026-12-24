package terminal

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/dockfin/dockfin/internal/sshx"
	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
)

type Manager struct {
	mu       sync.Mutex
	sessions map[uuid.UUID]*liveSession
	SSH      *sshx.Pool
	Logger   *slog.Logger
}

type liveSession struct {
	ID         uuid.UUID
	TeamID     uuid.UUID
	ServerID   uuid.UUID
	UserID     uuid.UUID
	Term       *Session
	Client     *ssh.Client
	CreatedAt  time.Time
	cancel     context.CancelFunc
	attached   atomic.Bool
	lastActive atomic.Int64 // unix nanos, for idle timeout
}

func NewManager(pool *sshx.Pool, logger *slog.Logger) *Manager {
	if logger == nil {
		logger = slog.Default()
	}
	return &Manager{sessions: make(map[uuid.UUID]*liveSession), SSH: pool, Logger: logger}
}

type CreateOpts struct {
	TeamID    uuid.UUID
	UserID    uuid.UUID
	ServerID  uuid.UUID
	Client    *ssh.Client
	Container string // optional docker exec target
	Attach    bool   // docker attach instead of docker exec
}

// maxSessions bounds concurrent browser terminals so one user cannot exhaust
// SSH channels / goroutines on the control plane. maxSessionsPerUser stops
// a single user from taking the whole global budget.
const (
	maxSessions        = 128
	maxSessionsPerUser = 16
)

func (m *Manager) Create(opts CreateOpts) (uuid.UUID, error) {
	if opts.Client == nil {
		return uuid.Nil, fmt.Errorf("ssh client is nil")
	}
	m.mu.Lock()
	full := len(m.sessions) >= maxSessions
	if !full {
		mine := 0
		for _, ls := range m.sessions {
			if ls.UserID == opts.UserID {
				mine++
			}
		}
		full = mine >= maxSessionsPerUser
	}
	m.mu.Unlock()
	if full {
		return uuid.Nil, fmt.Errorf("too many terminal sessions")
	}
	cmd := ""
	if opts.Container != "" {
		var err error
		if opts.Attach {
			cmd, err = DockerAttach(opts.Container)
		} else {
			cmd, err = DockerExec(opts.Container)
		}
		if err != nil {
			return uuid.Nil, err
		}
	}
	term, err := Start(opts.Client, cmd)
	if err != nil {
		return uuid.Nil, err
	}
	id := uuid.New()
	ctx, cancel := context.WithCancel(context.Background())
	ls := &liveSession{
		ID: id, TeamID: opts.TeamID, ServerID: opts.ServerID, UserID: opts.UserID,
		Term: term, Client: opts.Client, CreatedAt: time.Now(), cancel: cancel,
	}
	ls.lastActive.Store(time.Now().UnixNano())
	m.mu.Lock()
	m.sessions[id] = ls
	m.mu.Unlock()
	go func() {
		<-ctx.Done()
		m.Close(id)
	}()
	// Idle timeout: close after 30m without input or output (an active
	// session must not be killed at 30m wall-clock).
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-t.C:
				if now.Sub(time.Unix(0, ls.lastActive.Load())) > 30*time.Minute {
					cancel()
					return
				}
			}
		}
	}()
	return id, nil
}

func (m *Manager) Get(id, teamID uuid.UUID) (*liveSession, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ls, ok := m.sessions[id]
	if !ok || ls.TeamID != teamID {
		return nil, fmt.Errorf("session not found")
	}
	return ls, nil
}

// GetForUser is Get plus an owner check: a terminal session (possibly a host
// shell) must only be attachable by the user who created it, not any team
// member who learns the session id.
func (m *Manager) GetForUser(id, teamID, userID uuid.UUID) (*liveSession, error) {
	ls, err := m.Get(id, teamID)
	if err != nil {
		return nil, err
	}
	if ls.UserID != userID {
		return nil, fmt.Errorf("session not found")
	}
	return ls, nil
}

func (m *Manager) Close(id uuid.UUID) {
	m.mu.Lock()
	ls, ok := m.sessions[id]
	if ok {
		delete(m.sessions, id)
	}
	m.mu.Unlock()
	if !ok {
		return
	}
	ls.cancel()
	_ = ls.Term.Close()
}

type wsMsg struct {
	Type string `json:"type"`
	Data string `json:"data,omitempty"`
	Cols int    `json:"cols,omitempty"`
	Rows int    `json:"rows,omitempty"`
}

func (m *Manager) ServeWS(ctx context.Context, conn *websocket.Conn, ls *liveSession) {
	// Single attach: two sockets on one PTY split output between them
	// and either close kills the session for the other.
	if !ls.attached.CompareAndSwap(false, true) {
		_ = conn.Close(websocket.StatusPolicyViolation, "session already attached")
		return
	}
	defer m.Close(ls.ID)
	conn.SetReadLimit(1 << 20)

	var wg sync.WaitGroup
	wg.Add(2)
	// When either direction ends, close the PTY so the other goroutine's
	// blocking Read returns instead of leaking until the idle timeout.
	var closeOnce sync.Once
	closeTerm := func() { closeOnce.Do(func() { _ = ls.Term.Close() }) }
	defer closeTerm()

	// PTY → WS
	go func() {
		defer wg.Done()
		defer closeTerm()
		buf := make([]byte, 4096)
		for {
			n, err := ls.Term.Stdout.Read(buf)
			if n > 0 {
				ls.lastActive.Store(time.Now().UnixNano())
				werr := conn.Write(ctx, websocket.MessageText, mustJSON(wsMsg{Type: "stdout", Data: string(buf[:n])}))
				if werr != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()

	// WS → PTY
	go func() {
		defer wg.Done()
		defer closeTerm()
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			ls.lastActive.Store(time.Now().UnixNano())
			var msg wsMsg
			if json.Unmarshal(data, &msg) != nil {
				// raw bytes as stdin
				_, _ = ls.Term.Stdin.Write(data)
				continue
			}
			switch msg.Type {
			case "stdin":
				_, _ = io.WriteString(ls.Term.Stdin, msg.Data)
			case "resize":
				cols, rows := msg.Cols, msg.Rows
				if cols <= 0 {
					cols = 120
				}
				if rows <= 0 {
					rows = 40
				}
				if cols > 1000 {
					cols = 1000
				}
				if rows > 1000 {
					rows = 1000
				}
				_ = ls.Term.SSH.WindowChange(rows, cols)
			case "ping":
				_ = conn.Write(ctx, websocket.MessageText, mustJSON(wsMsg{Type: "pong"}))
			}
		}
	}()

	wg.Wait()
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}
