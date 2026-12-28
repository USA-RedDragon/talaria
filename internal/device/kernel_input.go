package device

import (
	"encoding/json"
	"io"
	"sync"

	"github.com/USA-RedDragon/talaria/internal/executor"
	"github.com/USA-RedDragon/talaria/protocol"
)

const (
	kernelQueueBytes  = 2 * protocol.MaxKernelInput
	kernelQueueFrames = 8
)

type kernelInput struct {
	mu      sync.Mutex
	leg     *session
	proc    *executor.Process
	wake    chan struct{}
	queue   []string
	bytes   int
	closed  bool
	failure string
}

func (k *kernelInput) setLeg(s *session) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if !k.closed {
		k.leg = s
	}
}

func (k *kernelInput) notify() {
	select {
	case k.wake <- struct{}{}:
	default:
	}
}

func (k *kernelInput) closeLocked() {
	k.closed = true
	k.leg = nil
	k.queue = nil
	k.notify()
}

func (k *kernelInput) stop() *executor.Process {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.closeLocked()
	return k.proc
}

func (k *kernelInput) finish() string {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.closeLocked()
	k.proc = nil
	return k.failure
}

func (k *kernelInput) enqueue(s *session, data string) *executor.Process {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.closed || k.leg != s || data == "" {
		return nil
	}
	switch {
	case len(data) > protocol.MaxKernelInput:
		k.failure = "kernel input frame exceeds 4 MiB"
	case len(k.queue) >= kernelQueueFrames || k.bytes+len(data) > kernelQueueBytes:
		k.failure = "kernel input queue overflow"
	default:
		k.queue = append(k.queue, data)
		k.bytes += len(data)
		k.notify()
		return nil
	}
	k.closeLocked()
	return k.proc
}

func (k *kernelInput) writeLoop(pipe io.Writer) {
	for {
		k.mu.Lock()
		if k.closed {
			k.mu.Unlock()
			return
		}
		if len(k.queue) == 0 {
			k.mu.Unlock()
			<-k.wake
			continue
		}
		data := k.queue[0]
		k.queue[0] = ""
		k.queue = k.queue[1:]
		k.mu.Unlock()
		if _, err := io.WriteString(pipe, data); err != nil {
			k.stop()
			return
		}
		k.mu.Lock()
		k.bytes -= len(data)
		k.mu.Unlock()
	}
}

func (s *session) receiveKernelInput(data []byte) {
	if !s.kernelInput {
		return
	}
	var req protocol.KernelInput
	if json.Unmarshal(data, &req) != nil || req.ID == "" {
		return
	}
	s.c.mu.Lock()
	cmd := s.c.cmds[req.ID]
	s.c.mu.Unlock()
	if cmd == nil || cmd.kernel == nil {
		return
	}
	if p := cmd.kernel.enqueue(s, req.Data); p != nil {
		s.c.wg.Go(p.Kill)
	}
}
