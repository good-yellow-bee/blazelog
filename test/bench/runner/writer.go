//go:build bench

package main

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"
)

// format renders one entry of a log type, without the last line end.
type format func(id string, t time.Time) string

const trace = "Stack trace:\n#0 /srv/shop/a.php(12): foo('%[1]s')\n#1 /srv/shop/b.php(34): bar()\n#2 {main}"

const (
	monologTime = "2006-01-02T15:04:05.000000-07:00"
	symfonyTime = "2006-01-02 15:04:05"
	phpTime     = "02-Jan-2006 15:04:05"
	accessTime  = "02/Jan/2006:15:04:05 -0700"
)

func withTrace(head, id string) string { return head + "\n" + fmt.Sprintf(trace, id) }

var magento = magentoText("simple entry")

func magentoText(text string) format {
	return func(id string, t time.Time) string {
		return "[" + t.UTC().Format(monologTime) + "] main.ERROR: " + id + " " + text + " [] []"
	}
}

func magentoTrace(id string, t time.Time) string {
	return withTrace("["+t.UTC().Format(monologTime)+"] main.CRITICAL: "+id+" Exception: Zamówienie", id) + "\n  [] []"
}

func access(id string, t time.Time) string {
	return `192.0.2.4 - - [` + t.UTC().Format(accessTime) + `] "GET /` + id + ` HTTP/1.1" 500 12 "-" "UA"`
}

// writer appends to one log file through an open handle, as a program does.
type writer struct {
	e      *env
	path   string
	format format
	age    time.Duration // how old the entries claim to be
	mu     sync.Mutex
	f      *os.File
}

// writer opens a log file that gets Magento entries until its format is changed.
func (e *env) writer(name string) *writer {
	// Old entries show whether the stored time is the entry's own or that of its arrival.
	w := &writer{e: e, path: e.path(name), format: magento, age: 5 * time.Hour}
	w.reopen()
	return w
}

// reopen opens the path again, as a program does after rotation. The old handle is returned open.
func (w *writer) reopen() *os.File {
	f, err := os.OpenFile(w.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	check(err)
	w.mu.Lock()
	defer w.mu.Unlock()
	old := w.f
	w.f = f
	return old
}

func (w *writer) entry() string {
	t := time.Now().Add(-w.age)
	return w.format(w.e.cause(t), t) + "\n"
}

func (w *writer) raw(s string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, err := io.WriteString(w.f, s)
	check(err)
}

// write appends n entries, one write each.
func (w *writer) write(n int) {
	for range n {
		w.raw(w.entry())
	}
}

// burst appends n entries in a single write.
func (w *writer) burst(n int) {
	var b strings.Builder
	for range n {
		b.WriteString(w.entry())
	}
	w.raw(b.String())
}

// pace appends n entries at a steady rate per second.
func (w *writer) pace(n, rate int) {
	begin := time.Now()
	for i := range n {
		time.Sleep(time.Until(begin.Add(time.Duration(i) * time.Second / time.Duration(rate))))
		w.raw(w.entry())
	}
}

// background writes at a steady rate until the returned function is called.
func (w *writer) background(rate int) (stop func()) {
	quit, done := make(chan struct{}), make(chan any)
	go func() {
		defer func() { done <- recover() }()
		begin := time.Now()
		for i := 0; ; i++ {
			select {
			case <-quit:
				return
			case <-time.After(time.Until(begin.Add(time.Duration(i) * time.Second / time.Duration(rate)))):
				w.raw(w.entry())
			}
		}
	}()
	return func() {
		close(quit)
		if p := <-done; p != nil {
			panic(p)
		}
	}
}

// rename rotates the file as logrotate does with "create".
func (w *writer) rename(n int) (old *os.File) {
	check(os.Rename(w.path, fmt.Sprintf("%s.%d", w.path, n)))
	return w.reopen()
}

// copyTruncate rotates the file as logrotate does with "copytruncate".
func (w *writer) copyTruncate(n int) {
	data, err := os.ReadFile(w.path)
	check(err)
	check(os.WriteFile(fmt.Sprintf("%s.%d", w.path, n), data, 0o644))
	check(os.Truncate(w.path, 0))
}
