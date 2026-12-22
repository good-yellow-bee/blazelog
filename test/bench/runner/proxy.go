//go:build bench

package main

import (
	"net"
	"sync"
	"time"
)

// proxy is a TCP relay that can be cut, stalled or stopped after a number of bytes.
type proxy struct {
	addr, target string

	mu       sync.Mutex
	listener net.Listener
	conns    []net.Conn
	stalled  bool
	budget   int // client bytes still let through; negative: no limit
}

func newProxy(addr, target string) (*proxy, error) {
	p := &proxy{addr: addr, target: target, budget: -1}
	return p, p.open()
}

// open accepts connections again, without stall or limit.
func (p *proxy) open() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stalled, p.budget = false, -1
	if p.listener != nil {
		return nil
	}
	l, err := net.Listen("tcp", p.addr)
	if err != nil {
		return err
	}
	p.listener = l
	go p.accept(l)
	return nil
}

// cut refuses new connections and breaks the open ones.
func (p *proxy) cut() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.listener != nil {
		p.listener.Close()
		p.listener = nil
	}
	for _, c := range p.conns {
		c.Close()
	}
	p.conns = nil
}

// stall keeps connections open but passes nothing on, like a silent network.
func (p *proxy) stall(on bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stalled = on
}

// limit stalls the client side after n more bytes.
func (p *proxy) limit(n int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.budget = n
}

func (p *proxy) accept(l net.Listener) {
	for {
		client, err := l.Accept()
		if err != nil {
			return
		}
		upstream, err := net.Dial("tcp", p.target)
		if err != nil {
			client.Close()
			continue
		}
		p.mu.Lock()
		if p.listener != l { // cut while dialing
			client.Close()
			upstream.Close()
		} else {
			p.conns = append(p.conns, client, upstream)
			go p.pump(client, upstream, true)
			go p.pump(upstream, client, false)
		}
		p.mu.Unlock()
	}
}

func (p *proxy) pump(from, to net.Conn, fromClient bool) {
	defer from.Close()
	defer to.Close()
	buf := make([]byte, 32<<10)
	for {
		n, err := from.Read(buf)
		for sent := 0; sent < n; {
			k := p.allowed(n-sent, fromClient)
			if k == 0 {
				if p.closed(from) {
					return
				}
				time.Sleep(20 * time.Millisecond)
				continue
			}
			if _, err := to.Write(buf[sent : sent+k]); err != nil {
				return
			}
			sent += k
		}
		if err != nil {
			return
		}
	}
}

func (p *proxy) allowed(n int, fromClient bool) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stalled {
		return 0
	}
	if fromClient && p.budget >= 0 {
		n = min(n, p.budget)
		p.budget -= n
	}
	return n
}

// closed reports whether cut dropped the connection.
func (p *proxy) closed(c net.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, open := range p.conns {
		if open == c {
			return false
		}
	}
	return true
}
