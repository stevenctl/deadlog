package deadlog

import (
	"bytes"
	"math/rand/v2"
	"runtime"
	"strconv"
	"sync"
)

// Mutex is a logged wrapper around sync.RWMutex.
// It can be used as a drop-in replacement for both sync.Mutex and sync.RWMutex.
//
// The zero value is ready to use, just like the zero value of sync.Mutex.
// It uses the package defaults (JSON to stdout unless changed with
// SetDefaults). Use New to configure an individual Mutex.
//
// Every lock operation (Lock/Unlock, RLock/RUnlock, LockFunc, RLockFunc)
// emits correlated START, ACQUIRED and RELEASED events, so the analyzer can
// report both goroutines stuck waiting and locks that were never released.
type Mutex struct {
	mu  sync.RWMutex
	cfg config // per-mutex overrides of the package defaults

	// Current write-lock holder. Only accessed while mu is write-locked.
	writeID   int
	writeName string

	// Current read-lock holders.
	readersMu sync.Mutex
	readers   []readHold
}

type readHold struct {
	id   int
	name string
	goid uint64
}

// New creates a new logged Mutex with the given options.
func New(opts ...Option) *Mutex {
	m := &Mutex{}
	for _, opt := range opts {
		opt(&m.cfg)
	}
	return m
}

// config returns this mutex's settings merged with the package defaults.
func (m *Mutex) config() config {
	return m.cfg.merge(defaults.Load())
}

// emit logs an event. skip is the number of deadlog frames between emit's
// caller and user code (1 when called directly from an exported method).
func (m *Mutex) emit(skip int, typ, state string, id int, name string) {
	cfg := m.config()
	logFunc := cfg.logFunc
	if !cfg.logSet {
		logFunc = DefaultLogger
	}
	if logFunc == nil {
		return // explicitly disabled with WithLogger(nil)
	}
	trace := ""
	if cfg.traceDepth > 0 {
		// 0 = runtime.Callers, 1 = getCallerChain, 2 = emit, 3.. = deadlog frames
		trace = getCallerChain(3+skip, cfg.traceDepth)
	}
	logFunc(newEvent(typ, state, name, id, trace))
}

func applyLockOpts(name string, opts []LockOpt) string {
	lo := lockOpts{name: name}
	for _, opt := range opts {
		opt(&lo)
	}
	return lo.name
}

func newID() int {
	return rand.IntN(9999999)
}

// Lock acquires the write lock.
// The matching Unlock emits a correlated RELEASED event.
func (m *Mutex) Lock() {
	m.lock(1, m.config().name)
}

// Unlock releases the write lock.
func (m *Mutex) Unlock() {
	m.unlock(1)
}

// LockFunc acquires the write lock and returns an unlock function.
// It is equivalent to calling Lock and later Unlock, but accepts per-call
// options such as WithLockName.
func (m *Mutex) LockFunc(opts ...LockOpt) func() {
	m.lock(1, applyLockOpts(m.config().name, opts))
	return func() { m.unlock(1) }
}

func (m *Mutex) lock(skip int, name string) {
	id := newID()
	m.emit(skip+1, "LOCK", "START", id, name)
	m.mu.Lock()
	m.writeID, m.writeName = id, name
	m.emit(skip+1, "LOCK", "ACQUIRED", id, name)
}

func (m *Mutex) unlock(skip int) {
	id, name := m.writeID, m.writeName
	m.writeID, m.writeName = 0, ""
	m.emit(skip+1, "LOCK", "RELEASED", id, name)
	m.mu.Unlock()
}

// RLock acquires a read lock.
// The matching RUnlock emits a correlated RELEASED event.
func (m *Mutex) RLock() {
	m.rlock(1, m.config().name)
}

// RUnlock releases a read lock.
//
// The RELEASED event is correlated with a read lock held by the calling
// goroutine. If the calling goroutine holds none (the read lock was taken
// on another goroutine), the most recently acquired read lock is used.
func (m *Mutex) RUnlock() {
	m.readersMu.Lock()
	idx := -1
	if len(m.readers) > 0 {
		idx = len(m.readers) - 1
		gid := goid()
		for i := len(m.readers) - 1; i >= 0; i-- {
			if m.readers[i].goid == gid {
				idx = i
				break
			}
		}
	}
	m.runlock(1, idx)
}

// RLockFunc acquires a read lock and returns an unlock function.
// It is equivalent to calling RLock and later RUnlock, but accepts per-call
// options such as WithLockName, and always correlates the RELEASED event
// with this exact acquisition.
func (m *Mutex) RLockFunc(opts ...LockOpt) func() {
	id := m.rlock(1, applyLockOpts(m.config().name, opts))
	return func() {
		m.readersMu.Lock()
		idx := -1
		for i, r := range m.readers {
			if r.id == id {
				idx = i
				break
			}
		}
		m.runlock(1, idx)
	}
}

func (m *Mutex) rlock(skip int, name string) int {
	id := newID()
	m.emit(skip+1, "RLOCK", "START", id, name)
	m.mu.RLock()
	m.readersMu.Lock()
	m.readers = append(m.readers, readHold{id: id, name: name, goid: goid()})
	m.readersMu.Unlock()
	m.emit(skip+1, "RLOCK", "ACQUIRED", id, name)
	return id
}

// runlock must be called with readersMu held; it releases it.
func (m *Mutex) runlock(skip, idx int) {
	var hold readHold
	found := idx >= 0
	if found {
		hold = m.readers[idx]
		m.readers = append(m.readers[:idx], m.readers[idx+1:]...)
	}
	m.readersMu.Unlock()
	if found {
		m.emit(skip+1, "RLOCK", "RELEASED", hold.id, hold.name)
	}
	m.mu.RUnlock()
}

// goid returns the current goroutine's ID, parsed from the stack header
// ("goroutine 123 [running]:"). Used only to correlate RLock with RUnlock.
func goid() uint64 {
	var buf [64]byte
	b := buf[:runtime.Stack(buf[:], false)]
	b = bytes.TrimPrefix(b, []byte("goroutine "))
	if i := bytes.IndexByte(b, ' '); i >= 0 {
		b = b[:i]
	}
	id, _ := strconv.ParseUint(string(b), 10, 64)
	return id
}
