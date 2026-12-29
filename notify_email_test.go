package main

import (
	"bytes"
	"context"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/mail"
	"net/textproto"
	"strings"
	"testing"
	"time"
)

func testReport(items ...RankedItem) Report {
	return Report{Time: time.Date(2026, 12, 28, 7, 0, 0, 0, time.UTC), Items: items, Ranked: true}
}

var trickyItem = RankedItem{
	Item:   Item{FeedName: "Feed", Title: `<script>alert("é")</script>`, Link: `https://example.org/?a=1&b="2"`},
	Score:  90,
	Reason: "a < b",
}

func TestEmailMessage(t *testing.T) {
	n, err := newEmailNotifier(EmailConfig{From: "AI Feed <feed@example.org>", To: []string{"a@example.org", "b@example.org"}}, "")
	if err != nil {
		t.Fatal(err)
	}
	data, err := n.message(testReport(trickyItem))
	if err != nil {
		t.Fatal(err)
	}
	message, err := mail.ReadMessage(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if got := message.Header.Get("Subject"); got != "ai-feed: 1 article (2026-12-28)" {
		t.Errorf("subject = %q", got)
	}
	if to, err := message.Header.AddressList("To"); err != nil || len(to) != 2 {
		t.Errorf("to = %v, %v", to, err)
	}
	_, params, err := mime.ParseMediaType(message.Header.Get("Content-Type"))
	if err != nil {
		t.Fatal(err)
	}
	reader := multipart.NewReader(message.Body, params["boundary"])
	var parts []string
	for {
		part, err := reader.NextPart() // decodes quoted-printable
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		content, err := io.ReadAll(part)
		if err != nil {
			t.Fatal(err)
		}
		parts = append(parts, string(content))
	}
	if len(parts) != 2 || !strings.Contains(parts[0], trickyItem.Item.Title) {
		t.Fatalf("parts = %q", parts)
	}
	if strings.Contains(parts[1], "<script>") || !strings.Contains(parts[1], "a &lt; b") {
		t.Errorf("HTML part is not escaped: %s", parts[1])
	}
}

// smtpServer accepts one connection without TLS and returns the commands and
// the message that it received.
func smtpServer(t *testing.T) (port int, received <-chan string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	out := make(chan string, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		text := textproto.NewConn(conn)
		var log strings.Builder
		defer func() { out <- log.String() }()
		text.PrintfLine("220 test")
		for {
			line, err := text.ReadLine()
			if err != nil {
				return
			}
			log.WriteString(line + "\n")
			switch verb, _, _ := strings.Cut(strings.ToUpper(line), " "); verb {
			case "EHLO":
				text.PrintfLine("250-test")
				text.PrintfLine("250 AUTH PLAIN")
			case "AUTH":
				text.PrintfLine("235 ok")
			case "DATA":
				text.PrintfLine("354 go")
				data, err := text.ReadDotBytes()
				if err != nil {
					return
				}
				log.Write(data)
				text.PrintfLine("250 ok")
			case "QUIT":
				text.PrintfLine("221 bye")
				return
			default:
				text.PrintfLine("250 ok")
			}
		}
	}()
	return listener.Addr().(*net.TCPAddr).Port, out
}

func TestEmailSend(t *testing.T) {
	port, received := smtpServer(t)
	n, err := newEmailNotifier(EmailConfig{
		Host: "127.0.0.1", Port: port, Username: "user",
		From: "feed@example.org", To: []string{"Reader <a@example.org>"},
	}, "secret")
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Send(context.Background(), testReport(trickyItem)); err != nil {
		t.Fatal(err)
	}
	log := <-received
	for _, want := range []string{"AUTH PLAIN", "MAIL FROM:<feed@example.org>", "RCPT TO:<a@example.org>", "Subject: ai-feed"} {
		if !strings.Contains(log, want) {
			t.Errorf("the server did not receive %q:\n%s", want, log)
		}
	}
}
