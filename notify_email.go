package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"strconv"
	"strings"
	"time"
)

const (
	smtpImplicitTLSPort = 465
	smtpTimeout         = time.Minute
)

type emailNotifier struct {
	host     string
	port     int
	username string // empty for a relay without authentication
	password string
	from     *mail.Address
	to       []*mail.Address
}

func newEmailNotifier(cfg EmailConfig, password string) (*emailNotifier, error) {
	from, err := mail.ParseAddress(cfg.From)
	if err != nil {
		return nil, fmt.Errorf("email: from %q: %w", cfg.From, err)
	}
	n := &emailNotifier{host: cfg.Host, port: cfg.Port, username: cfg.Username, password: password, from: from}
	for _, s := range cfg.To {
		to, err := mail.ParseAddress(s)
		if err != nil {
			return nil, fmt.Errorf("email: to %q: %w", s, err)
		}
		n.to = append(n.to, to)
	}
	return n, nil
}

func (n *emailNotifier) Name() string { return "email" }

func (n *emailNotifier) Send(ctx context.Context, report Report) error {
	message, err := n.message(report)
	if err != nil {
		return fmt.Errorf("email: build the message: %w", err)
	}
	if err := n.deliver(ctx, message); err != nil {
		return fmt.Errorf("email: %w", err)
	}
	return nil
}

// message builds a multipart/alternative message with a text and an HTML part.
func (n *emailNotifier) message(report Report) ([]byte, error) {
	var body bytes.Buffer
	parts := multipart.NewWriter(&body)
	for _, part := range []struct{ contentType, content string }{
		{"text/plain", renderText(report)},
		// The last part is the one that mail clients prefer.
		{"text/html", renderHTML(report)},
	} {
		w, err := parts.CreatePart(textproto.MIMEHeader{
			"Content-Type":              {part.contentType + "; charset=utf-8"},
			"Content-Transfer-Encoding": {"quoted-printable"},
		})
		if err != nil {
			return nil, err
		}
		qp := quotedprintable.NewWriter(w)
		if _, err := io.WriteString(qp, part.content); err != nil {
			return nil, err
		}
		if err := qp.Close(); err != nil {
			return nil, err
		}
	}
	if err := parts.Close(); err != nil {
		return nil, err
	}

	to := make([]string, len(n.to))
	for i, address := range n.to {
		to[i] = address.String()
	}
	_, domain, _ := strings.Cut(n.from.Address, "@")
	var message bytes.Buffer
	for _, header := range [][2]string{
		{"From", n.from.String()},
		{"To", strings.Join(to, ",\r\n ")},
		{"Subject", mime.QEncoding.Encode("utf-8", report.Title())},
		{"Date", report.Time.Format(time.RFC1123Z)},
		{"Message-ID", fmt.Sprintf("<%s@%s>", rand.Text(), domain)},
		{"MIME-Version", "1.0"},
		{"Content-Type", "multipart/alternative; boundary=" + parts.Boundary()},
	} {
		fmt.Fprintf(&message, "%s: %s\r\n", header[0], header[1])
	}
	message.WriteString("\r\n")
	message.Write(body.Bytes())
	return message.Bytes(), nil
}

// deliver uses implicit TLS on port 465 and STARTTLS on other ports. Only a
// server on this computer can do without TLS.
func (n *emailNotifier) deliver(ctx context.Context, message []byte) error {
	ctx, cancel := context.WithTimeout(ctx, smtpTimeout)
	defer cancel()

	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort(n.host, strconv.Itoa(n.port)))
	if err != nil {
		return err
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return err
	}

	tlsConfig := &tls.Config{ServerName: n.host}
	if n.port == smtpImplicitTLSPort {
		conn = tls.Client(conn, tlsConfig)
	}
	client, err := smtp.NewClient(conn, n.host)
	if err != nil {
		return err
	}
	defer client.Close()

	if n.port != smtpImplicitTLSPort {
		if ok, _ := client.Extension("STARTTLS"); ok {
			if err := client.StartTLS(tlsConfig); err != nil {
				return err
			}
		} else if !isLocalHost(n.host) {
			return errors.New("the server does not offer STARTTLS")
		}
	}
	if n.username != "" {
		if err := client.Auth(smtp.PlainAuth("", n.username, n.password, n.host)); err != nil {
			return err
		}
	}
	if err := client.Mail(n.from.Address); err != nil {
		return err
	}
	for _, to := range n.to {
		if err := client.Rcpt(to.Address); err != nil {
			return err
		}
	}
	w, err := client.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(message); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	// The server accepted the message, so an error of QUIT is not a failure.
	_ = client.Quit()
	return nil
}

func isLocalHost(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}
