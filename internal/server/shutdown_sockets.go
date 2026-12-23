package server

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/coder/websocket"
	"github.com/hrubymar10/aimebu/v2/internal/telemetry"
)

// trackSocket joins an upgraded connection to the server's shutdown. HTTP
// Shutdown does not own hijacked connections, so they need their own drain.
func (s *Server) trackSocket(parent context.Context, conn *websocket.Conn, onServerClose func(websocket.StatusCode, string)) (context.Context, func(), bool) {
	closeSocket := func(status websocket.StatusCode, reason string) {
		if onServerClose != nil {
			onServerClose(status, reason)
		}
		_ = conn.Close(status, reason)
	}
	s.socketMu.Lock()
	if s.socketClosing {
		s.socketMu.Unlock()
		closeSocket(websocket.StatusGoingAway, "server restarting")
		return nil, nil, false
	}
	s.socketWG.Add(1)
	s.sockets[conn] = struct{}{}
	s.socketMu.Unlock()

	ctx, cancel := context.WithCancel(parent)
	closed := make(chan struct{})
	stop := context.AfterFunc(s.socketCtx, func() {
		closeSocket(websocket.StatusGoingAway, "server restarting")
		cancel()
		close(closed)
	})
	release := func() {
		if !stop() {
			<-closed
		}
		cancel()
		s.socketMu.Lock()
		delete(s.sockets, conn)
		s.socketMu.Unlock()
		s.socketWG.Done()
	}
	return ctx, release, true
}

func (s *Server) socketsClosing() bool {
	s.socketMu.Lock()
	defer s.socketMu.Unlock()
	return s.socketClosing
}

// eventSocketKey names the account and the session an open /api/events socket authenticates as.
type eventSocketKey struct{ user, session string }

// trackEventSocket registers an event socket under its account and session and returns its unregistration, which the
// socket's handler calls together with the shutdown release.
func (s *Server) trackEventSocket(conn *websocket.Conn, user, session string) func() {
	key := eventSocketKey{user, session}
	s.eventSocketsMu.Lock()
	defer s.eventSocketsMu.Unlock()
	if s.eventSockets == nil {
		s.eventSockets = make(map[eventSocketKey]map[*websocket.Conn]struct{})
	}
	sockets := s.eventSockets[key]
	if sockets == nil {
		sockets = make(map[*websocket.Conn]struct{})
		s.eventSockets[key] = sockets
	}
	sockets[conn] = struct{}{}
	return func() {
		s.eventSocketsMu.Lock()
		defer s.eventSocketsMu.Unlock()
		if sockets := s.eventSockets[key]; sockets != nil {
			delete(sockets, conn)
			if len(sockets) == 0 {
				delete(s.eventSockets, key)
			}
		}
	}
}

// kickEventSockets closes the event sockets of an account's sessions: the one named session only when only is set,
// every one but keep when only is empty, all of them when both are. A revoked session, a password change, a reset or a
// deactivation must stop its open socket at once, not at the socket's next session check; the close is the one the
// socket's own session check would send, so the page reconnects the same way.
func (s *Server) kickEventSockets(user, keep, only string) {
	s.eventSocketsMu.Lock()
	type closingSocket struct {
		conn    *websocket.Conn
		session string
	}
	var closing []closingSocket
	for key, sockets := range s.eventSockets {
		if key.user != user || only != "" && key.session != only || keep != "" && only == "" && key.session == keep {
			continue
		}
		for conn := range sockets {
			closing = append(closing, closingSocket{conn: conn, session: key.session})
		}
	}
	s.eventSocketsMu.Unlock()
	// Closing waits up to the close-handshake timeout for the peer's reply, so the close runs outside the lock and in
	// its own goroutine: a stalled peer must not block the revoking request, nor any other socket's registration or
	// unregistration. The socket's own handler notices the closed connection and unregisters itself.
	for _, socket := range closing {
		socket := socket
		go func() {
			logEventSocketClose(socket.session, websocket.StatusPolicyViolation, "session expired or revoked")
			_ = socket.conn.Close(websocket.StatusPolicyViolation, "session expired or revoked")
		}()
	}
}

// ShutdownSockets closes WebSockets with 1001 and joins their handlers before
// the caller closes the store. If the
// deadline expires, it force closes sockets and gives handlers one final
// bounded interval; a stuck handler is reported and the caller can proceed.
func (s *Server) ShutdownSockets(ctx context.Context) error {
	s.socketMu.Lock()
	if !s.socketClosing {
		s.socketClosing = true
		s.socketCancel()
	}
	s.socketMu.Unlock()
	done := make(chan struct{})
	go func() { s.socketWG.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		s.socketMu.Lock()
		for conn := range s.sockets {
			_ = conn.CloseNow()
		}
		s.socketMu.Unlock()
		wait := s.socketForceWait
		if wait <= 0 {
			wait = 5 * time.Second
		}
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-done:
			return ctx.Err()
		case <-timer.C:
			err := fmt.Errorf("websocket handlers did not stop after forced close: %w", ctx.Err())
			log.Print(err)
			telemetry.ReportWarning(context.Background(), "server", err)
			return err
		}
	}
}
