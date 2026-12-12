package audit

import (
	"database/sql"
	"log"
	"sync"
	"sync/atomic"
	"time"
)

type operation func(*sql.Tx) (func(), error)
type job struct {
	run     operation
	barrier chan struct{}
}
type batchWriter struct {
	lastUS atomic.Int64
	mu     sync.RWMutex
	q      chan job
	done   chan struct{}
	id     atomic.Int64
}

func (w *batchWriter) nextID() int64 {
	for {
		n := w.id.Load()
		id := max(n+1, time.Now().UnixMicro())
		if w.id.CompareAndSwap(n, id) {
			return id
		}
	}
}
func (w *batchWriter) start(db *sql.DB) {
	w.q = make(chan job, 2048)
	w.done = make(chan struct{})
	q := w.q
	go func() {
		defer close(w.done)
		for first := range q {
			batch := []job{first}
			timer := time.NewTimer(100 * time.Millisecond)
		collect:
			for len(batch) < 32 && batch[len(batch)-1].barrier == nil {
				select {
				case op, ok := <-q:
					if !ok {
						break collect
					}
					batch = append(batch, op)
				case <-timer.C:
					break collect
				}
			}
			timer.Stop()
			start := time.Now()
			tx, err := db.Begin()
			var callbacks []func()
			if err == nil {
				for _, op := range batch {
					if op.run == nil {
						continue
					}
					cb, e := op.run(tx)
					if e != nil {
						log.Printf("audit write: %v", e)
					} else if cb != nil {
						callbacks = append(callbacks, cb)
					}
				}
				err = tx.Commit()
			}
			if err != nil {
				log.Printf("audit batch: %v", err)
			}
			w.lastUS.Store(time.Since(start).Microseconds())
			if err == nil {
				for _, cb := range callbacks {
					cb()
				}
			}
			if b := batch[len(batch)-1].barrier; b != nil {
				close(b)
			}
		}
	}()
}
func (w *batchWriter) enqueue(op operation) bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	select {
	case w.q <- job{run: op}:
		return true
	default:
		return false
	}
}
func (w *batchWriter) flush() {
	w.mu.RLock()
	defer w.mu.RUnlock()
	if w.q == nil {
		return
	}
	done := make(chan struct{})
	w.q <- job{barrier: done}
	<-done
}
func (w *batchWriter) stop() {
	w.mu.Lock()
	if w.q != nil {
		close(w.q)
		w.q = nil
	}
	w.mu.Unlock()
	<-w.done
}
