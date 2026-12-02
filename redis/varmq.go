package durable

import (
	"errors"

	"github.com/goptics/redisq"
	"github.com/goptics/varmq"
)

const varmqKey = "bench"

// varmqProducer only enqueues: varmq.NewQueue over a redisq queue, no worker.
// Each Add marshals the job and runs one push script that wakes an idle
// consumer. No job ID (opt-in), so no outcome watch and no record.
func varmqProducer(url string) (enqueueFunc, func()) {
	qs := redisq.New(withPoolSize(url, poolSize(0)))
	rq := qs.NewQueue(varmqKey)
	q := varmq.NewQueue[payload](rq)

	return func(p payload) error {
			if _, ok := q.Add(p); !ok {
				return errors.New("varmq: queue refused the job")
			}

			return nil
		}, func() {
			_ = q.Close() // closes rq
			_ = qs.Close()
		}
}

// varmqConsumer binds a worker to the redisq queue with WithQueue, which sees
// shared storage and binds it durable. No enqueue: the producer is separate
// and the wake on this instance's own channel is what wakes it.
// WaitAndStop lets the last acks finish before the client closes.
func varmqConsumer(url string, workers int, h handler) (enqueueFunc, func()) {
	qs := redisq.New(withPoolSize(url, poolSize(workers)))
	rq := qs.NewQueue(varmqKey)

	w := varmq.NewWorker(func(j varmq.Job[payload]) { h(j.Data()) }, workers)
	q := w.WithQueue(rq)

	return nil, func() {
		_ = w.WaitAndStop()
		_ = q.Close()
		_ = qs.Close()
	}
}
