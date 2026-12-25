package coordinator

import (
	"crypto/subtle"
	"errors"
	"io"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	"github.com/HSley13/shardline/internal/pb"
)

// Connect serves one worker session. The worker dials out, so this stream is
// the only channel to it: chunks and control messages go down, heartbeats and
// results come up.
func (c *Coordinator) Connect(stream pb.Coordinator_ConnectServer) error {
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	hello := first.GetHello()
	if hello == nil || hello.Name == "" {
		return status.Error(codes.InvalidArgument, "first message must be Hello with a worker name")
	}
	if !tokenOK(c.cfg.JoinToken, hello.JoinToken) {
		return status.Error(codes.PermissionDenied, "invalid join token")
	}
	host := hello.Host
	if p, ok := peer.FromContext(stream.Context()); ok && host == "" {
		host = p.Addr.String()
	}

	w := c.register(hello, host)
	reason := "WORKER_LEFT"
	defer func() { c.unregister(w, reason) }()

	// The channel is fresh and buffered, so this cannot block.
	w.send <- &pb.CoordinatorMessage{Msg: &pb.CoordinatorMessage_Welcome{Welcome: &pb.Welcome{
		WorkerId:    w.id,
		HeartbeatMs: uint32(c.cfg.Heartbeat.Milliseconds()),
	}}}

	ctx := stream.Context()
	sendErr := make(chan error, 1)
	go func() {
		for {
			select {
			case m := <-w.send:
				if err := stream.Send(m); err != nil {
					sendErr <- err
					return
				}
			case <-w.done:
				return
			case <-ctx.Done():
				return
			}
		}
	}()

	recvErr := make(chan error, 1)
	go func() {
		for {
			m, err := stream.Recv()
			if err != nil {
				recvErr <- err
				return
			}
			switch msg := m.Msg.(type) {
			case *pb.WorkerMessage_Heartbeat:
				c.heartbeat(w, msg.Heartbeat)
			case *pb.WorkerMessage_Result:
				c.deliver(w, msg.Result)
			}
		}
	}()

	select {
	case err := <-recvErr:
		if errors.Is(err, io.EOF) {
			return nil
		}
		reason = "WORKER_LOST"
		return err
	case err := <-sendErr:
		reason = "WORKER_LOST"
		return err
	case <-w.done:
		return status.Error(codes.Aborted, "session replaced by a newer connection")
	}
}

// tokenOK reports whether got matches the configured token. An empty
// configured token means the cluster is open.
func tokenOK(want, got string) bool {
	return want == "" || subtle.ConstantTimeCompare([]byte(want), []byte(got)) == 1
}
