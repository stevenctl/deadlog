package deadlog

import (
	"bytes"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"
)

func collectEvents(buf *bytes.Buffer) []Event {
	var events []Event
	dec := json.NewDecoder(buf)
	for dec.More() {
		var e Event
		if err := dec.Decode(&e); err != nil {
			break
		}
		events = append(events, e)
	}
	return events
}

func TestMutex_BasicLockUnlock(t *testing.T) {
	var buf bytes.Buffer
	m := New(WithLogger(WriterLogger(&buf)))

	m.Lock()
	m.Unlock()

	events := collectEvents(&buf)
	assertLifecycle(t, events, "LOCK")
}

// assertLifecycle checks events are START, ACQUIRED, RELEASED of typ with one shared ID.
func assertLifecycle(t *testing.T, events []Event, typ string) {
	t.Helper()
	if len(events) != 3 {
		t.Fatalf("expected 3 events, got %d: %+v", len(events), events)
	}
	for i, state := range []string{"START", "ACQUIRED", "RELEASED"} {
		if events[i].Type != typ || events[i].State != state {
			t.Errorf("event %d should be %s %s, got %s %s", i, typ, state, events[i].Type, events[i].State)
		}
		if events[i].ID != events[0].ID {
			t.Errorf("event %d ID %d does not match %d", i, events[i].ID, events[0].ID)
		}
	}
}

func TestMutex_LockFunc(t *testing.T) {
	var buf bytes.Buffer
	m := New(WithLogger(WriterLogger(&buf)))

	unlock := m.LockFunc()
	unlock()

	events := collectEvents(&buf)
	if len(events) != 3 {
		t.Fatalf("expected 3 events, got %d", len(events))
	}
	if events[2].State != "RELEASED" {
		t.Errorf("third event should be RELEASED, got %s", events[2].State)
	}
	// All three should have same correlation ID
	if events[0].ID != events[1].ID || events[1].ID != events[2].ID {
		t.Errorf("all events should have same ID: %d, %d, %d", events[0].ID, events[1].ID, events[2].ID)
	}
}

func TestMutex_RLock(t *testing.T) {
	var buf bytes.Buffer
	m := New(WithLogger(WriterLogger(&buf)))

	m.RLock()
	m.RUnlock()

	events := collectEvents(&buf)
	assertLifecycle(t, events, "RLOCK")
}

func TestMutex_ZeroValue(t *testing.T) {
	// The zero value must be usable, like sync.Mutex.
	var m Mutex
	m.Lock()
	m.Unlock()
	m.RLock()
	m.RUnlock()
}

func TestMutex_EmbeddedZeroValue(t *testing.T) {
	type state struct {
		mu    Mutex
		count int
	}
	var s state
	s.mu.cfg.logFunc, s.mu.cfg.logSet = func(Event) {}, true // keep test output quiet
	s.mu.Lock()
	s.count++
	s.mu.Unlock()
}

func TestMutex_LockFuncThenUnlock(t *testing.T) {
	var buf bytes.Buffer
	m := New(WithLogger(WriterLogger(&buf)))

	// Mixing LockFunc with a plain Unlock still correlates.
	_ = m.LockFunc(WithLockName("named"))
	m.Unlock()

	events := collectEvents(&buf)
	assertLifecycle(t, events, "LOCK")
	if events[2].Name != "named" {
		t.Errorf("RELEASED should carry per-call name, got %q", events[2].Name)
	}
}

func TestMutex_RUnlockCorrelatesByGoroutine(t *testing.T) {
	var buf bytes.Buffer
	var bufMu sync.Mutex
	m := New(WithLogger(func(e Event) {
		bufMu.Lock()
		defer bufMu.Unlock()
		WriterLogger(&buf)(e)
	}))

	// Main goroutine holds a read lock throughout.
	m.RLock()

	// Other goroutines RLock and RUnlock; each must release its own ID,
	// never the main goroutine's.
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m.RLock()
			time.Sleep(time.Millisecond)
			m.RUnlock()
		}()
	}
	wg.Wait()

	bufMu.Lock()
	events := collectEvents(bytes.NewBuffer(buf.Bytes()))
	bufMu.Unlock()

	acquired := map[int]bool{}
	released := map[int]bool{}
	for _, e := range events {
		switch e.State {
		case "ACQUIRED":
			acquired[e.ID] = true
		case "RELEASED":
			if !acquired[e.ID] {
				t.Errorf("RELEASED for unknown ID %d", e.ID)
			}
			released[e.ID] = true
		}
	}
	mainID := events[0].ID
	if released[mainID] {
		t.Errorf("main goroutine's read lock %d was released by another goroutine", mainID)
	}
	if len(released) != 20 {
		t.Errorf("expected 20 releases, got %d", len(released))
	}

	m.RUnlock()
}

func TestMutex_RUnlockOnOtherGoroutine(t *testing.T) {
	var buf bytes.Buffer
	m := New(WithLogger(WriterLogger(&buf)))

	// sync.RWMutex allows RUnlock on a different goroutine than RLock.
	m.RLock()
	done := make(chan struct{})
	go func() {
		m.RUnlock()
		close(done)
	}()
	<-done

	assertLifecycle(t, collectEvents(&buf), "RLOCK")
}

func TestMutex_RLockFunc(t *testing.T) {
	var buf bytes.Buffer
	m := New(WithLogger(WriterLogger(&buf)))

	unlock := m.RLockFunc()
	unlock()

	events := collectEvents(&buf)
	if len(events) != 3 {
		t.Fatalf("expected 3 events, got %d", len(events))
	}
	if events[2].Type != "RLOCK" || events[2].State != "RELEASED" {
		t.Errorf("third event should be RLOCK RELEASED")
	}
}

func TestMutex_WithName(t *testing.T) {
	var buf bytes.Buffer
	m := New(WithName("test-mutex"), WithLogger(WriterLogger(&buf)))

	m.Lock()
	m.Unlock()

	events := collectEvents(&buf)
	for _, e := range events {
		if e.Name != "test-mutex" {
			t.Errorf("expected name 'test-mutex', got %q", e.Name)
		}
	}
}

func TestMutex_WithTrace(t *testing.T) {
	var buf bytes.Buffer
	m := New(WithTrace(1), WithLogger(WriterLogger(&buf)))

	m.Lock()
	m.Unlock()
	unlock := m.LockFunc()
	unlock()
	m.RLock()
	m.RUnlock()
	runlock := m.RLockFunc()
	runlock()

	events := collectEvents(&buf)
	if len(events) != 12 {
		t.Fatalf("expected 12 events, got %d", len(events))
	}
	for _, e := range events {
		// The single frame should be this test function, not deadlog internals.
		if !strings.HasPrefix(e.Trace, "TestMutex_WithTrace:") {
			t.Errorf("%s %s: trace should point at caller, got %q", e.Type, e.State, e.Trace)
		}
	}
}

func TestMutex_LockFunc_WithLockName(t *testing.T) {
	var buf bytes.Buffer
	m := New(WithName("base"), WithLogger(WriterLogger(&buf)))

	unlock := m.LockFunc(WithLockName("custom-write"))
	unlock()

	events := collectEvents(&buf)
	if len(events) != 3 {
		t.Fatalf("expected 3 events, got %d", len(events))
	}
	for _, e := range events {
		if e.Name != "custom-write" {
			t.Errorf("expected name 'custom-write', got %q", e.Name)
		}
	}
}

func TestMutex_RLockFunc_WithLockName(t *testing.T) {
	var buf bytes.Buffer
	m := New(WithName("base"), WithLogger(WriterLogger(&buf)))

	unlock := m.RLockFunc(WithLockName("custom-read"))
	unlock()

	events := collectEvents(&buf)
	if len(events) != 3 {
		t.Fatalf("expected 3 events, got %d", len(events))
	}
	for _, e := range events {
		if e.Name != "custom-read" {
			t.Errorf("expected name 'custom-read', got %q", e.Name)
		}
	}
}

func TestMutex_LockFunc_NoOpts_UsesMutexName(t *testing.T) {
	var buf bytes.Buffer
	m := New(WithName("mutex-level"), WithLogger(WriterLogger(&buf)))

	unlock := m.LockFunc()
	unlock()

	events := collectEvents(&buf)
	for _, e := range events {
		if e.Name != "mutex-level" {
			t.Errorf("expected name 'mutex-level', got %q", e.Name)
		}
	}
}

func TestMutex_ConcurrentReaders(t *testing.T) {
	m := New(WithLogger(nil)) // disable logging for this test

	var wg sync.WaitGroup
	readers := 10
	readCount := 0
	var countMu sync.Mutex

	// Start multiple readers
	for i := 0; i < readers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m.RLock()
			countMu.Lock()
			readCount++
			countMu.Unlock()
			time.Sleep(10 * time.Millisecond)
			m.RUnlock()
		}()
	}

	wg.Wait()
	if readCount != readers {
		t.Errorf("expected %d readers, got %d", readers, readCount)
	}
}

func TestMutex_WriterExcludesReaders(t *testing.T) {
	m := New(WithLogger(nil))

	m.Lock() // acquire write lock

	readerStarted := make(chan struct{})
	readerDone := make(chan struct{})

	go func() {
		close(readerStarted)
		m.RLock() // should block
		m.RUnlock()
		close(readerDone)
	}()

	<-readerStarted
	// Give reader time to attempt lock
	time.Sleep(50 * time.Millisecond)

	select {
	case <-readerDone:
		t.Error("reader should be blocked while writer holds lock")
	default:
		// expected
	}

	m.Unlock()

	select {
	case <-readerDone:
		// expected
	case <-time.After(time.Second):
		t.Error("reader should complete after writer releases")
	}
}

func TestMutex_MutualExclusion(t *testing.T) {
	m := New(WithLogger(nil))

	var wg sync.WaitGroup
	counter := 0
	iterations := 100

	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < iterations; j++ {
				m.Lock()
				counter++
				m.Unlock()
			}
		}()
	}

	wg.Wait()
	if counter != 10*iterations {
		t.Errorf("expected %d, got %d (race condition)", 10*iterations, counter)
	}
}

func TestMutex_JSONFormat(t *testing.T) {
	var buf bytes.Buffer
	m := New(WithName("json-test"), WithLogger(WriterLogger(&buf)))

	m.Lock()
	m.Unlock()

	// Verify we can parse each line as JSON
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	for i, line := range lines {
		var e Event
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Errorf("line %d is not valid JSON: %v", i, err)
		}
		if e.Ts == 0 {
			t.Errorf("timestamp should be set")
		}
	}
}

func TestMutex_Timestamp(t *testing.T) {
	var buf bytes.Buffer
	m := New(WithLogger(WriterLogger(&buf)))

	before := time.Now().UnixNano()
	m.Lock()
	m.Unlock()
	after := time.Now().UnixNano()

	events := collectEvents(&buf)
	for _, e := range events {
		if e.Ts < before || e.Ts > after {
			t.Errorf("timestamp %d out of range [%d, %d]", e.Ts, before, after)
		}
	}
}

func TestSetDefaults(t *testing.T) {
	t.Cleanup(ResetDefaults)

	// Created before SetDefaults: must still pick up the defaults.
	var zero Mutex
	named := New(WithName("own-name"))

	var buf bytes.Buffer
	SetDefaults(WithLogger(WriterLogger(&buf)), WithName("default-name"))
	SetDefaults(WithTrace(1)) // layers on top, keeps the logger

	zero.Lock()
	zero.Unlock()
	named.Lock()
	named.Unlock()

	events := collectEvents(&buf)
	if len(events) != 6 {
		t.Fatalf("expected 6 events, got %d", len(events))
	}
	for i, e := range events {
		want := "default-name"
		if i >= 3 {
			want = "own-name"
		}
		if e.Name != want {
			t.Errorf("event %d: expected name %q, got %q", i, want, e.Name)
		}
		if !strings.HasPrefix(e.Trace, "TestSetDefaults:") {
			t.Errorf("event %d: expected trace from default, got %q", i, e.Trace)
		}
	}
}

func TestSetDefaults_MutexOverrides(t *testing.T) {
	t.Cleanup(ResetDefaults)

	var defaultBuf, ownBuf bytes.Buffer
	SetDefaults(WithLogger(WriterLogger(&defaultBuf)))

	own := New(WithLogger(WriterLogger(&ownBuf)))
	silent := New(WithLogger(nil))
	own.Lock()
	own.Unlock()
	silent.Lock()
	silent.Unlock()

	if defaultBuf.Len() != 0 {
		t.Errorf("default logger should not be used: %s", defaultBuf.String())
	}
	if n := len(collectEvents(&ownBuf)); n != 3 {
		t.Errorf("expected 3 events on own logger, got %d", n)
	}
}

func TestSetDefaults_DisableAll(t *testing.T) {
	t.Cleanup(ResetDefaults)

	var buf bytes.Buffer
	m := New(WithName("x")) // no logger of its own
	SetDefaults(WithLogger(WriterLogger(&buf)))
	SetDefaults(WithLogger(nil)) // overrides the logger set above
	m.Lock()
	m.Unlock()
	if buf.Len() != 0 {
		t.Errorf("expected no output")
	}
}
