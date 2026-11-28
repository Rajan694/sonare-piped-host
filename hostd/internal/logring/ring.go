// Package logring keeps the last lines a part wrote, for the dashboard and `sonare-hostd logs`,
// and optionally tees them to a size-capped file.
package logring

import (
	"bytes"
	"io"
	"os"
	"sync"
	"time"
)

type Line struct {
	At   time.Time `json:"at"`
	Text string    `json:"text"`
}

// Ring is an io.Writer that splits writes into lines and keeps the newest Max of them.
type Ring struct {
	Max int

	mu      sync.Mutex
	lines   []Line
	partial []byte
	file    *os.File
	path    string
	written int64
	maxFile int64
}

// New keeps max lines in memory and, when path is set, appends to that file, rotating it to
// path+".1" once it passes maxFile bytes.
func New(max int, path string, maxFile int64) *Ring {
	r := &Ring{Max: max, path: path, maxFile: maxFile}
	if path != "" {
		r.openFile()
	}
	return r
}

func (r *Ring) openFile() {
	f, err := os.OpenFile(r.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	if st, err := f.Stat(); err == nil {
		r.written = st.Size()
	}
	r.file = f
}

func (r *Ring) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.file != nil {
		n, _ := r.file.Write(p)
		r.written += int64(n)
		if r.maxFile > 0 && r.written > r.maxFile {
			r.file.Close()
			os.Rename(r.path, r.path+".1")
			r.openFile()
		}
	}
	data := append(r.partial, p...)
	for {
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			break
		}
		r.add(string(bytes.TrimRight(data[:i], "\r")))
		data = data[i+1:]
	}
	if len(data) > 4096 { // a runaway line without a newline
		r.add(string(data))
		data = nil
	}
	r.partial = append(r.partial[:0], data...)
	return len(p), nil
}

func (r *Ring) add(s string) {
	r.lines = append(r.lines, Line{At: time.Now(), Text: s})
	if over := len(r.lines) - r.Max; over > 0 {
		r.lines = append(r.lines[:0], r.lines[over:]...)
	}
}

// Printf-style convenience for hostd's own messages.
func (r *Ring) Log(s string) {
	io.WriteString(r, time.Now().Format("15:04:05 ")+s+"\n")
}

// Tail returns up to n of the newest lines.
func (r *Ring) Tail(n int) []Line {
	r.mu.Lock()
	defer r.mu.Unlock()
	if n <= 0 || n > len(r.lines) {
		n = len(r.lines)
	}
	return append([]Line(nil), r.lines[len(r.lines)-n:]...)
}
