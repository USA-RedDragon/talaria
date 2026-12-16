package web

import (
	"context"
	"testing"
	"testing/synctest"
)

// Leaving the last stream of a topic waits for the topic's producer to
// return, so nothing the producer does (store reads) outlives the server
// that owned the stream.
func TestPushLeaveWaitsForProducer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var bus pushBus
		cancelled := make(chan struct{})
		gate := make(chan struct{})
		leave := bus.join("k", newPushSub(), func(ctx context.Context, _ func(pushMsg)) {
			<-ctx.Done()
			close(cancelled)
			<-gate // the producer is still finishing a read
		})
		left := make(chan struct{})
		go func() {
			leave()
			close(left)
		}()
		<-cancelled
		synctest.Wait()
		select {
		case <-left:
			t.Fatal("leave returned while the producer still ran")
		default:
		}
		close(gate)
		<-left
	})
}
