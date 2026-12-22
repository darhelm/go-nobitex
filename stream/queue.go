package stream

import "sync"

// queue runs the callbacks of the user one after the other. The library waits for
// its own callbacks while it handles replies of the server, so a slow callback of
// the user must not run there.
type queue struct {
	limit int // of waiting messages

	mu       sync.Mutex
	room     *sync.Cond // a waiting push may go on
	calls    []call
	messages int  // in calls
	running  bool // a goroutine works on calls
	finished bool // the last call was added
	closed   bool
}

type call struct {
	run     func()
	sub     *Subscription // drop the call after its Unsubscribe
	message bool          // wait while the queue is full
	last    bool          // accept no calls after this one
}

func newQueue(limit int) *queue {
	q := &queue{limit: limit}
	q.room = sync.NewCond(&q.mu)
	return q
}

func (q *queue) push(c call) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for c.message && q.messages >= q.limit && !q.drops(c) {
		q.room.Wait()
	}
	if q.finished {
		return
	}
	q.calls = append(q.calls, c)
	q.finished = c.last
	if c.message {
		q.messages++
	}
	if !q.running {
		q.running = true
		go q.work()
	}
}

// work ends when the queue is empty. The lock is not held during a call, but it
// makes the decision to start one atomic with close and end.
func (q *queue) work() {
	done := false
	defer func() {
		if !done { // a callback ended the goroutine with runtime.Goexit
			go q.work()
		}
	}()
	q.mu.Lock()
	for len(q.calls) > 0 {
		c := q.calls[0]
		q.calls[0] = call{}
		q.calls = q.calls[1:]
		if c.message {
			q.messages--
			q.room.Broadcast()
		}
		if q.drops(c) {
			continue
		}
		q.mu.Unlock()
		c.run()
		q.mu.Lock()
	}
	q.running = false
	done = true
	q.mu.Unlock()
}

func (q *queue) drops(c call) bool { return q.closed || c.sub != nil && c.sub.ended }

// close drops all calls that have not started.
func (q *queue) close() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.closed = true
	q.room.Broadcast()
}

// end drops all calls of s that have not started.
func (q *queue) end(s *Subscription) {
	q.mu.Lock()
	defer q.mu.Unlock()
	s.ended = true
	q.room.Broadcast()
}
