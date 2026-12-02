package deadlog

import "sync/atomic"

// config holds logging settings. Each field has a "set" flag so a Mutex can
// override only some settings and inherit the rest from the package defaults.
type config struct {
	name    string
	nameSet bool

	logFunc LogFunc
	logSet  bool

	traceDepth int
	traceSet   bool
}

// merge returns c with any unset fields taken from base.
func (c config) merge(base *config) config {
	if !c.nameSet {
		c.name, c.nameSet = base.name, base.nameSet
	}
	if !c.logSet {
		c.logFunc, c.logSet = base.logFunc, base.logSet
	}
	if !c.traceSet {
		c.traceDepth, c.traceSet = base.traceDepth, base.traceSet
	}
	return c
}

var defaults atomic.Pointer[config]

func init() {
	defaults.Store(&config{})
}

// SetDefaults sets package-level options used by every Mutex, including
// zero-value Mutexes, for any option the Mutex did not set itself via New.
// Defaults are resolved each time an event is logged, so they apply to
// Mutexes created before SetDefaults is called.
//
// Each call applies opts on top of the current defaults. It is safe to call
// concurrently with lock operations.
//
//	func main() {
//	    deadlog.SetDefaults(deadlog.WithLogger(myLogger), deadlog.WithTrace(3))
//	    ...
//	}
func SetDefaults(opts ...Option) {
	for {
		cur := defaults.Load()
		next := *cur
		for _, opt := range opts {
			opt(&next)
		}
		if defaults.CompareAndSwap(cur, &next) {
			return
		}
	}
}

// ResetDefaults restores the package-level defaults to their initial state:
// JSON to stdout, no name, no stack traces.
func ResetDefaults() {
	defaults.Store(&config{})
}

// Option configures a Mutex (via New) or the package defaults (via SetDefaults).
type Option func(*config)

// WithName sets an identifier for this mutex instance.
func WithName(name string) Option {
	return func(c *config) {
		c.name, c.nameSet = name, true
	}
}

// WithLogger sets a custom logging function.
// Default is DefaultLogger which writes JSON to stdout.
// Passing nil disables logging.
func WithLogger(fn LogFunc) Option {
	return func(c *config) {
		c.logFunc, c.logSet = fn, true
	}
}

// WithTrace enables stack trace logging with the specified depth.
// A depth of 0 disables stack traces (default).
func WithTrace(depth int) Option {
	return func(c *config) {
		c.traceDepth, c.traceSet = depth, true
	}
}

// lockOpts holds per-call options for LockFunc/RLockFunc.
type lockOpts struct {
	name string
}

// LockOpt configures a single LockFunc or RLockFunc call.
type LockOpt func(*lockOpts)

// WithLockName sets a name for this specific lock operation,
// overriding the mutex-level name for the emitted events.
func WithLockName(name string) LockOpt {
	return func(o *lockOpts) {
		o.name = name
	}
}
