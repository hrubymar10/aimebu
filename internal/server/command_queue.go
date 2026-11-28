package server

import (
	"context"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// commandQueueSampler reads the queue position of a running command out of its log tail: the shared test lock's waiter prints
// `waiting for the test lock (position N, ...)` while it waits, and the room views show "Test queue #N" while that is the last
// line. It reads the log file directly for a command that runs on the host (the server's own disk); a remote machine's log is
// not read, so its commands show without a queue. A short cache keeps a sidebar refresh from re-reading the same log.
type commandQueueSampler struct {
	mu      sync.Mutex
	entries map[string]commandQueueEntry
}

type commandQueueEntry struct {
	queue   int
	expires time.Time
}

// commandQueueTTL is how long one job's queue position is believed. The queue moves as waiters come and go, so it is short.
const commandQueueTTL = 2 * time.Second

// commandQueueTail is how much of a log's end the sampler reads: a wait line is one line, but a holder description can be long.
const commandQueueTail = 8 << 10

// testLockQueueLine is how scripts/test-lock.sh says it is waiting for the shared test lock. Only the last output line of a
// running command counts: the queue moves, so a wait line seen anywhere else in the log says nothing about now.
const testLockQueueMarker = "waiting for the test lock"

// testLockQueue reads the shared test lock's queue position from the tail of a running command's log: scripts/test-lock.sh
// prints `waiting for the test lock (position N, held by ...)` while it waits, and the feature shows "Test queue #N" while the
// last line is such a wait. It returns 0 when the tail is empty, its last line says anything else, or the wait line names no
// position; the wording of the rest of the line (who holds the lock, since when) may change, so only the position field is read.
func testLockQueue(tail string) int {
	lines := strings.Split(tail, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue // a tail that ends mid-line: the last whole line is still the newest one
		}
		if !strings.Contains(line, testLockQueueMarker) {
			return 0
		}
		start := strings.LastIndex(line, "position ")
		if start < 0 {
			return 0
		}
		digits := line[start+len("position "):]
		end := 0
		for end < len(digits) && digits[end] >= '0' && digits[end] <= '9' {
			end++
		}
		if end == 0 {
			return 0
		}
		n, err := strconv.Atoi(digits[:end])
		if err != nil || n < 1 {
			return 0
		}
		return n
	}
	return 0
}

// fillCommandQueues sets the Queue field of every command that runs on the host machine, in place.
func (s *Server) fillCommandQueues(ctx context.Context, commands []store.RunningCommand) {
	now := time.Now()
	for i := range commands {
		command := &commands[i]
		if !command.Host || command.StartedAt == "" {
			continue
		}
		s.commandQueues.mu.Lock()
		entry, ok := s.commandQueues.entries[command.ID]
		if ok && now.Before(entry.expires) {
			s.commandQueues.mu.Unlock()
			command.Queue = entry.queue
			continue
		}
		s.commandQueues.mu.Unlock()
		queue := s.readCommandQueue(command.ID)
		s.commandQueues.mu.Lock()
		if s.commandQueues.entries == nil || len(s.commandQueues.entries) >= 1024 {
			s.commandQueues.entries = make(map[string]commandQueueEntry) // losing the cache is harmless; it is advice
		}
		s.commandQueues.entries[command.ID] = commandQueueEntry{queue: queue, expires: now.Add(commandQueueTTL)}
		s.commandQueues.mu.Unlock()
		command.Queue = queue
	}
}

// readCommandQueue reads one job's log tail from the host disk and parses the wait position out of it; anything that goes wrong
// reads as "not waiting", which is what an unreadable log says anyway.
func (s *Server) readCommandQueue(id string) int {
	job, err := s.Store.CommandJobByAnyAgent(context.Background(), id)
	if err != nil || job.LogPath == "" {
		return 0
	}
	file, err := os.Open(job.LogPath)
	if err != nil {
		return 0
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return 0
	}
	offset := info.Size() - commandQueueTail
	if offset > 0 {
		if _, err := file.Seek(offset, 0); err != nil {
			return 0
		}
	}
	tail := make([]byte, commandQueueTail)
	read, err := file.Read(tail)
	if read <= 0 {
		return 0
	}
	return testLockQueue(string(tail[:read]))
}
