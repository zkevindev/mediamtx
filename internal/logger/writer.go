package logger

// Writer is an object that provides a log method.
type Writer interface {
	Log(Level, string, ...any)
}

// LevelChecker is optionally implemented by Writers that expose level filtering.
type LevelChecker interface {
	LogLevelEnabled(Level) bool
}

// ParentProvider is optionally implemented by Writers that delegate to a parent Writer.
type ParentProvider interface {
	LogParent() Writer
}

// Enabled reports whether w accepts log entries at level.
// Writers that do not expose their log level conservatively return true.
func Enabled(w Writer, level Level) bool {
	for cur := w; cur != nil; {
		if c, ok := cur.(LevelChecker); ok {
			return c.LogLevelEnabled(level)
		}
		p, ok := cur.(ParentProvider)
		if !ok {
			return true
		}
		cur = p.LogParent()
	}
	return true
}

// InlineWriter is a Writer that can be created inline.
type InlineWriter struct {
	Parent Writer
	Prefix string
}

// Log implements Writer.
func (w *InlineWriter) Log(level Level, msg string, args ...any) {
	w.Parent.Log(level, w.Prefix+" "+msg, args...)
}

// LogParent implements ParentProvider.
func (w *InlineWriter) LogParent() Writer {
	return w.Parent
}
