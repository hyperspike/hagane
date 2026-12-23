// Package mail sends plain-text messages over SMTP.
package mail

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"net/url"
	"strings"
	"time"
)

// Message is one to one person.
type Message struct {
	To, Subject string
	// Header is more fields, in order. Their values, like Subject, lose any
	// line break, and what isn't ASCII is encoded.
	Header [][2]string
	Date   time.Time
	Text   string
}

// Sender sends messages. It isn't for more than one goroutine.
type Sender interface {
	// Send sends m; an error that is ErrRejected won't get better.
	Send(ctx context.Context, m Message) error
	// Close ends the connection the messages went over, if there is one. The
	// next Send makes another.
	Close()
}

// ErrRejected is a message the server refuses for good, or that has no
// address to go to.
var ErrRejected = errors.New("mail: rejected")

// timeout bounds connecting, and then each message.
const timeout = time.Minute

// SMTP sends through one server.
type SMTP struct {
	addr, host string
	tls        bool // from the start (smtps), rather than by STARTTLS
	plain      bool // no TLS at all
	auth       smtp.Auth
	from       *mail.Address
	roots      *tls.Config

	conn net.Conn
	c    *smtp.Client
}

// NewSMTP sends from an address through the server raw names:
//
//	smtp://user:password@host:587    TLS by STARTTLS, which it must offer
//	smtps://user:password@host:465   TLS from the start
//
// smtp://host:25?tls=off sends in the clear, to a relay on the same machine
// or network; a password isn't sent that way except to this machine.
func NewSMTP(raw, from string) (*SMTP, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, errors.New("mail: the SMTP URL doesn't parse") // err would quote its password
	}
	s := &SMTP{host: u.Hostname()}
	port := "587"
	switch u.Scheme {
	case "smtp":
	case "smtps":
		s.tls, port = true, "465"
	default:
		return nil, errors.New("mail: the SMTP URL is neither smtp:// nor smtps://")
	}
	if s.host == "" || (u.Path != "" && u.Path != "/") {
		return nil, errors.New("mail: the SMTP URL is scheme://user:password@host:port")
	}
	for k, v := range u.Query() {
		if k != "tls" || len(v) != 1 || v[0] != "off" || s.tls {
			return nil, errors.New("mail: the only option of an SMTP URL is smtp://…?tls=off")
		}
		s.plain = true
	}
	if u.Port() != "" {
		port = u.Port()
	}
	s.addr = net.JoinHostPort(s.host, port)
	if u.User != nil {
		pw, _ := u.User.Password()
		s.auth = smtp.PlainAuth("", u.User.Username(), pw, s.host)
	}
	if s.from, err = mail.ParseAddress(from); err != nil {
		return nil, fmt.Errorf("mail: the sender's address %q: %w", from, err)
	}
	return s, nil
}

// Host is the server's address, without the credentials.
func (s *SMTP) Host() string { return s.addr }

func (s *SMTP) tlsConfig() *tls.Config {
	c := &tls.Config{}
	if s.roots != nil {
		c = s.roots.Clone()
	}
	c.ServerName, c.MinVersion = s.host, tls.VersionTLS12
	return c
}

func (s *SMTP) dial(ctx context.Context) error {
	conn, err := (&net.Dialer{Timeout: timeout}).DialContext(ctx, "tcp", s.addr)
	if err != nil {
		return err
	}
	_ = conn.SetDeadline(time.Now().Add(timeout))
	wire := conn
	if s.tls {
		wire = tls.Client(conn, s.tlsConfig())
	}
	c, err := smtp.NewClient(wire, s.host)
	if err != nil {
		_ = conn.Close()
		return err
	}
	if !s.tls && !s.plain {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			err = errors.New("the server doesn't offer STARTTLS (smtp://…?tls=off sends in the clear)")
		} else {
			err = c.StartTLS(s.tlsConfig())
		}
	}
	if err == nil && s.auth != nil {
		err = c.Auth(s.auth)
	}
	if err != nil {
		_ = c.Close()
		return err
	}
	s.conn, s.c = conn, c
	return nil
}

func (s *SMTP) Close() {
	if s.c != nil {
		_ = s.conn.SetDeadline(time.Now().Add(5 * time.Second))
		if s.c.Quit() != nil {
			_ = s.c.Close()
		}
	}
	s.c, s.conn = nil, nil
}

func (s *SMTP) Send(ctx context.Context, m Message) error {
	to, err := mail.ParseAddress(m.To)
	if err != nil || strings.ContainsAny(to.Address, "\r\n") {
		return fmt.Errorf("%w: not an address", ErrRejected)
	}
	body := m.encode(s.from, to)
	if s.c == nil {
		if err := s.dial(ctx); err != nil {
			return fmt.Errorf("mail: %s: %w", s.addr, err)
		}
	}
	_ = s.conn.SetDeadline(time.Now().Add(timeout))
	if err := s.send(to.Address, body); err != nil {
		var te *textproto.Error
		if errors.As(err, &te) && s.c.Reset() == nil { // it answered: the connection is fine
			if te.Code >= 500 {
				return fmt.Errorf("%w: %d", ErrRejected, te.Code) // its text may quote the address
			}
			return fmt.Errorf("mail: %s answered %d", s.addr, te.Code)
		}
		_ = s.c.Close()
		s.c, s.conn = nil, nil
		return fmt.Errorf("mail: %s: %w", s.addr, err)
	}
	return nil
}

func (s *SMTP) send(to string, body []byte) error {
	// A refused sender is this server's setup, not the message: tried again.
	if err := s.c.Mail(s.from.Address); err != nil {
		var te *textproto.Error
		if errors.As(err, &te) {
			return &textproto.Error{Code: 450, Msg: "the sender was refused"}
		}
		return err
	}
	if err := s.c.Rcpt(to); err != nil {
		return err
	}
	w, err := s.c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(body); err != nil {
		return err
	}
	return w.Close()
}

// line is v as one header line's value.
func line(v string) string {
	return strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return ' '
		}
		return r
	}, v)
}

func (m Message) encode(from, to *mail.Address) []byte {
	var b bytes.Buffer
	field := func(k, v string) { fmt.Fprintf(&b, "%s: %s\r\n", k, v) }
	field("From", from.String())
	field("To", (&mail.Address{Address: to.Address}).String())
	field("Subject", mime.QEncoding.Encode("utf-8", line(m.Subject)))
	field("Date", m.Date.Format(time.RFC1123Z))
	for _, h := range m.Header {
		field(h[0], mime.QEncoding.Encode("utf-8", line(h[1])))
	}
	field("MIME-Version", "1.0")
	field("Content-Type", "text/plain; charset=utf-8")
	field("Content-Transfer-Encoding", "quoted-printable")
	b.WriteString("\r\n")
	w := quotedprintable.NewWriter(&b)
	_, _ = w.Write([]byte(strings.ReplaceAll(m.Text, "\r\n", "\n")))
	_ = w.Close()
	return b.Bytes()
}
