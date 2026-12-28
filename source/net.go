package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// ---- Ворота: один порт и для игры, и для страницы друга ----
// Клиент Minecraft никогда не начинает с "GET ", поэтому первые байты различают гостей.

type gateway struct {
	ln     net.Listener
	port   int
	target string
	web    chan net.Conn
	done   chan struct{}
	once   sync.Once
	mu     sync.Mutex
	conns  map[net.Conn]bool
	perIP  map[string]int
	open   int
	tokens float64
	last   time.Time
}

// Пределы, чтобы поток мусорных подключений не положил сервер и домашний интернет.
const (
	maxOpen  = 160 // всего одновременно
	maxPerIP = 24  // с одного адреса; туннель приходит с localhost, на него этот предел не действует
	perSec   = 15  // новых подключений в секунду
	burst    = 60
)

func (g *gateway) admit(ip string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	g.tokens = min(burst, g.tokens+now.Sub(g.last).Seconds()*perSec)
	g.last = now
	local := ip == "127.0.0.1" || ip == "::1"
	if g.tokens < 1 || g.open >= maxOpen || (!local && g.perIP[ip] >= maxPerIP) {
		return false
	}
	g.tokens--
	g.open++
	g.perIP[ip]++
	return true
}

func (g *gateway) release(ip string) {
	g.mu.Lock()
	g.open--
	if g.perIP[ip]--; g.perIP[ip] <= 0 {
		delete(g.perIP, ip)
	}
	g.mu.Unlock()
}

// counted освобождает место в счётчике, когда соединение закрыли.
type counted struct {
	net.Conn
	once sync.Once
	free func()
}

func (c *counted) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.free)
	return err
}

func (c *counted) CloseWrite() error {
	if t, ok := c.Conn.(*net.TCPConn); ok {
		return t.CloseWrite()
	}
	return nil
}

// looksLikeMinecraft проверяет первый пакет: длина и номер 0. Сканеры портов до сервера не доходят.
func looksLikeMinecraft(br *bufio.Reader) bool {
	n, shift := 0, 0
	for i := 1; i <= 3; i++ {
		b, err := br.Peek(i)
		if err != nil {
			return false
		}
		n |= int(b[i-1]&0x7F) << shift
		shift += 7
		if b[i-1]&0x80 == 0 {
			b, err = br.Peek(i + 1)
			return err == nil && n >= 3 && n <= 4096 && b[i] == 0
		}
	}
	return false
}

func startGateway(want, internal int, h http.Handler) (*gateway, error) {
	var ln net.Listener
	var err error
	for p := want; p < want+20; p++ {
		if ln, err = net.Listen("tcp", fmt.Sprintf(":%d", p)); err == nil {
			break
		}
	}
	if err != nil {
		return nil, fmt.Errorf("порты %d–%d заняты: %w", want, want+19, err)
	}
	g := &gateway{ln: ln, port: ln.Addr().(*net.TCPAddr).Port, target: fmt.Sprintf("127.0.0.1:%d", internal),
		web: make(chan net.Conn), done: make(chan struct{}), conns: map[net.Conn]bool{}, perIP: map[string]int{}, tokens: burst, last: time.Now()}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10}
	go srv.Serve(g)
	go func() { <-g.done; srv.Close() }()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				select {
				case <-g.done:
					return
				default:
					time.Sleep(50 * time.Millisecond)
					continue
				}
			}
			ip, _, _ := net.SplitHostPort(c.RemoteAddr().String())
			if !g.admit(ip) {
				c.Close()
				continue
			}
			go g.route(&counted{Conn: c, free: func() { g.release(ip) }})
		}
	}()
	return g, nil
}

func (g *gateway) Accept() (net.Conn, error) {
	select {
	case c := <-g.web:
		return c, nil
	case <-g.done:
		return nil, net.ErrClosed
	}
}
func (g *gateway) Addr() net.Addr { return g.ln.Addr() }
func (g *gateway) Close() error {
	g.once.Do(func() {
		close(g.done)
		g.ln.Close()
		g.mu.Lock()
		for c := range g.conns {
			c.Close()
		}
		g.mu.Unlock()
	})
	return nil
}

func (g *gateway) track(c net.Conn, on bool) {
	g.mu.Lock()
	if on {
		g.conns[c] = true
	} else {
		delete(g.conns, c)
	}
	g.mu.Unlock()
}

type peeked struct {
	net.Conn
	r *bufio.Reader
}

func (p peeked) Read(b []byte) (int, error) { return p.r.Read(b) }

func (g *gateway) route(c net.Conn) {
	br := bufio.NewReader(c)
	c.SetReadDeadline(time.Now().Add(15 * time.Second))
	b, err := br.Peek(1)
	if err != nil {
		c.Close()
		return
	}
	if b[0] == 'G' || b[0] == 'H' {
		if b, _ = br.Peek(5); string(b) == "HEAD " || strings.HasPrefix(string(b), "GET ") {
			c.SetReadDeadline(time.Time{})
			select {
			case g.web <- peeked{c, br}:
			case <-g.done:
				c.Close()
			}
			return
		}
	}
	if !looksLikeMinecraft(br) {
		c.Close()
		return
	}
	c.SetReadDeadline(time.Time{})
	g.track(c, true)
	defer g.track(c, false)
	up, err := net.DialTimeout("tcp", g.target, 5*time.Second)
	if err != nil {
		c.Close()
		return
	}
	pipe(peeked{c, br}, up)
}

func pipe(a, b net.Conn) {
	var wg sync.WaitGroup
	wg.Add(2)
	cp := func(dst, src net.Conn) {
		defer wg.Done()
		io.Copy(dst, src)
		if p, ok := dst.(peeked); ok {
			dst = p.Conn
		}
		if t, ok := dst.(interface{ CloseWrite() error }); ok {
			t.CloseWrite()
		} else {
			dst.Close()
		}
	}
	go cp(a, b)
	go cp(b, a)
	wg.Wait()
	a.Close()
	b.Close()
}

// ---- Туннель bore: протокол github.com/ekzhang/bore (MIT) ----

type tunnel struct {
	mu    sync.Mutex
	host  string
	ctl   string
	port  int
	err   string
	conn  net.Conn
	stopd bool
}

func boreHost() (host, ctl string) {
	if h := os.Getenv("PECHKA_BORE"); h != "" {
		return h, h + ":7835"
	}
	return "bore.pub", "bore.pub:7835"
}

func startTunnel(local string, want int, onPort func(int)) *tunnel {
	h, ctl := boreHost()
	t := &tunnel{host: h, ctl: ctl}
	go t.loop(local, want, onPort)
	return t
}

func (t *tunnel) status() (addr, err string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.port > 0 {
		addr = fmt.Sprintf("%s:%d", t.host, t.port)
	}
	return addr, t.err
}

func (t *tunnel) stop() {
	t.mu.Lock()
	t.stopd = true
	if t.conn != nil {
		t.conn.Close()
	}
	t.mu.Unlock()
}

func (t *tunnel) loop(local string, want int, onPort func(int)) {
	busy, wait := 0, 2*time.Second
	for {
		var refused bool
		err := t.session(local, want, func(p int) {
			want, busy, wait = p, 0, 2*time.Second
			onPort(p)
		}, &refused)
		t.mu.Lock()
		t.port = 0
		if err != nil {
			t.err = err.Error()
		}
		stop := t.stopd
		t.mu.Unlock()
		if stop {
			return
		}
		// Прошлый порт могли занять. Пробуем его трижды, чтобы адрес не менялся зря, потом берём любой.
		if refused && want != 0 {
			if busy++; busy >= 3 {
				want, busy = 0, 0
			}
		}
		time.Sleep(wait)
		if wait < 30*time.Second {
			wait = wait * 3 / 2
		}
	}
}

func send(c net.Conn, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	c.SetWriteDeadline(time.Now().Add(10 * time.Second))
	_, err = c.Write(append(b, 0))
	c.SetWriteDeadline(time.Time{})
	return err
}

func (t *tunnel) session(local string, want int, onPort func(int), refused *bool) error {
	c, err := net.DialTimeout("tcp", t.ctl, 10*time.Second)
	if err != nil {
		return fmt.Errorf("не достучаться до %s", t.host)
	}
	defer c.Close()
	t.mu.Lock()
	if t.stopd {
		t.mu.Unlock()
		return nil
	}
	t.conn = c
	t.mu.Unlock()
	if err := send(c, map[string]int{"Hello": want}); err != nil {
		return err
	}
	r := bufio.NewReaderSize(c, 4096)
	for {
		c.SetReadDeadline(time.Now().Add(20 * time.Second))
		raw, err := r.ReadSlice(0)
		if err != nil {
			return errors.New("туннель оборвался, переподключаюсь")
		}
		raw = raw[:len(raw)-1]
		var m struct {
			Hello      int
			Connection string
			Error      string
			Challenge  string
		}
		if json.Unmarshal(raw, &m) != nil {
			continue // "Heartbeat"
		}
		switch {
		case m.Hello > 0:
			t.mu.Lock()
			t.port, t.err = m.Hello, ""
			t.mu.Unlock()
			onPort(m.Hello)
		case m.Connection != "":
			go t.accept(m.Connection, local)
		case m.Challenge != "":
			return errors.New("туннель требует пароль")
		case m.Error != "":
			*refused = true
			return errors.New("туннель отказал: " + m.Error)
		}
	}
}

func (t *tunnel) accept(id, local string) {
	c, err := net.DialTimeout("tcp", t.ctl, 10*time.Second)
	if err != nil {
		return
	}
	if send(c, map[string]string{"Accept": id}) != nil {
		c.Close()
		return
	}
	l, err := net.DialTimeout("tcp", local, 5*time.Second)
	if err != nil {
		c.Close()
		return
	}
	pipe(c, l)
}

// localIPs — адреса для домашней сети и виртуальных сетей вроде Radmin VPN.
func localIPs() []map[string]string {
	out := []map[string]string{}
	ifs, _ := net.Interfaces()
	for _, i := range ifs {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 {
			continue
		}
		as, _ := i.Addrs()
		for _, a := range as {
			n, ok := a.(*net.IPNet)
			if !ok || n.IP.To4() == nil || n.IP.IsLinkLocalUnicast() {
				continue
			}
			ip, name := n.IP.To4(), "домашняя сеть"
			l := strings.ToLower(i.Name)
			switch {
			case strings.Contains(l, "radmin") || ip[0] == 26:
				name = "Radmin VPN"
			case strings.Contains(l, "hamachi") || ip[0] == 25:
				name = "Hamachi"
			case strings.Contains(l, "zerotier"):
				name = "ZeroTier"
			case strings.Contains(l, "vethernet") || strings.Contains(l, "virtualbox") || strings.Contains(l, "vmware"):
				continue
			case !ip.IsPrivate():
				name = i.Name
			}
			out = append(out, map[string]string{"ip": ip.String(), "name": name})
		}
	}
	return out
}
