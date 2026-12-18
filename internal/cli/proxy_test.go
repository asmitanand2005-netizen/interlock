package cli

import (
	"encoding/binary"
	"io"
	"net"
	"net/url"
	"strings"
	"sync"
	"testing"
)

// proxy forwards TCP connections to PostgreSQL and remembers which
// databases its clients opened. Cutting it closes every connection at once,
// which a client sees exactly as the server dying mid-run.
type proxy struct {
	ln       net.Listener
	target   string
	mu       sync.Mutex
	conns    map[net.Conn]bool
	dbs      map[string]bool
	cut      bool
	wg       sync.WaitGroup
	accepted int
}

func newProxy(t *testing.T, dsn string) (*proxy, string) {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &proxy{ln: ln, target: u.Host, conns: map[net.Conn]bool{}, dbs: map[string]bool{}}
	p.wg.Add(1)
	go p.serve()
	t.Cleanup(p.close)
	u.Host = ln.Addr().String()
	return p, u.String()
}

func (p *proxy) serve() {
	defer p.wg.Done()
	for {
		c, err := p.ln.Accept()
		if err != nil {
			return
		}
		p.wg.Add(1)
		go p.forward(c)
	}
}

func (p *proxy) forward(c net.Conn) {
	defer p.wg.Done()
	s, err := net.Dial("tcp", p.target)
	if err != nil {
		_ = c.Close()
		return
	}
	p.mu.Lock()
	if p.cut {
		p.mu.Unlock()
		_ = c.Close()
		_ = s.Close()
		return
	}
	p.conns[c], p.conns[s] = true, true
	p.accepted++
	p.mu.Unlock()
	// The startup message comes first: length, protocol, then key\0value\0
	// pairs, one of them "database".
	if db := p.startup(c, s); db != "" {
		p.mu.Lock()
		p.dbs[db] = true
		p.mu.Unlock()
	}
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(s, c); done <- struct{}{} }()
	go func() { _, _ = io.Copy(c, s); done <- struct{}{} }()
	<-done
	_ = c.Close()
	_ = s.Close()
	<-done
	p.mu.Lock()
	delete(p.conns, c)
	delete(p.conns, s)
	p.mu.Unlock()
}

func (p *proxy) startup(c, s net.Conn) string {
	var n [4]byte
	if _, err := io.ReadFull(c, n[:]); err != nil {
		return ""
	}
	size := binary.BigEndian.Uint32(n[:])
	if size < 8 || size > 1<<16 {
		return ""
	}
	body := make([]byte, size-4)
	if _, err := io.ReadFull(c, body); err != nil {
		return ""
	}
	if _, err := s.Write(append(n[:], body...)); err != nil {
		return ""
	}
	fields := strings.Split(string(body[4:]), "\x00")
	for i := 0; i+1 < len(fields); i += 2 {
		if fields[i] == "database" {
			return fields[i+1]
		}
	}
	return ""
}

// cutAll closes every connection and refuses new ones.
func (p *proxy) cutAll() {
	p.mu.Lock()
	p.cut = true
	for c := range p.conns {
		_ = c.Close()
	}
	p.mu.Unlock()
}

// open is the number of client connections still open.
func (p *proxy) open() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.conns) / 2
}

// databases lists the interlock databases clients opened.
func (p *proxy) databases() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for db := range p.dbs {
		if strings.HasPrefix(db, "interlock_tpl_") {
			out = append(out, db)
		}
	}
	return out
}

func (p *proxy) close() {
	_ = p.ln.Close()
	p.cutAll()
	p.wg.Wait()
}
