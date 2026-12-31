// Package detector turns what the coordinator knows about a connection into
// ALIVE, SUSPECTED or DEAD. A crash (broken stream) is suspected at once, a
// hang (open but silent) after SuspectAfter missed heartbeats.
package detector

import (
	"time"

	"github.com/HSley13/shardline/internal/pb"
)

type Config struct {
	Heartbeat    time.Duration
	SuspectAfter int
	DeadAfter    int
}

// Status is what the coordinator tracks per worker session.
type Status struct {
	LastSeen       time.Time // last heartbeat or result
	Disconnected   bool      // the stream broke without a clean close
	DisconnectedAt time.Time
}

func (c Config) Evaluate(now time.Time, s Status) pb.WorkerState {
	dead := time.Duration(c.DeadAfter) * c.Heartbeat
	if s.Disconnected {
		if now.Sub(s.DisconnectedAt) >= dead {
			return pb.WorkerState_DEAD
		}
		return pb.WorkerState_SUSPECTED
	}
	switch silence := now.Sub(s.LastSeen); {
	case silence >= dead:
		return pb.WorkerState_DEAD
	case silence >= time.Duration(c.SuspectAfter)*c.Heartbeat:
		return pb.WorkerState_SUSPECTED
	default:
		return pb.WorkerState_ALIVE
	}
}
