// Package pg - минимальный клиент PostgreSQL (протокол v3) на стандартной библиотеке.
// Параметры всегда передаются отдельно от SQL, поэтому SQL-инъекции невозможны.
package pg

import (
	"bufio"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

type DB struct {
	addr, user, pass, name string
	tls                    *tls.Config // nil - без шифрования
	pool                   chan *Conn
	limit                  chan struct{}
}

type Conn struct {
	c    net.Conn
	r    *bufio.Reader
	dead bool
}

// Open разбирает строку postgres://user:password@host:port/db?sslmode=require&pool_max=5.
// sslmode=require шифрует соединение; verify-full ещё и проверяет сертификат
// (корневой сертификат провайдера можно передать в PG_CA_CERT в формате PEM).
func Open(dsn string) (*DB, error) {
	u, err := url.Parse(dsn)
	if err != nil || u.User == nil {
		return nil, errors.New("pg: неверный DATABASE_URL")
	}
	pass, _ := u.User.Password()
	size := 10
	if n, err := strconv.Atoi(u.Query().Get("pool_max")); err == nil && n > 0 && n <= 100 {
		size = n
	}
	db := &DB{addr: u.Host, user: u.User.Username(), pass: pass, name: strings.TrimPrefix(u.Path, "/"),
		pool: make(chan *Conn, size), limit: make(chan struct{}, size)}
	switch mode := u.Query().Get("sslmode"); mode {
	case "", "disable":
	case "require":
		db.tls = &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}
	case "verify-full":
		db.tls = &tls.Config{ServerName: u.Hostname(), MinVersion: tls.VersionTLS12}
		if pem := os.Getenv("PG_CA_CERT"); pem != "" {
			db.tls.RootCAs = x509.NewCertPool()
			if !db.tls.RootCAs.AppendCertsFromPEM([]byte(pem)) {
				return nil, errors.New("pg: не удалось прочитать PG_CA_CERT")
			}
		}
	default:
		return nil, errors.New("pg: неизвестный sslmode " + mode)
	}
	return db, nil
}

// With выдаёт соединение из пула (не больше 10 одновременно).
func (db *DB) With(f func(*Conn) error) error {
	db.limit <- struct{}{}
	defer func() { <-db.limit }()
	var c *Conn
	select {
	case c = <-db.pool:
		// проверяем, что сервер не закрыл соединение, пока оно лежало в пуле
		if c.Exec("SELECT 1") != nil {
			c.c.Close()
			c = nil
		}
	default:
	}
	if c == nil {
		var err error
		if c, err = db.connect(); err != nil {
			return err
		}
	}
	defer func() {
		if c.dead {
			c.c.Close()
		} else {
			db.pool <- c
		}
	}()
	return f(c)
}

// Tx выполняет f в транзакции; при ошибке или панике делает ROLLBACK.
func (c *Conn) Tx(begin string, f func() error) (err error) {
	if err = c.Exec(begin); err != nil {
		return err
	}
	done := false
	defer func() {
		if !done && c.Exec("ROLLBACK") != nil {
			c.dead = true
		}
	}()
	if err = f(); err != nil {
		return err
	}
	if err = c.Exec("COMMIT"); err == nil {
		done = true
	}
	return err
}

func (c *Conn) send(kind byte, body []byte) error {
	msg := make([]byte, 0, len(body)+5)
	if kind != 0 {
		msg = append(msg, kind)
	}
	msg = binary.BigEndian.AppendUint32(msg, uint32(len(body)+4))
	_, err := c.c.Write(append(msg, body...))
	if err != nil {
		c.dead = true
	}
	return err
}

func (c *Conn) recv() (byte, []byte, error) {
	var head [5]byte
	if _, err := io.ReadFull(c.r, head[:]); err != nil {
		c.dead = true
		return 0, nil, err
	}
	n := int(binary.BigEndian.Uint32(head[1:])) - 4
	if n < 0 || n > 64<<20 {
		c.dead = true
		return 0, nil, errors.New("pg: неверная длина сообщения")
	}
	body := make([]byte, n)
	if _, err := io.ReadFull(c.r, body); err != nil {
		c.dead = true
		return 0, nil, err
	}
	return head[0], body, nil
}

func serverError(body []byte) error {
	var code, msg string
	for _, f := range strings.Split(string(body), "\x00") {
		if len(f) > 0 && f[0] == 'C' {
			code = f[1:]
		}
		if len(f) > 0 && f[0] == 'M' {
			msg = f[1:]
		}
	}
	return fmt.Errorf("pg %s: %s", code, msg)
}

func (db *DB) connect() (*Conn, error) {
	n, err := net.DialTimeout("tcp", db.addr, 3*time.Second)
	if err != nil {
		return nil, err
	}
	n.SetDeadline(time.Now().Add(10 * time.Second))
	if db.tls != nil {
		// SSLRequest: сервер отвечает одним байтом S, после чего начинается TLS
		req := binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(nil, 8), 80877103)
		reply := make([]byte, 1)
		if _, err := n.Write(req); err != nil {
			n.Close()
			return nil, err
		}
		if _, err := io.ReadFull(n, reply); err != nil || reply[0] != 'S' {
			n.Close()
			return nil, errors.New("pg: сервер не поддерживает TLS")
		}
		n = tls.Client(n, db.tls)
	}
	c := &Conn{c: n, r: bufio.NewReader(n)}
	body := binary.BigEndian.AppendUint32(nil, 196608) // версия 3.0
	body = append(body, "user\x00"+db.user+"\x00database\x00"+db.name+"\x00client_encoding\x00UTF8\x00\x00"...)
	if err := c.send(0, body); err != nil {
		n.Close()
		return nil, err
	}
	if err := db.auth(c); err != nil {
		n.Close()
		return nil, err
	}
	return c, nil
}

func mac(key []byte, data string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(data))
	return h.Sum(nil)
}

// auth поддерживает trust, пароль открытым текстом и SCRAM-SHA-256.
func (db *DB) auth(c *Conn) error {
	nonceBytes := make([]byte, 18)
	rand.Read(nonceBytes)
	nonce := base64.StdEncoding.EncodeToString(nonceBytes)
	first := "n=,r=" + nonce
	var serverSig []byte
	verified := false
	for {
		kind, body, err := c.recv()
		if err != nil {
			return err
		}
		switch kind {
		case 'E':
			return serverError(body)
		case 'Z':
			return nil
		case 'S', 'K', 'N':
			continue
		case 'R':
		default:
			return errors.New("pg: неожиданный ответ")
		}
		if len(body) < 4 {
			return errors.New("pg: неверный ответ")
		}
		code, data := binary.BigEndian.Uint32(body), string(body[4:])
		switch code {
		case 0:
			if serverSig != nil && !verified {
				return errors.New("pg: сервер не подтвердил SCRAM")
			}
		case 3:
			err = c.send('p', []byte(db.pass+"\x00"))
		case 10:
			msg := "n,," + first
			b := append([]byte("SCRAM-SHA-256\x00"), binary.BigEndian.AppendUint32(nil, uint32(len(msg)))...)
			err = c.send('p', append(b, msg...))
		case 11:
			attr := map[string]string{}
			for _, p := range strings.Split(data, ",") {
				if k, v, ok := strings.Cut(p, "="); ok {
					attr[k] = v
				}
			}
			salt, e1 := base64.StdEncoding.DecodeString(attr["s"])
			iter, e2 := strconv.Atoi(attr["i"])
			if e1 != nil || e2 != nil || iter < 1 || !strings.HasPrefix(attr["r"], nonce) {
				return errors.New("pg: неверный SCRAM challenge")
			}
			// PBKDF2-HMAC-SHA256 с одним блоком
			u := mac([]byte(db.pass), string(salt)+"\x00\x00\x00\x01")
			salted := append([]byte{}, u...)
			for i := 1; i < iter; i++ {
				u = mac([]byte(db.pass), string(u))
				for j := range salted {
					salted[j] ^= u[j]
				}
			}
			final := "c=biws,r=" + attr["r"]
			authMsg := first + "," + data + "," + final
			clientKey := mac(salted, "Client Key")
			stored := sha256.Sum256(clientKey)
			proof := mac(stored[:], authMsg)
			for i := range proof {
				proof[i] ^= clientKey[i]
			}
			serverSig = mac(mac(salted, "Server Key"), authMsg)
			err = c.send('p', []byte(final+",p="+base64.StdEncoding.EncodeToString(proof)))
		case 12:
			if data != "v="+base64.StdEncoding.EncodeToString(serverSig) {
				return errors.New("pg: неверная подпись сервера")
			}
			verified = true
		default:
			return fmt.Errorf("pg: метод входа %d не поддерживается", code)
		}
		if err != nil {
			return err
		}
	}
}

// result читает ответ до ReadyForQuery. NULL превращается в пустую строку.
func (c *Conn) result() ([][]string, error) {
	var rows [][]string
	var failed error
	for {
		kind, body, err := c.recv()
		if err != nil {
			return nil, err
		}
		switch kind {
		case 'D':
			n := int(binary.BigEndian.Uint16(body))
			body = body[2:]
			row := make([]string, n)
			for i := range row {
				size := int(int32(binary.BigEndian.Uint32(body)))
				body = body[4:]
				if size >= 0 {
					row[i], body = string(body[:size]), body[size:]
				}
			}
			rows = append(rows, row)
		case 'E':
			failed = serverError(body)
		case 'Z':
			return rows, failed
		}
	}
}

// Exec выполняет SQL без параметров (можно несколько команд через ';').
func (c *Conn) Exec(sql string) error {
	c.c.SetDeadline(time.Now().Add(30 * time.Second))
	if err := c.send('Q', []byte(sql+"\x00")); err != nil {
		return err
	}
	_, err := c.result()
	return err
}

// Query выполняет одну команду с параметрами $1, $2, ... (extended protocol).
func (c *Conn) Query(sql string, args ...any) ([][]string, error) {
	c.c.SetDeadline(time.Now().Add(30 * time.Second))
	parse := append([]byte("\x00"+sql+"\x00"), 0, 0)
	bind := []byte{0, 0, 0, 0}
	bind = binary.BigEndian.AppendUint16(bind, uint16(len(args)))
	for _, a := range args {
		if a == nil {
			bind = binary.BigEndian.AppendUint32(bind, 0xffffffff)
			continue
		}
		s := fmt.Sprint(a)
		bind = binary.BigEndian.AppendUint32(bind, uint32(len(s)))
		bind = append(bind, s...)
	}
	bind = append(bind, 0, 0)
	for _, m := range []struct {
		kind byte
		body []byte
	}{{'P', parse}, {'B', bind}, {'E', []byte{0, 0, 0, 0, 0}}, {'S', nil}} {
		if err := c.send(m.kind, m.body); err != nil {
			return nil, err
		}
	}
	return c.result()
}
