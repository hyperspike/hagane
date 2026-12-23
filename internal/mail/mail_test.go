package mail

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/http/httptest"
	"net/mail"
	"net/textproto"
	"strings"
	"sync"
	"testing"
	"time"
)

// server is an SMTP server that answers as its fields say, and keeps what
// it's sent.
type server struct {
	addr     string
	starttls bool
	rcpt     string // the answer to RCPT; "" accepts

	mu    sync.Mutex
	conns int
	auth  []string
	got   []string // envelopes and messages
	inTLS []bool
}

func serve(t *testing.T, s *server) *SMTP {
	t.Helper()
	hs := httptest.NewTLSServer(nil) // for its certificate, valid for 127.0.0.1
	t.Cleanup(hs.Close)
	pool := x509.NewCertPool()
	pool.AddCert(hs.Certificate())
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	s.addr = l.Addr().String()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go s.handle(c, hs.TLS.Certificates)
		}
	}()
	out, err := NewSMTP("smtp://hagane:s3cret@"+s.addr, "Hagane <hagane@example.com>")
	if err != nil {
		t.Fatal(err)
	}
	out.roots = &tls.Config{RootCAs: pool}
	t.Cleanup(out.Close)
	return out
}

func (s *server) handle(conn net.Conn, certs []tls.Certificate) {
	defer func() { _ = conn.Close() }()
	s.mu.Lock()
	s.conns++
	s.mu.Unlock()
	r, secure, envelope := bufio.NewReader(conn), false, ""
	say := func(l string) { _, _ = io.WriteString(conn, l+"\r\n") }
	say("220 test")
	for {
		l, err := r.ReadString('\n')
		if err != nil {
			return
		}
		l = strings.TrimSpace(l)
		switch verb, _, _ := strings.Cut(strings.ToUpper(l), " "); verb {
		case "EHLO":
			if s.starttls && !secure {
				say("250-test\r\n250 STARTTLS")
			} else {
				say("250-test\r\n250 AUTH PLAIN")
			}
		case "STARTTLS":
			say("220 go")
			tc := tls.Server(conn, &tls.Config{Certificates: certs})
			conn, r, secure = tc, bufio.NewReader(tc), true
		case "AUTH":
			s.mu.Lock()
			s.auth = append(s.auth, l)
			s.mu.Unlock()
			say("235 ok")
		case "MAIL":
			envelope = l
			say("250 ok")
		case "RCPT":
			if s.rcpt != "" {
				say(s.rcpt)
				continue
			}
			envelope += "\n" + l
			say("250 ok")
		case "DATA":
			say("354 go")
			b, _ := textproto.NewReader(r).ReadDotBytes()
			s.mu.Lock()
			s.got, s.inTLS = append(s.got, envelope+"\n"+string(b)), append(s.inTLS, secure)
			s.mu.Unlock()
			say("250 ok")
		case "QUIT":
			say("221 bye")
			return
		default:
			say("250 ok")
		}
	}
}

func TestSend(t *testing.T) {
	s := &server{starttls: true}
	c := serve(t, s)
	m := Message{To: "bob@example.com", Subject: "Größe\r\nBcc: eve@example.com", Date: time.Unix(0, 0).UTC(),
		Header: [][2]string{{"X-A", "one\nX-B: two"}}, Text: "Hé\n.\n" + strings.Repeat("long ", 40) + "\n"}
	for range 2 {
		if err := c.Send(context.Background(), m); err != nil {
			t.Fatal(err)
		}
	}
	if s.conns != 1 || len(s.got) != 2 || !s.inTLS[0] || len(s.auth) != 1 {
		t.Fatalf("%d connections, %d messages, TLS %v, auth %q", s.conns, len(s.got), s.inTLS, s.auth)
	}
	from, rest, _ := strings.Cut(s.got[0], "\n")
	to, raw, _ := strings.Cut(rest, "\n")
	if !strings.HasPrefix(from, "MAIL FROM:<hagane@example.com>") || to != "RCPT TO:<bob@example.com>" {
		t.Errorf("envelope %q %q", from, to)
	}
	got, err := mail.ReadMessage(strings.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	subject, _ := new(mime.WordDecoder).DecodeHeader(got.Header.Get("Subject"))
	if subject != "Größe  Bcc: eve@example.com" || got.Header.Get("Bcc") != "" || got.Header.Get("X-B") != "" || got.Header.Get("X-A") != "one X-B: two" {
		t.Errorf("header %v, subject %q", got.Header, subject)
	}
	if b, _ := io.ReadAll(quotedprintable.NewReader(got.Body)); string(b) != m.Text {
		t.Errorf("text %q", b)
	}
}

func TestSendRefused(t *testing.T) {
	s := &server{starttls: true, rcpt: "550 no such user bob@example.com"}
	c := serve(t, s)
	m := Message{To: "bob@example.com"}
	if err := c.Send(context.Background(), m); !errors.Is(err, ErrRejected) || strings.Contains(err.Error(), "bob") {
		t.Errorf("a 550: %v", err)
	}
	s.rcpt = "451 later"
	if err := c.Send(context.Background(), m); err == nil || errors.Is(err, ErrRejected) {
		t.Errorf("a 451: %v", err)
	}
	s.rcpt = ""
	if err := c.Send(context.Background(), m); err != nil || s.conns != 1 {
		t.Errorf("after refusals: %v, %d connections", err, s.conns)
	}
	for _, to := range []string{"", "bob", "bob@example.com\r\nRCPT TO:<eve@example.com>"} {
		if err := c.Send(context.Background(), Message{To: to}); !errors.Is(err, ErrRejected) {
			t.Errorf("to %q: %v", to, err)
		}
	}
}

func TestNoTLS(t *testing.T) {
	s := &server{}
	c := serve(t, s)
	if err := c.Send(context.Background(), Message{To: "bob@example.com"}); err == nil || !strings.Contains(err.Error(), "STARTTLS") || len(s.auth) != 0 {
		t.Errorf("without STARTTLS: %v, auth %q", err, s.auth)
	}
	c, err := NewSMTP("smtp://"+s.addr+"?tls=off", "hagane@example.com")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.Send(context.Background(), Message{To: "bob@example.com"}); err != nil {
		t.Errorf("tls=off: %v", err)
	}
}

func TestNewSMTP(t *testing.T) {
	for _, u := range []string{"", "http://x", "smtp://", "smtp://h?tls=on", "smtps://h?tls=off", "smtp://h/x", "smtp://u:p%zz@h"} {
		if _, err := NewSMTP(u, "a@example.com"); err == nil || strings.Contains(err.Error(), "p%zz") {
			t.Errorf("%q: %v", u, err)
		}
	}
	if _, err := NewSMTP("smtp://h", "nobody"); err == nil {
		t.Error("a sender that is no address is accepted")
	}
	c, err := NewSMTP("smtps://u:p@h", "a@example.com")
	if err != nil || c.Host() != "h:465" {
		t.Errorf("%v %v", c, err)
	}
}
