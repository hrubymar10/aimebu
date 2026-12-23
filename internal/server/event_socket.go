package server

import (
	"bufio"
	"encoding/binary"
	"errors"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/goccy/go-json"
)

// errSlowEventClient reports that an event frame write ran past the event
// write timeout. The wire finishes the interrupted frame and sends the slow
// client close frame before the handler's deferred close runs.
var errSlowEventClient = errors.New("event stream: slow client")

// hijackResponseWriter keeps the raw connection websocket.Accept hijacks so
// event frames can be written with a real write timeout, while the library
// keeps reading close frames and writing its own close frames through the same
// serialized connection.
type hijackResponseWriter struct {
	http.ResponseWriter
	timeout time.Duration
	wire    *eventWire
}

func (w *hijackResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, brw, err := http.NewResponseController(w.ResponseWriter).Hijack()
	if err != nil {
		return nil, nil, err
	}
	timeout := w.timeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	wire := &eventWire{Conn: conn, timeout: timeout}
	brw.Writer.Reset(wire)
	w.wire = wire
	return wire, brw, nil
}

// eventWire serializes writes to the hijacked connection between the event
// writer and the websocket library's close handshake. A frame write that
// stalls past the timeout finishes its already-sent bytes and then sends the
// 1008 close frame once the peer drains enough to accept them.
type eventWire struct {
	net.Conn
	timeout time.Duration

	mu              sync.Mutex
	closedForWrites bool
}

func (w *eventWire) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closedForWrites {
		return 0, net.ErrClosed
	}
	_ = w.Conn.SetWriteDeadline(time.Time{})
	return w.Conn.Write(p)
}

func (w *eventWire) writeJSON(data any) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	return w.writeFrame(encodeWSFrame(0x1, raw))
}

func (w *eventWire) writeFrame(frame []byte) error {
	w.mu.Lock()
	if w.closedForWrites {
		w.mu.Unlock()
		return net.ErrClosed
	}
	_ = w.Conn.SetWriteDeadline(time.Now().Add(w.timeout))
	n, err := w.Conn.Write(frame)
	if err == nil {
		_ = w.Conn.SetWriteDeadline(time.Time{})
		w.mu.Unlock()
		return nil
	}
	if !eventWriteTimedOut(err) {
		_ = w.Conn.SetWriteDeadline(time.Time{})
		w.mu.Unlock()
		return err
	}
	w.closedForWrites = true
	go w.finishSlow(frame[n:], encodeWSCloseFrame(websocket.StatusPolicyViolation, "slow client"))
	return errSlowEventClient
}

// finishSlow runs with w.mu held until the interrupted frame's remaining
// bytes and the slow-client close frame are written or the connection fails.
func (w *eventWire) finishSlow(rest, closeFrame []byte) {
	defer func() {
		_ = w.Conn.SetWriteDeadline(time.Time{})
		w.mu.Unlock()
	}()
	if !w.writeAllSlow(rest) {
		return
	}
	w.writeAllSlow(closeFrame)
}

func (w *eventWire) writeAllSlow(p []byte) bool {
	for len(p) > 0 {
		_ = w.Conn.SetWriteDeadline(time.Now().Add(w.timeout))
		n, err := w.Conn.Write(p)
		p = p[n:]
		if err == nil {
			continue
		}
		if eventWriteTimedOut(err) {
			continue
		}
		return false
	}
	return true
}

func eventWriteTimedOut(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

func encodeWSFrame(opcode byte, payload []byte) []byte {
	frame := make([]byte, 0, len(payload)+10)
	frame = append(frame, 0x80|opcode)
	switch n := len(payload); {
	case n <= 125:
		frame = append(frame, byte(n))
	case n <= 0xffff:
		frame = append(frame, 126, byte(n>>8), byte(n))
	default:
		frame = append(frame, 127)
		var ext [8]byte
		binary.BigEndian.PutUint64(ext[:], uint64(n))
		frame = append(frame, ext[:]...)
	}
	return append(frame, payload...)
}

func encodeWSCloseFrame(code websocket.StatusCode, reason string) []byte {
	payload := make([]byte, 2+len(reason))
	binary.BigEndian.PutUint16(payload, uint16(code))
	copy(payload[2:], reason)
	return encodeWSFrame(0x8, payload)
}
