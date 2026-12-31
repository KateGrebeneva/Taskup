// Package redis - минимальный клиент протокола RESP на стандартной библиотеке.
package redis

import (
	"bufio"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// ErrNil возвращается, когда ключа нет.
var ErrNil = errors.New("redis: nil")

type Client struct {
	addr, user, pass string
	tls              bool
	pool             chan *Conn
}

type Conn struct {
	c    net.Conn
	r    *bufio.Reader
	dead bool
	used time.Time
}

// New принимает host:port или redis(s)://user:password@host:port (rediss - через TLS).
func New(addr string) *Client {
	cl := &Client{addr: addr, pool: make(chan *Conn, 16)}
	if u, err := url.Parse(addr); err == nil && (u.Scheme == "redis" || u.Scheme == "rediss") {
		cl.addr, cl.tls = u.Host, u.Scheme == "rediss"
		if u.User != nil {
			cl.user = u.User.Username()
			cl.pass, _ = u.User.Password()
		}
	}
	return cl
}

func (cl *Client) dial() (*Conn, error) {
	d := &net.Dialer{Timeout: 3 * time.Second}
	var n net.Conn
	var err error
	if cl.tls {
		n, err = tls.DialWithDialer(d, "tcp", cl.addr, &tls.Config{MinVersion: tls.VersionTLS12})
	} else {
		n, err = d.Dial("tcp", cl.addr)
	}
	if err != nil {
		return nil, err
	}
	c := &Conn{c: n, r: bufio.NewReader(n)}
	if cl.pass != "" {
		args := []string{"AUTH", cl.pass}
		if cl.user != "" {
			args = []string{"AUTH", cl.user, cl.pass}
		}
		if _, err := c.Do(args...); err != nil {
			n.Close()
			return nil, err
		}
	}
	return c, nil
}

func (cl *Client) get() (*Conn, error) {
	select {
	case c := <-cl.pool:
		// долго лежавшее соединение облачный сервер мог уже закрыть
		if time.Since(c.used) < 20*time.Second {
			return c, nil
		}
		if _, err := c.Do("PING"); err == nil {
			return c, nil
		}
		c.c.Close()
	default:
	}
	return cl.dial()
}

func (cl *Client) put(c *Conn) {
	if c.dead {
		c.c.Close()
		return
	}
	c.used = time.Now()
	select {
	case cl.pool <- c:
	default:
		c.c.Close()
	}
}

// With выдаёт одно соединение на всю функцию (нужно для WATCH/MULTI).
func (cl *Client) With(f func(*Conn) error) error {
	c, err := cl.get()
	if err != nil {
		return err
	}
	defer cl.put(c)
	return f(c)
}

func (c *Conn) Do(args ...string) (any, error) {
	var b strings.Builder
	fmt.Fprintf(&b, "*%d\r\n", len(args))
	for _, a := range args {
		fmt.Fprintf(&b, "$%d\r\n%s\r\n", len(a), a)
	}
	c.c.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(c.c, b.String()); err != nil {
		c.dead = true
		return nil, err
	}
	v, err := c.read()
	var se serverError
	if err != nil && !errors.Is(err, ErrNil) && !errors.As(err, &se) {
		c.dead = true
	}
	return v, err
}

type serverError string

func (e serverError) Error() string { return "redis: " + string(e) }

func (c *Conn) read() (any, error) {
	line, err := c.r.ReadString('\n')
	if err != nil {
		return nil, err
	}
	if len(line) < 3 {
		return nil, errors.New("redis: bad reply")
	}
	body := line[1 : len(line)-2]
	switch line[0] {
	case '+':
		return body, nil
	case '-':
		return nil, serverError(body)
	case ':':
		return strconv.ParseInt(body, 10, 64)
	case '$':
		n, err := strconv.Atoi(body)
		if err != nil || n < 0 {
			return nil, ErrNil
		}
		buf := make([]byte, n+2)
		if _, err := io.ReadFull(c.r, buf); err != nil {
			return nil, err
		}
		return string(buf[:n]), nil
	case '*':
		n, err := strconv.Atoi(body)
		if err != nil || n < 0 {
			return nil, ErrNil
		}
		out := make([]any, n)
		for i := range out {
			v, err := c.read()
			if err != nil && !errors.Is(err, ErrNil) {
				return nil, err
			}
			out[i] = v
		}
		return out, nil
	}
	return nil, errors.New("redis: unknown reply")
}

func (cl *Client) Do(args ...string) (v any, err error) {
	e := cl.With(func(c *Conn) error { v, err = c.Do(args...); return nil })
	if e != nil {
		return nil, e
	}
	return
}

func (cl *Client) str(args ...string) (string, error) {
	v, err := cl.Do(args...)
	if err != nil {
		return "", err
	}
	s, _ := v.(string)
	return s, nil
}

func (cl *Client) Get(k string) (string, error)    { return cl.str("GET", k) }
func (cl *Client) GetDel(k string) (string, error) { return cl.str("GETDEL", k) }
func (cl *Client) Del(k string) error              { _, err := cl.Do("DEL", k); return err }

// Set сохраняет значение; ttl=0 - без срока жизни.
func (cl *Client) Set(k, v string, ttl time.Duration) error {
	args := []string{"SET", k, v}
	if ttl > 0 {
		args = append(args, "PX", strconv.FormatInt(ttl.Milliseconds(), 10))
	}
	_, err := cl.Do(args...)
	return err
}

func (cl *Client) Members(k string) ([]string, error) {
	v, err := cl.Do("SMEMBERS", k)
	if err != nil {
		return nil, err
	}
	list, _ := v.([]any)
	out := make([]string, 0, len(list))
	for _, x := range list {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out, nil
}
